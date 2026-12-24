package winapi

import (
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// System 返回系统自带命令在 System32 里的完整路径。
//
// 用户的 PATH 坏了时正是最需要撤销的时候，不能靠 PATH 找这些命令；
// 这样也不会误运行别处的同名程序。其他名称（npm、code 等）原样返回。
func System(name string) string {
	rel := ""
	switch base := strings.TrimSuffix(strings.ToLower(name), ".exe"); base {
	case "cmd", "msiexec", "netsh", "ping", "reg", "sc", "schtasks":
		rel = base + ".exe"
	case "powershell":
		rel = `WindowsPowerShell\v1.0\powershell.exe`
	default:
		return name
	}
	dir, err := windows.GetSystemDirectory()
	if err != nil {
		return name
	}
	return filepath.Join(dir, rel)
}
