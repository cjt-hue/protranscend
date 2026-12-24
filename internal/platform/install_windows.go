package platform

import (
	"encoding/binary"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"github.com/cjt-hue/protranscend/internal/model"
	"github.com/cjt-hue/protranscend/internal/resolve"
	"github.com/cjt-hue/protranscend/internal/sysmon"
	"github.com/cjt-hue/protranscend/internal/winapi"
)

const (
	runKey   = `Software\Microsoft\Windows\CurrentVersion\Run`
	runName  = "whodid"
	taskName = "whodid"
	mainExe  = "whodid.exe"
	quietExe = "whodidw.exe" // 与 whodid.exe 相同，但不显示控制台窗口
)

func installDirs() (normal, elevated string, err error) {
	l, err := windows.KnownFolderPath(windows.FOLDERID_LocalAppData, 0)
	if err != nil {
		return "", "", err
	}
	p, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, 0)
	return filepath.Join(l, "Programs", "whodid"), filepath.Join(p, "whodid"), err
}

// Install 复制程序、加入用户 PATH、设置登录时自动记录，并立即开始。
// enhanced 时以管理员权限运行，才能读取 Sysmon 日志；程序放在 Program Files，
// 否则普通程序可以替换掉这个会以管理员身份启动的文件。
func Install(enhanced bool, say func(string)) error {
	if enhanced && !winapi.Elevated() {
		return errors.New("增强模式需要在管理员终端里安装")
	}
	normal, elevated, err := installDirs()
	if err != nil {
		return err
	}
	dir := normal
	if enhanced {
		dir = elevated
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	src := filepath.Dir(self)
	for _, n := range []string{mainExe, quietExe} {
		if _, err := os.Stat(filepath.Join(src, n)); err != nil {
			return fmt.Errorf("缺少 %s，请保证 %s 和 %s 在同一个文件夹里", n, mainExe, quietExe)
		}
	}
	if err := StopWatch(); err != nil {
		return err
	}
	if !strings.EqualFold(src, dir) {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		for _, n := range []string{mainExe, quietExe} {
			if err := copyFile(filepath.Join(src, n), filepath.Join(dir, n)); err != nil {
				return err
			}
		}
		say("程序已复制到 " + dir)
	}
	if err := editUserPath(dir, true); err != nil {
		return fmt.Errorf("加入 PATH: %w", err)
	}
	say("已加入用户 PATH，新开的终端可以直接输入 whodid")
	if err := addRescue(dir); err != nil {
		say("注意：没能建急救入口：" + err.Error())
	} else {
		say("开始菜单里有“whodid 急救”；PATH 坏了时也可以按 Win+R 输入 whodid rescue")
	}

	quiet := filepath.Join(dir, quietExe)
	if enhanced {
		if err := deleteRun(); err != nil {
			return err
		}
		if err := createTask(quiet); err != nil {
			return err
		}
		say("已创建登录时启动的计划任务（管理员权限）")
		return run("schtasks", "/run", "/tn", taskName)
	}
	if taskExists() {
		return errors.New("已经安装了增强模式；要改回普通模式，请先在管理员终端里执行 whodid uninstall")
	}
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	if err := k.SetStringValue(runName, `"`+quiet+`" watch`); err != nil {
		return err
	}
	say("已设置登录时自动开始记录")
	cmd := exec.Command(quiet, "watch")
	cmd.SysProcAttr = winapi.HideWindow()
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

// Uninstall 撤销 Install 做的事，不删除记录数据。
func Uninstall(say func(string)) error {
	normal, elevated, err := installDirs()
	if err != nil {
		return err
	}
	if taskExists() && !winapi.Elevated() {
		return errors.New("增强模式需要在管理员终端里卸载")
	}
	if err := StopWatch(); err != nil {
		return err
	}
	if taskExists() {
		if err := run("schtasks", "/delete", "/f", "/tn", taskName); err != nil {
			return err
		}
	}
	if err := removeRescue(); err != nil {
		return err
	}
	if err := deleteRun(); err != nil {
		return err
	}
	self, _ := os.Executable()
	for _, dir := range []string{normal, elevated} {
		if err := editUserPath(dir, false); err != nil {
			return err
		}
		for _, n := range []string{quietExe, mainExe} {
			p := filepath.Join(dir, n)
			if err := os.Remove(p); err == nil || errors.Is(err, os.ErrNotExist) {
				continue
			} else if !strings.EqualFold(p, self) {
				return err
			}
			// 正在运行的程序不能删除自己，等它退出后由另一个进程删除。
			cmd := exec.Command(winapi.System("cmd.exe"))
			cmd.SysProcAttr = winapi.HideWindow()
			cmd.SysProcAttr.CmdLine = fmt.Sprintf(`cmd.exe /d /c ""%s" -n 3 127.0.0.1 >nul & del "%s" & rmdir "%s""`, winapi.System("ping"), p, dir)
			if err := cmd.Start(); err != nil {
				return err
			}
		}
		os.Remove(dir) // 只有空目录才会被删除
	}
	say("已停止记录并移除程序、自启项和 PATH 设置")
	return nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func deleteRun() error {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer k.Close()
	if err := k.DeleteValue(runName); err != nil && !errors.Is(err, registry.ErrNotExist) {
		return err
	}
	return nil
}

// editUserPath 只增减自己的目录，保持其余内容和值的类型不变。
func editUserPath(dir string, add bool) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, "Environment", registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	old, typ, err := k.GetStringValue("Path")
	if errors.Is(err, registry.ErrNotExist) {
		if !add {
			return nil
		}
		typ = registry.EXPAND_SZ
	} else if err != nil {
		return err
	}
	value, changed := pathWith(old, dir, add)
	if !changed {
		return nil
	}
	if typ == registry.EXPAND_SZ {
		err = k.SetExpandStringValue("Path", value)
	} else {
		err = k.SetStringValue("Path", value)
	}
	if err != nil {
		return err
	}
	broadcastEnvironment()
	return nil
}

// broadcastEnvironment 通知资源管理器，之后新开的终端才会用上新的环境变量。
func broadcastEnvironment() {
	const wmSettingChange, abortIfHung = 0x1A, 0x2
	name, _ := windows.UTF16PtrFromString("Environment")
	windows.NewLazySystemDLL("user32.dll").NewProc("SendMessageTimeoutW").Call(
		0xffff, wmSettingChange, 0, uintptr(unsafe.Pointer(name)), abortIfHung, 2000, 0)
}

func taskExists() bool { return run("schtasks", "/query", "/tn", taskName) == nil }

func createTask(exe string) error {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	sid := u.User.Sid.String()
	var esc strings.Builder
	xml.EscapeText(&esc, []byte(exe))
	// 默认的计划任务用电池时不启动，且 72 小时后强制停止，所以要写明设置。
	text := `<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
<Triggers><LogonTrigger><Enabled>true</Enabled><UserId>` + sid + `</UserId></LogonTrigger></Triggers>
<Principals><Principal id="Author"><UserId>` + sid + `</UserId><LogonType>InteractiveToken</LogonType><RunLevel>HighestAvailable</RunLevel></Principal></Principals>
<Settings><MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy><DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
<StopIfGoingOnBatteries>false</StopIfGoingOnBatteries><ExecutionTimeLimit>PT0S</ExecutionTimeLimit><Priority>7</Priority></Settings>
<Actions Context="Author"><Exec><Command>` + esc.String() + `</Command><Arguments>watch</Arguments></Exec></Actions></Task>`
	f, err := os.CreateTemp("", "whodid-*.xml")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = binary.Write(f, binary.LittleEndian, append([]uint16{0xfeff}, utf16.Encode([]rune(text))...))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return run("schtasks", "/create", "/f", "/tn", taskName, "/xml", f.Name())
}

func run(name string, args ...string) error {
	cmd := exec.Command(winapi.System(name), args...)
	cmd.SysProcAttr = winapi.HideWindow()
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%s %s: %w：%s", name, args[0], err, strings.TrimSpace(string(out)))
	}
	return nil
}

func sysmonService() string {
	for _, n := range []string{"Sysmon", "Sysmon64", "Sysmon64a"} {
		k, err := registry.OpenKey(registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Services\`+n, registry.QUERY_VALUE)
		if err == nil {
			k.Close()
			return n
		}
	}
	return ""
}

// SysmonState 描述 Sysmon 当前是否可用。
func SysmonState() string {
	err := winapi.ReadEvents(sysmon.Channel, "*", true, func(string) bool { return false })
	switch {
	case errors.Is(err, winapi.ErrNoAccess):
		return "已启用，但当前没有管理员权限，读不到日志"
	case err != nil || sysmonService() == "":
		return "未启用（来源判断只能靠推测）"
	}
	return "已启用"
}

// SysmonOn 启用 Windows 自带的 Sysmon。已经有 Sysmon 时保持原样，返回 false。
func SysmonOn(say func(string)) (bool, error) {
	if !winapi.Elevated() {
		return false, errors.New("启用 Sysmon 需要管理员终端")
	}
	if n := sysmonService(); n != "" {
		say("系统里已经有 Sysmon（服务 " + n + "），保留它原来的配置，直接使用它的日志")
		return false, nil
	}
	say("正在启用 Windows 自带的 Sysmon，可能需要几分钟……")
	if err := run("powershell", "-NoProfile", "-Command",
		"$ErrorActionPreference='Stop'; Enable-WindowsOptionalFeature -Online -NoRestart -FeatureName Sysmon | Out-Null"); err != nil {
		return false, fmt.Errorf("这个版本的 Windows 没有自带 Sysmon，或启用失败；可以改用微软 Sysinternals 网站上的独立版本：%w", err)
	}
	dir, err := os.MkdirTemp("", "whodid-sysmon")
	if err != nil {
		return false, err
	}
	defer os.RemoveAll(dir)
	cfg := filepath.Join(dir, "config.xml")
	if err := os.WriteFile(cfg, []byte(sysmon.Config), 0o600); err != nil {
		return false, err
	}
	if err := run(sysmonExe(), "-accepteula", "-i", cfg); err != nil {
		return false, fmt.Errorf("Sysmon 已启用但没有启动成功，可能需要重启电脑后再执行一次：%w", err)
	}
	say("Sysmon 已启用，只记录进程启动和少数关键位置的写入")
	return true, nil
}

func sysmonExe() string { return filepath.Join(os.Getenv("SystemRoot"), "System32", "Sysmon.exe") }

// SysmonOff 停用由 SysmonOn 启用的 Sysmon。
func SysmonOff(say func(string)) error {
	if !winapi.Elevated() {
		return errors.New("停用 Sysmon 需要管理员终端")
	}
	if sysmonService() != "" {
		if err := run(sysmonExe(), "-accepteula", "-u"); err != nil {
			return err
		}
	}
	if err := run("powershell", "-NoProfile", "-Command",
		"$ErrorActionPreference='Stop'; Disable-WindowsOptionalFeature -Online -NoRestart -FeatureName Sysmon | Out-Null"); err != nil {
		return err
	}
	say("Sysmon 已停用")
	return nil
}

// 供 editUserPath 使用。
func pathWith(old, dir string, add bool) (string, bool) {
	var keep []string
	found := false
	for _, d := range strings.Split(old, ";") {
		if model.NormDir(d) == model.NormDir(dir) {
			found = true
			if !add {
				continue
			}
		}
		keep = append(keep, d)
	}
	if found == add {
		return old, false
	}
	if add {
		if len(resolve.SplitPath(old)) == 0 {
			return dir, true
		}
		// 保留原来结尾的分号，这样移除时能恢复得和原来一模一样。
		if strings.HasSuffix(old, ";") {
			return old + dir + ";", true
		}
		return old + ";" + dir, true
	}
	return strings.Join(keep, ";"), true
}
