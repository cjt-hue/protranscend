package platform

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"github.com/cjt-hue/protranscend/internal/agent"
	"github.com/cjt-hue/protranscend/internal/collect"
	"github.com/cjt-hue/protranscend/internal/engine"
	"github.com/cjt-hue/protranscend/internal/model"
	"github.com/cjt-hue/protranscend/internal/sysmon"
	"github.com/cjt-hue/protranscend/internal/winapi"
)

// System 返回真实系统的能力。
func System() (engine.System, error) {
	sys := engine.System{Elevated: winapi.Elevated, Signer: winapi.Signer, WinDir: collect.WinDir(), ReadSysmon: readSysmon, Encrypt: winapi.Protect}
	if home, err := os.UserHomeDir(); err == nil {
		sys.Commands = func(since time.Time) []agent.Command { return agent.Commands(home, since) }
	}
	for _, c := range collect.All() {
		sys.Sources = append(sys.Sources, engine.Source{Category: c.Category, Privileged: c.Privileged,
			Collect: func(in engine.Input) (model.Items, error) {
				return c.Collect(&collect.Context{Secret: in.Secret, Prev: in.Prev, Now: in.Now, Seal: in.Seal})
			}})
	}
	return sys, nil
}

func readSysmon(after uint64, each func(string) bool) error {
	const ids = `(EventID=1 or EventID=11 or EventID=12 or EventID=13 or EventID=14)`
	// 日志被清空后编号会从头开始；发现最新编号比书签还小，就从头读。
	var newest uint64
	err := winapi.ReadEvents(sysmon.Channel, "*", true, func(x string) bool {
		newest = sysmon.RecordID(x)
		return false
	})
	switch {
	case errors.Is(err, winapi.ErrNoChannel):
		return engine.ErrNoSysmon
	case errors.Is(err, winapi.ErrNoAccess):
		return engine.ErrSysmonNoAccess
	case err != nil:
		return err
	}
	if newest < after {
		after = 0
	}
	return winapi.ReadEvents(sysmon.Channel, fmt.Sprintf(`*[System[%s and EventRecordID>%d]]`, ids, after), false, each)
}

// DataDir 返回数据目录，可用环境变量 WHODID_DATA 指定。
func DataDir() (string, error) {
	if d := os.Getenv("WHODID_DATA"); d != "" {
		return filepath.Abs(d)
	}
	d, err := windows.KnownFolderPath(windows.FOLDERID_LocalAppData, 0)
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "whodid"), nil
}

// Processes 列出正在运行的进程及其承载的服务。
func Processes() ([]model.Process, error) {
	ps, err := winapi.Processes()
	if err != nil {
		return nil, err
	}
	svc, _ := winapi.ServicesByPID() // 读不到时只是少一点说明
	out := make([]model.Process, len(ps))
	for i, p := range ps {
		out[i] = model.Process{PID: p.PID, Parent: p.Parent, Name: p.Name, Path: p.Path, Started: p.Started, Services: svc[p.PID]}
	}
	return out, nil
}

// Listeners 列出被占用的端口。
func Listeners() ([]model.Socket, error) {
	ss, err := winapi.Listeners()
	if err != nil {
		return nil, err
	}
	out := make([]model.Socket, len(ss))
	for i, s := range ss {
		out[i] = model.Socket(s)
	}
	return out, nil
}

// CurrentPath 返回当前终端正在使用的 PATH，它可能比系统设置旧。
func CurrentPath() string { return os.Getenv("PATH") }

