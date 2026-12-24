package platform

import (
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/windows/registry"

	"github.com/cjt-hue/protranscend/internal/attribute"
	"github.com/cjt-hue/protranscend/internal/health"
	"github.com/cjt-hue/protranscend/internal/model"
	"github.com/cjt-hue/protranscend/internal/winapi"
)

// 每个日志只取与错误和安装有关的事件。
var healthQueries = map[string]string{
	"Application": `*[System[Level=1 or Level=2 or (Provider[@Name='MsiInstaller'] and (EventID=1033 or EventID=1034))]]`,
	"System": `*[System[Level=1 or Level=2 or (Provider[@Name='Display'] and EventID=4101) or Provider[@Name='disk'] or Provider[@Name='Microsoft-Windows-WHEA-Logger']
		or (Provider[@Name='Microsoft-Windows-WindowsUpdateClient'] and EventID=19) or (Provider[@Name='Service Control Manager'] and EventID=7045)
		or Provider[@Name='Application Popup'] or (Provider[@Name='Microsoft-Windows-Kernel-PnP'] and EventID=219)]]`,
}

const maxHealthEvents = 30000

// HealthEvents 读取 Windows 日志和错误报告。oldest 是日志最早到什么时候。
func HealthEvents() (events []health.Event, oldest time.Time, warnings []string) {
	for _, ch := range []string{"Application", "System"} {
		n := 0
		err := winapi.ReadEvents(ch, strings.Join(strings.Fields(healthQueries[ch]), " "), true, func(text string) bool {
			if e, err := health.ParseEvent(text); err == nil {
				events = append(events, e)
			}
			n++
			return n < maxHealthEvents
		})
		if err != nil {
			warnings = append(warnings, "读取"+map[string]string{"Application": "应用程序", "System": "系统"}[ch]+"日志："+err.Error())
			continue
		}
		winapi.ReadEvents(ch, "*", false, func(text string) bool {
			// 取两个日志里较晚的开头：早于它的时间段记录不完整。
			if e, err := health.ParseEvent(text); err == nil && e.At.After(oldest) {
				oldest = e.At
			}
			return false
		})
	}
	var reports []health.Event
	for _, base := range []string{os.Getenv("ProgramData"), os.Getenv("LOCALAPPDATA")} {
		for _, d := range []string{"ReportArchive", "ReportQueue"} {
			list, _ := filepath.Glob(filepath.Join(base, `Microsoft\Windows\WER`, d, "*", "Report.wer"))
			for _, f := range list {
				if fi, err := os.Stat(f); err != nil || fi.Size() > 4<<20 {
					continue
				}
				if b, err := os.ReadFile(f); err == nil {
					if e, ok := health.ParseWER(b); ok {
						reports = append(reports, e)
					}
				}
			}
		}
	}
	return health.Merge(events, reports), oldest, warnings
}

// InstallDates 从注册表读出每个软件的安装时间。安装本工具之前的安装也查得到。
func InstallDates(st model.State) []health.Install {
	var out []health.Install
	for key, it := range st[model.Software] {
		scope, id, _ := strings.Cut(key, `\`)
		hive, path := registry.LOCAL_MACHINE, `Software\Microsoft\Windows\CurrentVersion\Uninstall\`
		switch scope {
		case "hkcu":
			hive = registry.CURRENT_USER
		case "hklm32":
			path = `Software\WOW6432Node\Microsoft\Windows\CurrentVersion\Uninstall\`
		case "appx":
			continue
		}
		k, err := registry.OpenKey(hive, path+id, registry.QUERY_VALUE)
		if err != nil {
			continue
		}
		date, _, _ := k.GetStringValue("InstallDate")
		var mod time.Time
		if fi, err := k.Stat(); err == nil {
			mod = fi.ModTime()
		}
		k.Close()
		in := health.Install{Text: strings.TrimSpace("安装或更新 " + it.Get("name") + " " + it.Get("version")), Name: it.Get("name"), Dirs: attribute.InstallDirs(it)}
		day, err := time.ParseInLocation("20060102", date, time.Local)
		switch {
		case err == nil && mod.Local().Format("20060102") == date:
			in.At = mod
		case err == nil:
			in.At, in.Day = day, true
		case !mod.IsZero():
			in.At = mod // 没写日期时，用登记信息最后修改的时间
		default:
			continue
		}
		out = append(out, in)
	}
	return out
}
