package collect

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"github.com/cjt-hue/protranscend/internal/model"
	"github.com/cjt-hue/protranscend/internal/redact"
	"github.com/cjt-hue/protranscend/internal/resolve"
)

const (
	internetKey = `Software\Microsoft\Windows\CurrentVersion\Internet Settings`
	tcpipKey    = `SYSTEM\CurrentControlSet\Services\Tcpip\Parameters\Interfaces`
	networkKey  = `SYSTEM\CurrentControlSet\Control\Network\{4D36E972-E325-11CE-BFC1-08002BE10318}\`
	policyKey   = `SOFTWARE\Microsoft\PowerShell\1\ShellIds\Microsoft.PowerShell`
	firewallKey = `SYSTEM\CurrentControlSet\Services\SharedAccess\Parameters\FirewallPolicy\FirewallRules`
	defenderKey = `SOFTWARE\Microsoft\Windows Defender\Exclusions\`
	uacKey      = `SOFTWARE\Microsoft\Windows\CurrentVersion\Policies\System`
)

// HostsFile 是 hosts 文件的位置。
func HostsFile() string {
	return filepath.Join(WinDir(), "System32", "drivers", "etc", "hosts")
}

// settings 读取影响上网和脚本运行的系统设置。
func settings(c *Context) (model.Items, error) {
	out := model.Items{}
	k, err := registry.OpenKey(registry.CURRENT_USER, internetKey, registry.QUERY_VALUE)
	if err != nil {
		return nil, fmt.Errorf("打开系统代理设置: %w", err)
	}
	server, pac, bypass := str(k, "ProxyServer"), str(k, "AutoConfigURL"), str(k, "ProxyOverride")
	enabled := "关闭"
	if on, _ := num(k, "ProxyEnable"); on != 0 {
		enabled = "开启"
	}
	k.Close()
	out.Add(`proxy\user`, map[string]string{"name": "系统代理", "state": enabled, "server": redact.Text(server), "pac": redact.Text(pac),
		"bypass": bypass, "raw": c.secretHash(server + "\n" + pac)})

	for _, e := range resolve.PathEntries(c.Now) {
		// nvm 等工具切换版本时，PATH 不变，变的是链接指向哪里。
		if link, target := linkOf(e.Dir); link != "" {
			out.Add(`link\`+model.NormDir(link), map[string]string{"name": link, "value": target})
		}
	}

	if k, err := registry.OpenKey(registry.LOCAL_MACHINE, internetKey+`\Connections`, registry.QUERY_VALUE); err == nil {
		b, _, _ := k.GetBinaryValue("WinHttpSettings")
		k.Close()
		server, bypass := parseWinHTTP(b)
		out.Add(`proxy\winhttp`, map[string]string{"name": "系统服务代理（WinHTTP）", "server": redact.Text(server), "bypass": bypass})
	}

	err = each(root{registry.LOCAL_MACHINE, "", tcpipKey}, func(id string, k registry.Key) {
		if ns := str(k, "NameServer"); ns != "" { // 手动指定的 DNS；自动获取的会随网络变化，不记录
			name := regStr(registry.LOCAL_MACHINE, networkKey+id+`\Connection`, "Name")
			if name == "" {
				name = id
			}
			out.Add(`dns\`+strings.ToLower(id), map[string]string{"name": name + " 的 DNS", "value": ns})
		}
	})
	if err != nil {
		return nil, err
	}

	b, err := os.ReadFile(HostsFile())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("读取 hosts: %w", err)
	}
	for h, ip := range parseHosts(string(b)) {
		out.Add(`hosts\`+h, map[string]string{"name": h, "value": ip})
	}

	for _, r := range []root{{registry.CURRENT_USER, "用户", policyKey}, {registry.LOCAL_MACHINE, "系统", policyKey}} {
		if v := regStr(r.hive, r.path, "ExecutionPolicy"); v != "" {
			key := map[string]string{"用户": "user", "系统": "machine"}[r.name]
			out.Add(`execpolicy\`+key, map[string]string{"name": "PowerShell 脚本执行策略（" + r.name + "）", "value": v})
		}
	}
	return out, nil
}

// security 读取会降低安全性的设置。杀毒排除项只有管理员能看到。
func security(*Context) (model.Items, error) {
	out := model.Items{}
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, firewallKey, registry.QUERY_VALUE)
	if err != nil {
		return nil, fmt.Errorf("打开防火墙规则: %w", err)
	}
	defer k.Close()
	names, err := k.ReadValueNames(-1)
	if err != nil {
		return nil, err
	}
	for _, n := range names {
		f := parseFirewall(str(k, n))
		if f["Name"] == "" || strings.HasPrefix(f["Name"], "@") || f["AppPkgId"] != "" { // 系统自带的和商店应用的规则
			continue
		}
		state := ""
		if !strings.EqualFold(f["Active"], "TRUE") {
			state = "1"
		}
		out.Add(`firewall\`+strings.ToLower(n), map[string]string{"name": f["Name"], "action": f["Action"], "dir": f["Dir"],
			"program": f["App"], "ports": f["LPort"], "remote": f["RPort"], "disabled": state})
	}
	for _, kind := range []string{"Paths", "Processes", "Extensions"} {
		k, err := registry.OpenKey(registry.LOCAL_MACHINE, defenderKey+kind, registry.QUERY_VALUE)
		if err != nil {
			continue // 没有管理员权限
		}
		names, _ := k.ReadValueNames(-1)
		k.Close()
		for _, n := range names {
			out.Add(`defender\`+strings.ToLower(kind+`\`+n), map[string]string{"name": n, "kind": kind})
		}
	}
	if k, err := registry.OpenKey(registry.LOCAL_MACHINE, uacKey, registry.QUERY_VALUE); err == nil {
		state := "开启"
		if v, ok := num(k, "EnableLUA"); ok && v == 0 {
			state = "关闭"
		}
		k.Close()
		out.Add("uac", map[string]string{"name": "用户账户控制（UAC）", "value": state})
	}
	return out, nil
}

// linkOf 找出一个目录路径里的链接（符号链接或 Junction）以及它指向的位置。
func linkOf(dir string) (link, target string) {
	if !filepath.IsAbs(dir) || strings.HasPrefix(dir, `\\`) { // 网络位置可能很慢
		return "", ""
	}
	for d := filepath.Clean(dir); ; d = filepath.Dir(d) {
		if t, err := os.Readlink(d); err == nil && !strings.EqualFold(filepath.Clean(t), d) {
			return d, t
		}
		if filepath.Dir(d) == d {
			return "", ""
		}
	}
}

// place 是一处存放全局包的目录。
type place struct{ manager, dir string }

func packagePlaces(st model.State) []place {
	home, _ := os.UserHomeDir()
	roaming, local, data := os.Getenv("APPDATA"), os.Getenv("LOCALAPPDATA"), os.Getenv("PROGRAMDATA")
	var out []place
	seen := map[string]bool{}
	add := func(m, d string) {
		if k := m + model.NormDir(d); filepath.IsAbs(d) && !seen[k] {
			seen[k] = true
			out = append(out, place{m, d})
		}
	}
	add("npm", filepath.Join(roaming, "npm", "node_modules"))
	for _, e := range resolve.PathEntries(st) {
		// 全局安装的位置可以用 npm config set prefix 改到任何地方，共同点是命令文件旁边有 node_modules。
		if _, err := os.Stat(filepath.Join(e.Dir, "node_modules")); err == nil {
			add("npm", filepath.Join(e.Dir, "node_modules"))
		}
		if fi, err := os.Stat(filepath.Join(e.Dir, "python.exe")); err == nil && fi.Size() > 0 {
			add("pip", filepath.Join(e.Dir, "Lib", "site-packages"))
		}
	}
	for _, pat := range []string{filepath.Join(roaming, "Python", "Python3*", "site-packages"), filepath.Join(local, "Programs", "Python", "Python3*", "Lib", "site-packages")} {
		ds, _ := filepath.Glob(pat)
		for _, d := range ds {
			add("pip", d)
		}
	}
	add("cargo", filepath.Join(home, ".cargo"))
	add("dotnet", filepath.Join(home, ".dotnet", "tools", ".store"))
	add("uv", filepath.Join(roaming, "uv", "tools"))
	add("pipx", filepath.Join(home, "pipx", "venvs"))
	add("scoop", filepath.Join(home, "scoop", "apps"))
	add("choco", filepath.Join(data, "chocolatey", "lib"))
	add("vscode", filepath.Join(home, ".vscode", "extensions"))
	add("cursor", filepath.Join(home, ".cursor", "extensions"))
	return out
}

func packages(c *Context) (model.Items, error) {
	st := c.Now
	if st[model.Env] == nil {
		return nil, errors.New("没有读到环境变量，无法确定包的位置")
	}
	prev := c.Prev[model.Package]
	out := model.Items{}
	for _, p := range packagePlaces(st) {
		add := func(name, version string) {
			out.Add(p.manager+`\`+model.NormDir(p.dir)+`\`+strings.ToLower(name),
				map[string]string{"name": name, "version": version, "manager": p.manager, "dir": p.dir})
		}
		if p.manager == "cargo" {
			b, _ := os.ReadFile(filepath.Join(p.dir, ".crates.toml"))
			for n, v := range parseCrates(string(b)) {
				add(n, v)
			}
			continue
		}
		dirs, err := os.ReadDir(p.dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			for k, it := range prev { // 暂时读不到时沿用上次的结果，避免误报全部被删除
				if it.Get("dir") == p.dir {
					out[k] = it
				}
			}
			continue
		}
		for _, d := range dirs {
			n := d.Name()
			full := filepath.Join(p.dir, n)
			switch {
			case strings.HasPrefix(n, "."):
			case p.manager == "npm" && strings.HasPrefix(n, "@"):
				subs, _ := os.ReadDir(full)
				for _, s := range subs {
					add(n+"/"+s.Name(), npmVersion(filepath.Join(full, s.Name())))
				}
			case p.manager == "npm":
				if v := npmVersion(full); v != "" && n != "npm" && n != "corepack" { // 这两个随 Node.js 自带
					add(n, v)
				}
			case p.manager == "pip":
				if name, v, ok := parseDistInfo(n); ok {
					add(name, v)
				}
			case p.manager == "vscode" || p.manager == "cursor":
				if id, v, ok := parseExtension(n); ok {
					add(id, v)
				}
			case !d.IsDir():
			case p.manager == "dotnet":
				if vs, _ := os.ReadDir(full); len(vs) > 0 {
					add(n, vs[len(vs)-1].Name())
				}
			case p.manager == "scoop":
				if t, err := filepath.EvalSymlinks(filepath.Join(full, "current")); err == nil && n != "scoop" {
					add(n, filepath.Base(t))
				}
			default:
				add(n, "")
			}
		}
	}
	return out, nil
}

func npmVersion(dir string) string {
	b, err := os.ReadFile(filepath.Join(dir, "package.json"))
	if err != nil {
		return ""
	}
	var p struct{ Version string }
	if json.Unmarshal(b, &p) != nil {
		return ""
	}
	return p.Version
}

// configFiles 是会影响开发环境的配置文件：说明 → 位置。
func configFiles() [][2]string {
	home, _ := os.UserHomeDir()
	roaming, local := os.Getenv("APPDATA"), os.Getenv("LOCALAPPDATA")
	docs, err := windows.KnownFolderPath(windows.FOLDERID_Documents, 0)
	if err != nil {
		docs = filepath.Join(home, "Documents")
	}
	in := func(base string, parts ...string) string { return filepath.Join(append([]string{base}, parts...)...) }
	return [][2]string{
		{"Git 配置", in(home, ".gitconfig")}, {"npm 配置", in(home, ".npmrc")}, {"yarn 配置", in(home, ".yarnrc")},
		{"pip 配置", in(roaming, "pip", "pip.ini")}, {"pip 配置", in(home, "pip", "pip.ini")}, {"conda 配置", in(home, ".condarc")},
		{"cargo 配置", in(home, ".cargo", "config.toml")}, {"Maven 配置", in(home, ".m2", "settings.xml")}, {"Gradle 配置", in(home, ".gradle", "gradle.properties")},
		{"Docker 配置", in(home, ".docker", "config.json")}, {"Docker 配置", in(home, ".docker", "daemon.json")}, {"WSL 配置", in(home, ".wslconfig")},
		{"SSH 配置", in(home, ".ssh", "config")}, {"Bash 配置", in(home, ".bashrc")}, {"Bash 配置", in(home, ".bash_profile")}, {"Bash 配置", in(home, ".profile")},
		{"PowerShell 启动脚本", in(docs, "PowerShell", "Microsoft.PowerShell_profile.ps1")}, {"PowerShell 启动脚本", in(docs, "PowerShell", "profile.ps1")},
		{"Windows PowerShell 启动脚本", in(docs, "WindowsPowerShell", "Microsoft.PowerShell_profile.ps1")}, {"Windows PowerShell 启动脚本", in(docs, "WindowsPowerShell", "profile.ps1")},
		{"VS Code 设置", in(roaming, "Code", "User", "settings.json")}, {"Cursor 设置", in(roaming, "Cursor", "User", "settings.json")},
		{"Windows Terminal 设置", in(local, "Packages", "Microsoft.WindowsTerminal_8wekyb3d8bbwe", "LocalState", "settings.json")},
		{"Claude Code 设置", in(home, ".claude", "settings.json")}, {"Codex 设置", in(home, ".codex", "config.toml")}, {"Cursor MCP 设置", in(home, ".cursor", "mcp.json")},
	}
}

const maxConfig = 64 << 10 // 再大的文件只记录变没变

func configs(c *Context) (model.Items, error) {
	out := model.Items{}
	for _, f := range configFiles() {
		b, err := os.ReadFile(f[1])
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
			continue
		}
		key := strings.ToLower(f[1])
		if err != nil {
			if p := c.Prev[model.Config][key]; p != nil { // 正被别的程序占用
				out[key] = p
			}
			continue
		}
		a := map[string]string{"name": f[0], "path": f[1], "hash": redact.Fingerprint(c.Secret, string(b))}
		if len(b) <= maxConfig {
			a["text"] = redact.Text(string(b))
			a["hash"] = c.secretHash(string(b))
		}
		out.Add(key, a)
	}
	return out, nil
}

// WatchFiles 返回需要留意修改时间的文件和目录，用来尽快发现不经过注册表的变化。
func WatchFiles() []string {
	out := []string{HostsFile()}
	for _, f := range configFiles() {
		out = append(out, f[1])
	}
	st := model.State{}
	if items, err := env(&Context{}); err == nil {
		st[model.Env] = items
	}
	for _, p := range packagePlaces(st) {
		out = append(out, p.dir)
		if p.manager == "cargo" {
			out = append(out, filepath.Join(p.dir, ".crates.toml"))
		}
	}
	return out
}
