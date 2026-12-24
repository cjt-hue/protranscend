// Package collect 读取 Windows 当前的状态。每个采集器只读，不修改系统。
package collect

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"github.com/cjt-hue/protranscend/internal/model"
	"github.com/cjt-hue/protranscend/internal/redact"
	"github.com/cjt-hue/protranscend/internal/resolve"
	"github.com/cjt-hue/protranscend/internal/winapi"
)

// Context 是采集时可用的信息。
type Context struct {
	Secret []byte      // 计算指纹的本机密钥
	Prev   model.State // 上一次的状态，用来避免重复读取没变的文件
	Now    model.State // 本次已采集到的部分
	// Seal 把不能明文保存的原值加密存起来，供以后恢复；hash 是它的指纹。
	Seal func(hash, value string)
}

// secretHash 返回指纹，并保存加密后的原值。
func (c *Context) secretHash(value string) string {
	h := redact.Fingerprint(c.Secret, value)
	if c.Seal != nil {
		c.Seal(h, value)
	}
	return h
}

// Collector 采集一类状态。返回错误时该类别视为“这次没看到”，不会被当成全部消失。
type Collector struct {
	Category model.Category
	// 普通用户和管理员看到的内容不同；权限与基线不一致时应跳过，否则会误报。
	Privileged bool
	Collect    func(*Context) (model.Items, error)
}

// All 按依赖顺序返回全部采集器：命令文件依赖环境变量的结果。
func All() []Collector {
	return []Collector{
		{Category: model.Env, Collect: env},
		{Category: model.PathExe, Collect: pathExe},
		{Category: model.Software, Collect: software},
		{Category: model.Autostart, Collect: autostart},
		{Category: model.Service, Collect: func(*Context) (model.Items, error) { return services(false) }},
		{Category: model.Driver, Collect: func(*Context) (model.Items, error) { return services(true) }},
		{Category: model.Task, Privileged: true, Collect: tasks},
		{Category: model.Assoc, Collect: assoc},
		{Category: model.Download, Collect: downloads},
		{Category: model.Setting, Collect: settings},
		{Category: model.Security, Privileged: true, Collect: security},
		{Category: model.Package, Collect: packages},
		{Category: model.Config, Collect: configs},
	}
}

// root 是注册表里的一个位置。
type root struct {
	hive registry.Key
	name string // 用作 Key 的前缀
	path string
}

