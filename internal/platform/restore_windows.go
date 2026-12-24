package platform

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"github.com/cjt-hue/protranscend/internal/agent"
	"github.com/cjt-hue/protranscend/internal/collect"
	"github.com/cjt-hue/protranscend/internal/model"
	"github.com/cjt-hue/protranscend/internal/redact"
	"github.com/cjt-hue/protranscend/internal/revert"
	"github.com/cjt-hue/protranscend/internal/winapi"
)

// Unseal 解密保存过的旧值。
func Unseal(b []byte) ([]byte, error) { return winapi.Unprotect(b) }

// Interactive 判断现在是不是用户本人在终端里操作：输入来自真正的终端窗口，并且不是由 AI 工具启动的。
func Interactive() error {
	var mode uint32
	if windows.GetConsoleMode(windows.Handle(os.Stdin.Fd()), &mode) != nil {
		return errors.New("撤销需要你本人确认，请在 PowerShell 或 Windows Terminal 里直接运行，不能通过管道或 AI 运行")
	}
	ps, err := winapi.Processes()
	if err != nil {
		return err
	}
	byPID := map[uint32]int{}
	for i, p := range ps {
		byPID[p.PID] = i
	}
	i, ok := byPID[uint32(os.Getpid())]
	for n := 0; ok && n < 64; n++ {
		if name, editor := agent.Identify(ps[i].Path, ""); name != "" && !editor {
			return fmt.Errorf("检测到这条命令是从 %s 里运行的；撤销需要你本人确认，请自己打开一个终端再运行", name)
		}
		child := ps[i]
		if i, ok = byPID[child.Parent]; ok && ps[i].Started.After(child.Started) {
			break // 进程号已被别的程序重新使用
		}
	}
	return nil
}

// Restore 把一个对象写回变化之前的值。reveal 按指纹取出加密保存的原值；removedDir 用来存放移走的启动文件。
func Restore(c *model.Change, reveal func(hash string) (string, error), removedDir string) error {
	switch c.Category {
	case model.Env:
		return restoreEnv(c, reveal)
	case model.Autostart:
		return restoreAutostart(c, reveal, removedDir)
	case model.Assoc:
		return restoreClass(c)
	case model.Setting:
		return restoreSetting(c, reveal, removedDir)
	case model.Config:
		return restoreFile(c, reveal, removedDir)
	}
	return errors.New("不支持撤销这类变化")
}

