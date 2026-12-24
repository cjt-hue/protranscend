# 测试体检：先真实地制造几种错误，再第一次运行 whodid，看它能不能找到安装之前的错误。
. $PSScriptRoot\common.ps1
$env:WHODID_DATA = Join-Path $env:TEMP "whodid-checkup-$PID"
$w = Join-Path $env:TEMP 'checkup'; New-Item -ItemType Directory -Force "$w\src" | Out-Null

# 1. 程序崩溃：访问空指针，由 Windows 记录
Set-Content "$w\src\go.mod" "module crashy`ngo 1.24"
Set-Content "$w\src\main.go" @'
package main

import "syscall"

func main() {
	syscall.NewLazyDLL("kernel32.dll").NewProc("RaiseException").Call(0xc0000005, 1, 0, 0)
}
'@
Push-Location "$w\src"; go build -o "$w\crashy.exe" .; Pop-Location
Set-Content "$w\boom.ps1" '[Environment]::FailFast("故意失败")'
1..2 | ForEach-Object { & "$w\crashy.exe" 2>$null | Out-Null; Write-Host "crashy 退出代码 $LASTEXITCODE" }
& powershell -NoProfile -Command "[Environment]::FailFast('故意失败')" 2>$null | Out-Null
# 2. 服务的程序不存在，启动失败
sc.exe create ghostsvc binPath= "$w\nothere\ghost.exe" start= auto | Out-Null
sc.exe start ghostsvc | Out-Null
# 3. 安装失败的 MSI 会写进日志；4. 代理指向没有程序使用的端口；5. PATH 类型被改坏
$inet = 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Internet Settings'
Set-ItemProperty $inet ProxyServer 127.0.0.1:7899; Set-ItemProperty $inet ProxyEnable 1
$k = [Microsoft.Win32.Registry]::CurrentUser.OpenSubKey('Environment', $true); $k.SetValue('Path', '%USERPROFILE%\go\bin', 'String'); $k.Close()
Start-Sleep 5

foreach ($q in @(@('Application', 1000), @('Application', 1026), @('System', 7000), @('System', 7045), @('Application', 1033))) {
    Get-WinEvent -FilterHashtable @{ LogName = $q[0]; Id = $q[1] } -MaxEvents 1 -ErrorAction SilentlyContinue | ForEach-Object { Write-Host "样本 $($q[1])：$($_.ToXml())" }
}
$t = Measure-Command { $r = Json checkup --since 30d --all }
Write-Host ("第一次体检用时 {0:n1} 秒（含首次记录）" -f $t.TotalSeconds)
$t = Measure-Command { & $Whodid checkup --all | Out-Host }
Write-Host ("再次体检用时 {0:n1} 秒" -f $t.TotalSeconds)
$p = $r.problems | Where-Object title -eq 'crashy.exe 崩溃'
Check '找到安装之前的崩溃' ($p.count -eq 2) ($p | ConvertTo-Json -Compress)
Check '说明崩溃的含义' ($p.meaning -match '内存') $p.meaning
Check '找到 .NET 程序的崩溃' ($r.problems | Where-Object title -eq 'powershell.exe 崩溃')
Check '找到启动失败的服务' (($r.problems | Where-Object title -eq '服务 ghostsvc 启动失败').meaning -match '找不到')
Check '找到失效的代理' ($r.issues | Where-Object title -match '7899 端口')
Check '找到类型不对的 PATH' ($r.issues | Where-Object title -match '不会展开')
Check '找到程序不存在的服务' (($r.issues | Where-Object title -match '后台服务').items -match 'ghostsvc')
$text = & $Whodid checkup | Out-String
Check '不会把时间接近说成原因' ($text -match '不等于原因')
go build -o "$w\mcpcall.exe" (Join-Path $PSScriptRoot 'mcpcall')
$ans = (& "$w\mcpcall.exe" $Whodid checkup since=30d) -join "`n"
Check 'AI 接口能体检，不含用户目录' ($ans -match 'crashy.exe 崩溃' -and -not $ans.Contains($env:USERPROFILE) -and -not $ans.Contains('RUNNER~1')) $ans
Finish