// Notify 监听注册表，有变化时往通道里发送位置。
func Notify(ctx context.Context) (<-chan string, error) {
	const cv = `Software\Microsoft\Windows\CurrentVersion\`
	const cv32 = `Software\WOW6432Node\Microsoft\Windows\CurrentVersion\`
	keys := []winapi.WatchKey{
		{Hive: registry.LOCAL_MACHINE, Path: `SYSTEM\CurrentControlSet\Control\Session Manager\Environment`},
		{Hive: registry.CURRENT_USER, Path: `Environment`},
		{Hive: registry.LOCAL_MACHINE, Path: cv + `Uninstall`, Subtree: true},
		{Hive: registry.LOCAL_MACHINE, Path: cv32 + `Uninstall`, Subtree: true},
		{Hive: registry.CURRENT_USER, Path: cv + `Uninstall`, Subtree: true},
		// 服务键下的值变动非常频繁，只关心服务的增减；其余改动由定期核对发现。
		{Hive: registry.LOCAL_MACHINE, Path: `SYSTEM\CurrentControlSet\Services`, NamesOnly: true},
		{Hive: registry.CURRENT_USER, Path: cv + `Internet Settings`},
		{Hive: registry.LOCAL_MACHINE, Path: cv + `Internet Settings\Connections`},
		{Hive: registry.LOCAL_MACHINE, Path: `SYSTEM\CurrentControlSet\Services\SharedAccess\Parameters\FirewallPolicy\FirewallRules`},
	}
	for _, r := range []string{"Run", "RunOnce"} {
		keys = append(keys, winapi.WatchKey{Hive: registry.CURRENT_USER, Path: cv + r}, winapi.WatchKey{Hive: registry.LOCAL_MACHINE, Path: cv + r},
			winapi.WatchKey{Hive: registry.LOCAL_MACHINE, Path: cv32 + r})
	}
	out := make(chan string, 1)
	reopen := make(chan struct{})
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				select {
				case reopen <- struct{}{}:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	changed := func(p string) {
		select {
		case out <- p: // 已有未处理的通知时不必排队
		default:
		}
	}
	go winapi.WatchRegistry(ctx, keys, reopen, changed)
	go watchFiles(ctx, changed)
	return out, nil
}

// watchFiles 每隔几秒看一眼配置文件和全局包目录的修改时间。只有几十个位置，
// 比监听整个用户目录省事：用户目录里有大量无关文件在不停变化。
func watchFiles(ctx context.Context, changed func(string)) {
	stamp := func(p string) time.Time {
		if fi, err := os.Stat(p); err == nil {
			return fi.ModTime()
		}
		return time.Time{}
	}
	last := map[string]time.Time{}
	var files []string
	for round := 0; ; round++ {
		if round%120 == 0 { // 每十分钟重新确定一次位置，PATH 可能变了
			files = collect.WatchFiles()
		}
		for _, f := range files {
			t := stamp(f)
			if old, ok := last[f]; ok && !old.Equal(t) {
				changed(f)
			}
			last[f] = t
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}

const (
	lockName = `Local\whodid-watch`
	stopName = `Local\whodid-stop`
)

// ErrRunning 表示后台记录已经在运行。
var ErrRunning = errors.New("后台记录已经在运行")

// WatchLock 保证同一登录会话只有一个后台记录，并在收到停止信号时结束返回的 ctx。
func WatchLock(parent context.Context) (context.Context, error) {
	name, _ := windows.UTF16PtrFromString(lockName)
	h, err := windows.CreateMutex(nil, false, name)
	if err == windows.ERROR_ALREADY_EXISTS || err == windows.ERROR_ACCESS_DENIED {
		if h != 0 {
			windows.CloseHandle(h)
		}
		return nil, ErrRunning
	}
	if err != nil {
		return nil, err
	}
	stop, _ := windows.UTF16PtrFromString(stopName)
	ev, err := windows.CreateEvent(nil, 1, 0, stop)
	if err != nil && err != windows.ERROR_ALREADY_EXISTS {
		return nil, err
	}
	windows.ResetEvent(ev)
	ctx, cancel := context.WithCancel(parent)
	go func() { // 互斥量和事件在进程退出时自动释放
		windows.WaitForSingleObject(ev, windows.INFINITE)
		cancel()
	}()
	return ctx, nil
}

// WatchRunning 判断后台记录是否在运行。
func WatchRunning() bool {
	name, _ := windows.UTF16PtrFromString(lockName)
	h, err := windows.OpenMutex(windows.SYNCHRONIZE, false, name)
	if err == nil {
		windows.CloseHandle(h)
	}
	return err == nil || err == windows.ERROR_ACCESS_DENIED
}

// StopWatch 通知后台记录退出，并等待它结束。
func StopWatch() error {
	if !WatchRunning() {
		return nil
	}
	name, _ := windows.UTF16PtrFromString(stopName)
	ev, err := windows.OpenEvent(windows.EVENT_MODIFY_STATE, false, name)
	if err == windows.ERROR_ACCESS_DENIED {
		return errors.New("后台记录以管理员身份运行，请在管理员终端里执行")
	}
	if err != nil {
		return err
	}
	defer windows.CloseHandle(ev)
	if err := windows.SetEvent(ev); err != nil {
		return err
	}
	for range 100 {
		if !WatchRunning() {
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	return errors.New("后台记录没有按时退出")
}

// HomeDirs 返回用户目录的完整写法和 8.3 短写法。
func HomeDirs() []string {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	out := []string{home}
	long, err := windows.UTF16PtrFromString(home)
	if err != nil {
		return out
	}
	buf := make([]uint16, windows.MAX_LONG_PATH)
	if n, err := windows.GetShortPathName(long, &buf[0], uint32(len(buf))); err == nil && n > 0 && int(n) < len(buf) {
		if short := windows.UTF16ToString(buf[:n]); short != home {
			out = append(out, short)
		}
	}
	return out
}