const (
	systemEnvKey = `SYSTEM\CurrentControlSet\Control\Session Manager\Environment`
	uninstallKey = `Software\Microsoft\Windows\CurrentVersion\Uninstall`
	uninstall32  = `Software\WOW6432Node\Microsoft\Windows\CurrentVersion\Uninstall`
	runKeys      = `Software\Microsoft\Windows\CurrentVersion\`
	runKeys32    = `Software\WOW6432Node\Microsoft\Windows\CurrentVersion\`
	servicesKey  = `SYSTEM\CurrentControlSet\Services`
	appxKey      = `Software\Classes\Local Settings\Software\Microsoft\Windows\CurrentVersion\AppModel\Repository\Packages`
	approvedKey  = `Software\Microsoft\Windows\CurrentVersion\Explorer\StartupApproved\`
)

var softwareRoots = []root{
	{registry.LOCAL_MACHINE, "hklm64", uninstallKey},
	{registry.LOCAL_MACHINE, "hklm32", uninstall32},
	{registry.CURRENT_USER, "hkcu", uninstallKey},
}

var runRoots = []root{
	{registry.CURRENT_USER, "hkcu", runKeys},
	{registry.LOCAL_MACHINE, "hklm64", runKeys},
	{registry.LOCAL_MACHINE, "hklm32", runKeys32},
}

// each 打开一个键并列出子键；键不存在时视为空。
func each(r root, f func(name string, k registry.Key)) error {
	k, err := registry.OpenKey(r.hive, r.path, registry.ENUMERATE_SUB_KEYS)
	if errors.Is(err, registry.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("打开 %s: %w", r.path, err)
	}
	defer k.Close()
	names, err := k.ReadSubKeyNames(-1)
	if err != nil {
		return fmt.Errorf("列出 %s: %w", r.path, err)
	}
	for _, n := range names {
		// 单个子键可能刚被删除或没有权限，跳过即可。
		if sub, err := registry.OpenKey(k, n, registry.QUERY_VALUE); err == nil {
			f(n, sub)
			sub.Close()
		}
	}
	return nil
}

func str(k registry.Key, name string) string {
	s, _, _ := k.GetStringValue(name)
	return strings.TrimSpace(s)
}

func regStr(hive registry.Key, path, name string) string {
	k, err := registry.OpenKey(hive, path, registry.QUERY_VALUE)
	if err != nil {
		return ""
	}
	defer k.Close()
	return str(k, name)
}

func num(k registry.Key, name string) (uint64, bool) {
	n, _, err := k.GetIntegerValue(name)
	return n, err == nil
}

func software(c *Context) (model.Items, error) {
	out := model.Items{}
	for _, r := range softwareRoots {
		err := each(r, func(id string, k registry.Key) {
			name := str(k, "DisplayName")
			if name == "" || str(k, "ParentKeyName") != "" { // 没有名称的是内部组件，有父项的是补丁
				return
			}
			out.Add(r.name+`\`+strings.ToLower(id), map[string]string{
				"name": name, "version": str(k, "DisplayVersion"), "publisher": str(k, "Publisher"),
				"location": str(k, "InstallLocation"), "icon": str(k, "DisplayIcon"),
				"uninstall": redact.Command(str(k, "UninstallString")),
			})
		})
		if err != nil {
			return nil, err
		}
	}
	fillMSIDirs(out, c.Prev[model.Software])
	return out, storeApps(out)
}

// 运行库会随别的应用自动增减，单独列出只会造成干扰。
var appFrameworks = []string{"microsoft.vclibs", "microsoft.net.native", "microsoft.ui.xaml", "microsoft.windowsappruntime", "microsoftcorporationii.winappruntime", "microsoft.winappruntime"}

// storeApps 加入应用商店形式的软件（MSIX/AppX）。
func storeApps(out model.Items) error {
	return each(root{registry.CURRENT_USER, "appx", appxKey}, func(full string, k registry.Key) {
		// 名称_版本_架构_资源_发布者
		p := strings.Split(full, "_")
		if len(p) != 5 || strings.HasPrefix(p[3], "split.") {
			return
		}
		low := strings.ToLower(p[0])
		for _, f := range appFrameworks {
			if strings.HasPrefix(low, f) {
				return
			}
		}
		name := str(k, "DisplayName")
		if name == "" || strings.HasPrefix(name, "@") || strings.HasPrefix(name, "ms-resource:") {
			name = p[0]
		}
		out.Add(`appx\`+strings.ToLower(p[0]+"_"+p[2]+"_"+p[4]), map[string]string{
			"name": name, "version": p[1], "location": str(k, "PackageRootFolder"), "kind": "store",
		})
	})
}

// builtins 是展开环境变量时用到的系统内置变量，不保存在注册表的环境变量键里。
func builtins(name string) (string, bool) {
	switch name {
	case "SYSTEMROOT", "SYSTEMDRIVE", "USERPROFILE", "APPDATA", "LOCALAPPDATA", "PROGRAMFILES", "PROGRAMFILES(X86)", "PROGRAMW6432",
		"PROGRAMDATA", "ALLUSERSPROFILE", "PUBLIC", "HOMEDRIVE", "HOMEPATH", "USERNAME", "COMMONPROGRAMFILES", "COMMONPROGRAMFILES(X86)":
		return os.LookupEnv(name)
	}
	return "", false
}

type envValue struct {
	name, value string
	expandable  bool
}

func readEnv(hive registry.Key, path string) (map[string]envValue, error) {
	k, err := registry.OpenKey(hive, path, registry.QUERY_VALUE)
	if err != nil {
		return nil, fmt.Errorf("打开环境变量: %w", err)
	}
	defer k.Close()
	names, err := k.ReadValueNames(-1)
	if err != nil {
		return nil, err
	}
	out := map[string]envValue{}
	for _, n := range names {
		v, typ, err := k.GetStringValue(n)
		if err != nil {
			continue // 环境变量键里偶尔有非字符串的值，Windows 也会忽略它们
		}
		out[strings.ToUpper(n)] = envValue{n, v, typ == registry.EXPAND_SZ}
	}
	return out, nil
}

func env(c *Context) (model.Items, error) {
	sys, err := readEnv(registry.LOCAL_MACHINE, systemEnvKey)
	if err != nil {
		return nil, err
	}
	user, err := readEnv(registry.CURRENT_USER, `Environment`)
	if err != nil {
		return nil, err
	}
	out := model.Items{}
	add := func(scope string, vars map[string]envValue, lookup func(string) (string, bool)) {
		for n, v := range vars {
			// 类型一定要记：REG_EXPAND_SZ 变成 REG_SZ 后，%SystemRoot% 之类不再展开，是 PATH 失效的常见原因。
			a := map[string]string{"name": v.name, "type": "REG_SZ"}
			if v.expandable {
				a["type"] = "REG_EXPAND_SZ"
			}
			if redact.PlainEnv(n) {
				a["value"] = v.value
				if v.expandable {
					if e := resolve.Expand(v.value, lookup); e != v.value {
						a["expanded"] = e
					}
				}
			} else {
				a["hash"] = c.secretHash(v.value)
			}
			out.Add(model.EnvKey(scope, n), a)
		}
	}
	fromSys := func(n string) (string, bool) {
		if v, ok := sys[n]; ok && n != "PATH" {
			return v.value, true
		}
		return builtins(n)
	}
	add(model.ScopeSystem, sys, fromSys)
	add(model.ScopeUser, user, func(n string) (string, bool) {
		if v, ok := user[n]; ok && n != "PATH" {
			return v.value, true
		}
		return fromSys(n)
	})
	return out, nil
}

// WinDir 返回 Windows 目录。
func WinDir() string {
	d, err := windows.GetSystemWindowsDirectory()
	if err != nil {
		return `C:\Windows`
	}
	return d
}

func pathExe(c *Context) (model.Items, error) {
	if c.Now[model.Env] == nil {
		return nil, errors.New("没有读到环境变量，无法确定 PATH")
	}
	exts := map[string]bool{".ps1": true}
	for _, e := range strings.Split(strings.ToLower(os.Getenv("PATHEXT")), ";") {
		exts[e] = true
	}
	for _, e := range []string{".com", ".exe", ".bat", ".cmd"} {
		exts[e] = true
	}
	prev := c.Prev[model.PathExe]
	win := WinDir()
	out := model.Items{}
	seen := map[string]bool{}
	for _, e := range resolve.PathEntries(c.Now) {
		dir := model.NormDir(e.Dir)
		if seen[dir] || !filepath.IsAbs(e.Dir) {
			continue
		}
		seen[dir] = true
		files, err := os.ReadDir(e.Dir)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				// 网络盘断开或没有权限：沿用上次的结果，避免误报“全部被删除”。
				for k, it := range prev {
					if model.NormDir(model.WinDir(k)) == dir {
						out[k] = it
					}
				}
			}
			continue
		}
		inWindows := model.Within(e.Dir, win)
		for _, f := range files {
			ext := strings.ToLower(filepath.Ext(f.Name()))
			if f.IsDir() || !exts[ext] {
				continue
			}
			info, err := f.Info()
			if err != nil {
				continue
			}
			path := filepath.Join(e.Dir, f.Name())
			key := resolve.ExeKey(dir, f.Name())
			a := map[string]string{"path": path, "size": strconv.FormatInt(info.Size(), 10), "mtime": strconv.FormatInt(info.ModTime().Unix(), 10)}
			if info.Size() == 0 && info.Mode()&fs.ModeType != 0 && strings.HasSuffix(dir, `\microsoft\windowsapps`) {
				a["alias"] = "1" // 应用商店的占位程序
			}
			if ext == ".exe" && !inWindows && info.Size() > 0 {
				if p := prev[key]; p.Get("size") == a["size"] && p.Get("mtime") == a["mtime"] {
					a["version"] = p.Get("version")
				} else if v, err := winapi.FileVersion(path); err == nil && v.File != "0.0.0.0" {
					a["version"] = v.File
				}
			}
			out.Add(key, a)
		}
	}
	return out, nil
}

// imagePath 把服务的 ImagePath 统一成普通路径。
func imagePath(s string) string {
	s = strings.TrimPrefix(strings.TrimSpace(s), `\??\`)
	low := strings.ToLower(s)
	switch {
	case strings.HasPrefix(low, `\systemroot\`):
		s = WinDir() + s[len(`\systemroot`):]
	case strings.HasPrefix(low, `system32\`), strings.HasPrefix(low, `syswow64\`):
		s = WinDir() + `\` + s
	}
	return redact.Command(resolve.Expand(s, builtins))
}

var startTypes = []string{"引导", "系统", "自动", "手动", "禁用"}

// 这两个服务的启动方式由系统频繁切换，记录下来没有意义。
var flappingStart = map[string]bool{"bits": true, "trustedinstaller": true}

func services(drivers bool) (model.Items, error) {
	out := model.Items{}
	err := each(root{registry.LOCAL_MACHINE, "", servicesKey}, func(name string, k registry.Key) {
		typ, ok := num(k, "Type")
		if !ok || typ&0x80 != 0 { // 0x80：每次登录临时生成的用户服务实例
			return
		}
		if isDriver := typ&0x0b != 0; isDriver != drivers {
			return
		}
		key := strings.ToLower(name)
		a := map[string]string{"name": name, "path": imagePath(str(k, "ImagePath")), "account": str(k, "ObjectName")}
		if d := str(k, "DisplayName"); !strings.HasPrefix(d, "@") {
			a["display"] = d
		}
		if s, ok := num(k, "Start"); ok && s < uint64(len(startTypes)) && !flappingStart[key] {
			a["start"] = startTypes[s]
			if d, _ := num(k, "DelayedAutostart"); s == 2 && d == 1 {
				a["start"] = "自动（延迟）"
			}
		}
		if p, err := registry.OpenKey(k, "Parameters", registry.QUERY_VALUE); err == nil {
			a["dll"] = imagePath(str(p, "ServiceDll"))
			p.Close()
		}
		out.Add(key, a)
	})
	if err == nil && len(out) == 0 {
		err = errors.New("没有读到任何服务")
	}
	return out, err
}

// 常见的、会被软件抢占的文件类型和协议。
var assocTypes = strings.Fields(`.txt .log .md .csv .json .xml .html .htm .pdf .doc .docx .xls .xlsx .ppt .pptx .wps
	.jpg .jpeg .png .gif .bmp .webp .svg .ico .psd .mp3 .wav .flac .m4a .ogg .mp4 .mkv .avi .mov .wmv .flv .webm .rmvb .ts
	.zip .rar .7z .tar .gz .iso .torrent .py .ipynb .js .ts .java .jar .c .cpp .h .go .rs .sh .ps1 .bat .cmd .sql .epub .url .lnk http https mailto`)

func assoc(*Context) (model.Items, error) {
	out := model.Items{}
	for _, t := range assocTypes {
		exe := winapi.AssocQuery(t, winapi.AssocExecutable)
		id := winapi.AssocQuery(t, winapi.AssocProgID)
		// choice 是用户在系统设置里的选择，class 是软件登记的默认值，两处决定了打开方式。
		choice := regStr(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Explorer\FileExts\`+t+`\UserChoice`, "ProgId")
		class := regStr(registry.CURRENT_USER, `Software\Classes\`+t, "")
		openWith := strings.EqualFold(filepath.Base(exe), "openwith.exe")
		a := map[string]string{"choice": choice, "class": class}
		switch {
		case class != "" && (id == "" || openWith):
			// 有程序改了默认值，但 Windows 不认：双击会弹出“打开方式”。这时接口给出的程序（例如记事本）并不会运行。
			a["app"] = "没有确定的默认程序（双击时会先问用什么打开）"
		case openWith || exe == "" && id == "":
			continue
		default:
			a["exe"], a["progid"], a["app"] = exe, id, winapi.AssocQuery(t, winapi.AssocFriendlyApp)
		}
		out.Add(t, a)
	}
	return out, nil
}

var packageExts = map[string]bool{".exe": true, ".msi": true, ".msix": true, ".msixbundle": true, ".appx": true, ".appxbundle": true,
	".bat": true, ".cmd": true, ".ps1": true, ".reg": true, ".jar": true, ".zip": true, ".7z": true, ".rar": true, ".iso": true}

func downloads(*Context) (model.Items, error) {
	dir, err := windows.KnownFolderPath(windows.FOLDERID_Downloads, 0)
	if err != nil {
		return nil, err
	}
	out := model.Items{}
	files, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		if f.IsDir() || !packageExts[strings.ToLower(filepath.Ext(f.Name()))] {
			continue
		}
		info, err := f.Info()
		if err != nil {
			continue
		}
		path := filepath.Join(dir, f.Name())
		host, ref := zone(path)
		out.Add(strings.ToLower(path), map[string]string{"path": path, "size": strconv.FormatInt(info.Size(), 10), "host": host, "referrer": ref})
	}
	return out, nil
}

// zone 读取浏览器附加在文件上的来源信息。并非所有下载工具都会写。
func zone(path string) (host, referrer string) {
	b, err := os.ReadFile(path + ":Zone.Identifier")
	if err != nil {
		return "", ""
	}
	for _, line := range strings.Split(string(b), "\n") {
		k, v, _ := strings.Cut(strings.TrimSpace(line), "=")
		switch strings.ToLower(k) {
		case "hosturl":
			host = redact.URL(v)
		case "referrerurl":
			referrer = redact.URL(v)
		}
	}
	return host, referrer
}