// backup 在覆盖或移走一个文件之前，把现在的内容另存一份。
func backup(c *model.Change, path, dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	err := copyFile(path, filepath.Join(dir, fmt.Sprintf("%d-%s", c.ID, filepath.Base(path))))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func restoreFile(c *model.Change, reveal func(string) (string, error), dir string) error {
	path := c.Current().Get("path")
	text := ""
	if c.Old != nil {
		var err error
		if text, err = reveal(c.Old.Get("hash")); err != nil {
			return err
		}
	}
	if err := backup(c, path, dir); err != nil {
		return err
	}
	if c.Old == nil {
		return os.Remove(path)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(text), 0o644)
}

func restoreSetting(c *model.Change, reveal func(string) (string, error), dir string) error {
	kind, rest, _ := strings.Cut(c.Key, `\`)
	switch {
	case c.Key == `proxy\user`:
		return restoreProxy(c, reveal)
	case c.Key == `proxy\winhttp`:
		if s := c.Old.Get("server"); s != "" {
			args := []string{"winhttp", "set", "proxy", "proxy-server=" + s}
			if b := c.Old.Get("bypass"); b != "" {
				args = append(args, "bypass-list="+b)
			}
			return run("netsh", args...)
		}
		return run("netsh", "winhttp", "reset", "proxy")
	case kind == "hosts":
		p := collect.HostsFile()
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if err := backup(c, p, dir); err != nil {
			return err
		}
		return os.WriteFile(p, []byte(revert.EditHosts(string(b), rest, c.Old.Get("value"))), 0o644)
	case kind == "execpolicy":
		hive := registry.CURRENT_USER
		if rest == "machine" {
			hive = registry.LOCAL_MACHINE
		}
		k, _, err := registry.CreateKey(hive, `SOFTWARE\Microsoft\PowerShell\1\ShellIds\Microsoft.PowerShell`, registry.QUERY_VALUE|registry.SET_VALUE)
		if err != nil {
			return err
		}
		defer k.Close()
		if v := c.Old.Get("value"); v != "" {
			return k.SetStringValue("ExecutionPolicy", v)
		}
		return deleteValue(k, "ExecutionPolicy")
	}
	return errors.New("不支持撤销这项设置")
}

// Remove 运行撤销所需的命令。删除服务和计划任务之前先导出，方便以后恢复。
func Remove(c *model.Change, dir string) error {
	args := revert.Command(c)
	if args == nil {
		return errors.New("没有可以运行的命令")
	}
	name := c.Current().Get("name")
	if c.Category == model.Service || c.Category == model.Task {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	switch c.Category {
	case model.Service:
		if err := run("reg.exe", "export", `HKLM\SYSTEM\CurrentControlSet\Services\`+name, filepath.Join(dir, fmt.Sprintf("%d-service.reg", c.ID)), "/y"); err != nil {
			return fmt.Errorf("备份服务: %w", err)
		}
		_ = run("sc.exe", "stop", name) // 没在运行时会失败，不影响删除
	case model.Task:
		out, err := exec.Command("schtasks.exe", "/query", "/xml", "/tn", name).Output()
		if err != nil {
			return fmt.Errorf("备份计划任务: %w", err)
		}
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d-task.xml", c.ID)), out, 0o600); err != nil {
			return err
		}
	}
	// npm、code 等是批处理文件，LookPath 会按 PATHEXT 找到它们；名称已经检查过格式。
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("运行 %s: %w", strings.Join(args, " "), err)
	}
	return nil
}

// Uninstaller 描述怎样卸载一个软件。
type Uninstaller struct {
	Text string // 给用户看的命令
	exe  string
	args string
	id   string // 商店应用的名称
}

// FindUninstaller 读取软件登记的卸载程序。
func FindUninstaller(key string) (*Uninstaller, error) {
	scope, id, _ := strings.Cut(key, `\`)
	if scope == "appx" {
		name, _, _ := strings.Cut(id, "_")
		return &Uninstaller{Text: "Remove-AppxPackage " + name, id: name}, nil
	}
	hive, path := registry.LOCAL_MACHINE, `Software\Microsoft\Windows\CurrentVersion\Uninstall\`
	switch scope {
	case "hkcu":
		hive = registry.CURRENT_USER
	case "hklm32":
		path = `Software\WOW6432Node\Microsoft\Windows\CurrentVersion\Uninstall\`
	}
	k, err := registry.OpenKey(hive, path+id, registry.QUERY_VALUE)
	if err != nil {
		return nil, errors.New("系统里已经没有它的卸载信息")
	}
	defer k.Close()
	if msi, _, err := k.GetIntegerValue("WindowsInstaller"); err == nil && msi == 1 && strings.HasPrefix(id, "{") {
		return &Uninstaller{Text: "msiexec.exe /x " + id, exe: "msiexec.exe", args: "/x " + id}, nil // 登记的命令常常是“修改”而不是“卸载”
	}
	s, _, err := k.GetStringValue("UninstallString")
	if err != nil || strings.TrimSpace(s) == "" {
		return nil, errors.New("它没有提供卸载程序，请在“设置 > 应用”里查看")
	}
	exe, args := splitCommand(s)
	return &Uninstaller{Text: redact.Command(s), exe: exe, args: args}, nil
}

// splitCommand 拆出程序和参数。没有引号又含空格时，取最长的、确实存在的文件。
func splitCommand(s string) (exe, args string) {
	s = strings.TrimSpace(s)
	if v, err := registry.ExpandString(s); err == nil {
		s = v
	}
	if strings.HasPrefix(s, `"`) {
		exe, args, _ = strings.Cut(s[1:], `"`)
		return exe, strings.TrimSpace(args)
	}
	for i := len(s); i > 0; i = strings.LastIndexByte(s[:i], ' ') {
		for _, p := range []string{s[:i], s[:i] + ".exe"} {
			if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
				return p, strings.TrimSpace(s[i:])
			}
		}
	}
	exe, args, _ = strings.Cut(s, " ")
	return exe, strings.TrimSpace(args)
}

