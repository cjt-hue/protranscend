package platform

import (
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/cjt-hue/protranscend/internal/agent"
	"github.com/cjt-hue/protranscend/internal/winapi"
)

// CreatePoint 建一个系统还原点，返回它的编号。Windows 默认 24 小时内只建一个，这时返回 0 和已有的那个的时间。
func CreatePoint(name string) (seq int, recent time.Time, err error) {
	// 只有 Windows PowerShell 5 有这些命令。名称由程序决定，不含用户输入。
	const script = `[Console]::OutputEncoding=[Text.Encoding]::UTF8; $ErrorActionPreference='Stop'; $WarningPreference='SilentlyContinue'
if ((Get-CimInstance Win32_OperatingSystem).ProductType -ne 1) { throw 'server' }
$last = { Get-ComputerRestorePoint | Sort-Object SequenceNumber | Select-Object -Last 1 }
$a = & $last; Checkpoint-Computer -Description '%s' -RestorePointType MODIFY_SETTINGS; $b = & $last
if (-not $b) { throw 'none' }
@{ seq = $b.SequenceNumber; new = (-not $a -or $a.SequenceNumber -ne $b.SequenceNumber); at = $b.ConvertToDateTime($b.CreationTime).ToUniversalTime().ToString('o') } | ConvertTo-Json -Compress`
	cmd := exec.Command(winapi.System("powershell"), "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", fmt.Sprintf(script, strings.ReplaceAll(name, "'", "''")))
	cmd.SysProcAttr = winapi.HideWindow()
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		switch {
		case strings.Contains(msg, "server"):
			return 0, recent, errors.New("Windows Server 没有系统还原功能")
		case !winapi.Elevated():
			return 0, recent, errors.New("建还原点需要管理员权限")
		case strings.Contains(msg, "ServiceDisabled") || strings.Contains(msg, "0x80070422"):
			return 0, recent, errors.New("系统保护没有开启。在开始菜单搜索“创建还原点”，选中系统盘，点“配置”后启用")
		}
		return 0, recent, fmt.Errorf("建还原点: %s", msg)
	}
	var r struct {
		Seq int
		New bool
		At  time.Time
	}
	if err := json.Unmarshal(out, &r); err != nil {
		return 0, recent, fmt.Errorf("建还原点: %w", err)
	}
	if !r.New {
		return 0, r.At, nil
	}
	return r.Seq, r.At, nil
}

// Agents 返回正在运行的 AI 工具，键能区分每一次启动。
func Agents() (map[string]string, error) {
	ps, err := winapi.Processes()
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, p := range ps {
		path := p.Path
		if path == "" {
			path = p.Name
		}
		if name, _ := agent.Identify(path, ""); name != "" {
			out[fmt.Sprintf("%d-%d", p.PID, p.Started.UnixNano())] = name
		}
	}
	return out, nil
}
