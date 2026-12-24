package platform

import (
	"os"
	"os/exec"

	"github.com/cjt-hue/protranscend/internal/winapi"
)

// Toast 弹出一条系统通知。文字通过环境变量传入，并按 XML 转义，内容里的字符不会被当成脚本。
func Toast(title, body string) error {
	const script = `$ErrorActionPreference='Stop'
[Windows.UI.Notifications.ToastNotificationManager,Windows.UI.Notifications,ContentType=WindowsRuntime] | Out-Null
[Windows.Data.Xml.Dom.XmlDocument,Windows.Data.Xml.Dom.XmlDocument,ContentType=WindowsRuntime] | Out-Null
$x = New-Object Windows.Data.Xml.Dom.XmlDocument
$x.LoadXml("<toast><visual><binding template='ToastGeneric'><text>" + [Security.SecurityElement]::Escape($env:WHODID_TITLE) + "</text><text>" + [Security.SecurityElement]::Escape($env:WHODID_BODY) + "</text></binding></visual></toast>")
[Windows.UI.Notifications.ToastNotificationManager]::CreateToastNotifier('{1AC14E77-02E7-4E5D-B744-2EB1AE5198B7}\WindowsPowerShell\v1.0\powershell.exe').Show([Windows.UI.Notifications.ToastNotification]::new($x))`
	cmd := exec.Command(winapi.System("powershell"), "-NoProfile", "-NonInteractive", "-Command", script)
	cmd.Env = append(os.Environ(), "WHODID_TITLE="+title, "WHODID_BODY="+body)
	cmd.SysProcAttr = winapi.HideWindow()
	return cmd.Run()
}