// Start 打开卸载程序。它可能要求管理员权限，也可能马上退出、由另一个进程继续，所以不在这里等待。
func (u *Uninstaller) Start(quiet bool) error {
	if u.id != "" {
		return run("powershell", "-NoProfile", "-Command", "$ErrorActionPreference='Stop'; Get-AppxPackage -Name '"+strings.ReplaceAll(u.id, "'", "''")+"' | Remove-AppxPackage")
	}
	args := u.args
	if quiet && u.exe == "msiexec.exe" {
		args += " /qn /norestart"
	}
	verb, _ := windows.UTF16PtrFromString("open")
	exe, err := windows.UTF16PtrFromString(u.exe)
	if err != nil {
		return err
	}
	a, err := windows.UTF16PtrFromString(args)
	if err != nil {
		return err
	}
	return windows.ShellExecute(0, verb, exe, a, nil, windows.SW_SHOWNORMAL)
}

// setString 写入字符串，尽量保持原来的类型；含 %变量% 的内容必须用可展开的类型。
func setString(k registry.Key, name, value string, plain bool) error {
	_, typ, err := k.GetStringValue(name)
	if plain || !strings.Contains(value, "%") && (err != nil || typ != registry.EXPAND_SZ) {
		return k.SetStringValue(name, value)
	}
	return k.SetExpandStringValue(name, value)
}

func deleteValue(k registry.Key, name string) error {
	if err := k.DeleteValue(name); err != nil && !errors.Is(err, registry.ErrNotExist) {
		return err
	}
	return nil
}

func restoreEnv(c *model.Change, reveal func(string) (string, error)) error {
	hive, path := registry.CURRENT_USER, "Environment"
	if strings.HasPrefix(c.Key, model.ScopeSystem+`\`) {
		hive, path = registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Control\Session Manager\Environment`
	}
	k, err := registry.OpenKey(hive, path, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return fmt.Errorf("打开环境变量: %w", err)
	}
	defer k.Close()
	name := c.Current().Get("name")
	if c.Old == nil {
		err = deleteValue(k, name)
	} else {
		value := c.Old.Get("value")
		if h := c.Old.Get("hash"); h != "" {
			if value, err = reveal(h); err != nil {
				return err
			}
		}
		err = setString(k, c.Old.Get("name"), value, c.Old.Get("type") == "REG_SZ")
	}
	if err != nil {
		return err
	}
	broadcastEnvironment()
	return nil
}

func restoreAutostart(c *model.Change, reveal func(string) (string, error), removedDir string) error {
	it := c.Current()
	if f := it.Get("file"); f != "" { // 新增的启动文件：移走而不是删除
		if err := os.MkdirAll(removedDir, 0o700); err != nil {
			return err
		}
		dst := filepath.Join(removedDir, fmt.Sprintf("%d-%s", c.ID, filepath.Base(f)))
		if err := copyFile(f, dst); err != nil {
			return err
		}
		return os.Remove(f)
	}
	scope, sub, _ := strings.Cut(it.Get("regkey"), `\`)
	hive, path, approved := registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\`+sub, "Run"
	switch scope {
	case "hklm64":
		hive = registry.LOCAL_MACHINE
	case "hklm32":
		hive, path, approved = registry.LOCAL_MACHINE, `Software\WOW6432Node\Microsoft\Windows\CurrentVersion\`+sub, "Run32"
	}
	name := it.Get("name")
	if c.Old.Get("raw") != c.New.Get("raw") {
		k, _, err := registry.CreateKey(hive, path, registry.QUERY_VALUE|registry.SET_VALUE)
		if err != nil {
			return fmt.Errorf("打开自启项: %w", err)
		}
		defer k.Close()
		if c.Old == nil {
			return deleteValue(k, name)
		}
		cmd, err := reveal(c.Old.Get("raw"))
		if err != nil {
			return err
		}
		if err := setString(k, name, cmd, false); err != nil {
			return err
		}
	}
	if c.Old.Get("disabled") == c.New.Get("disabled") {
		return nil
	}
	k, _, err := registry.CreateKey(hive, `Software\Microsoft\Windows\CurrentVersion\Explorer\StartupApproved\`+approved, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	flag := make([]byte, 12) // 首字节 2 表示启用，3 表示禁用
	flag[0] = 2
	if c.Old.Get("disabled") != "" {
		flag[0] = 3
	}
	return k.SetBinaryValue(name, flag)
}

func restoreClass(c *model.Change) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, `Software\Classes\`+c.Key, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	if old := c.Old.Get("class"); old != "" {
		err = k.SetStringValue("", old)
	} else {
		err = deleteValue(k, "")
	}
	if err != nil {
		return err
	}
	const assocChanged = 0x08000000
	windows.NewLazySystemDLL("shell32.dll").NewProc("SHChangeNotify").Call(assocChanged, 0, 0, 0)
	return nil
}

// restoreProxy 通过系统接口设置代理，这样正在运行的程序会立刻知道。
func restoreProxy(c *model.Change, reveal func(string) (string, error)) error {
	if c.Old == nil {
		return errors.New("没有改动之前的代理设置")
	}
	raw, err := reveal(c.Old.Get("raw"))
	if err != nil {
		return err
	}
	server, pac, _ := strings.Cut(raw, "\n")
	type option struct {
		id    uint32
		value uintptr
	}
	type list struct {
		size       uint32
		connection *uint16
		count, bad uint32
		options    *option
	}
	const (
		perConnection, settingsChanged, refresh    = 75, 39, 37
		optFlags, optServer, optBypass, optPAC     = 1, 2, 3, 4
		flagDirect, flagProxy, flagPAC, flagDetect = 1, 2, 4, 8
	)
	dll := windows.NewLazySystemDLL("wininet.dll")
	cur := option{id: optFlags}
	l := list{count: 1, options: &cur}
	l.size = uint32(unsafe.Sizeof(l))
	n := l.size
	flags := uintptr(flagDirect)
	if r, _, _ := dll.NewProc("InternetQueryOptionW").Call(0, perConnection, uintptr(unsafe.Pointer(&l)), uintptr(unsafe.Pointer(&n))); r != 0 {
		flags |= cur.value & flagDetect // “自动检测设置”没有记录，保持现状
	}
	if c.Old.Get("state") == "开启" {
		flags |= flagProxy
	}
	if pac != "" {
		flags |= flagPAC
	}
	text := func(s string) uintptr {
		p, _ := windows.UTF16PtrFromString(s)
		keep = append(keep, p)
		return uintptr(unsafe.Pointer(p))
	}
	defer func() { keep = nil }()
	opts := []option{{optFlags, flags}, {optServer, text(server)}, {optBypass, text(c.Old.Get("bypass"))}, {optPAC, text(pac)}}
	l = list{count: uint32(len(opts)), options: &opts[0]}
	l.size = uint32(unsafe.Sizeof(l))
	set := dll.NewProc("InternetSetOptionW")
	if r, _, err := set.Call(0, perConnection, uintptr(unsafe.Pointer(&l)), uintptr(l.size)); r == 0 {
		return fmt.Errorf("设置系统代理: %w", err)
	}
	set.Call(0, settingsChanged, 0, 0)
	set.Call(0, refresh, 0, 0)
	return nil
}

var keep []*uint16 // 让字符串在系统调用期间不被回收
