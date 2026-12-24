# 测试系统还原点。需要 Windows 10 或 11；Windows Server 没有这个功能。
. $PSScriptRoot\common.ps1
$os = Get-CimInstance Win32_OperatingSystem; Write-Host "$($os.Caption) $($os.Version) $($os.OSArchitecture)"
$ps = "$env:SystemRoot\System32\WindowsPowerShell\v1.0\powershell.exe"
function Last { & $ps -NoProfile -Command 'Get-ComputerRestorePoint | Select-Object SequenceNumber, Description | ConvertTo-Json -Compress' }
if ($os.ProductType -ne 1) {
    & $Whodid point 2>&1 | Out-String | Set-Variable o
    Check 'Server 上说明不支持' ($LASTEXITCODE -ne 0 -and $o -match 'Windows Server') $o
    Finish; return
}
$env:WHODID_DATA = Join-Path $env:TEMP "whodid-point-$PID"
& $Whodid point 2>&1 | Out-String | Set-Variable o1; Write-Host "没有调整设置时：$o1"
& $ps -NoProfile -Command "Enable-ComputerRestore -Drive '$env:SystemDrive\'" | Out-Host
$t = Measure-Command { & $Whodid point 2>&1 | Out-String | Set-Variable o }
Write-Host ("用时 {0:n1} 秒：{1}" -f $t.TotalSeconds, $o)
Check '建立还原点' ("$o1$o" -match '已建立系统还原点') $o
$l = Last; Write-Host "系统里的还原点：$l"
Check '系统里能看到' ($l -match 'whodid')
& $Whodid point 2>&1 | Out-String | Set-Variable o
Check '24 小时内不重复建' ($o -match '24 小时内') $o
Remove-Item env:WHODID_DATA

# 增强模式下，AI 工具一启动就自动建。先去掉 24 小时的限制，才能看到新建的那个。
$k = 'HKLM:\SOFTWARE\Microsoft\Windows NT\CurrentVersion\SystemRestore'
Set-ItemProperty $k SystemRestorePointCreationFrequency 0 -Type DWord
$n0 = @(Last | ConvertFrom-Json).Count
& $Whodid install --enhanced | Out-Host
$w = Join-Path $env:TEMP 'point'; New-Item -ItemType Directory -Force $w | Out-Null
Copy-Item $ps "$w\claude.exe"
Start-Sleep 20
$p = Start-Process "$w\claude.exe" -ArgumentList '-NoProfile -Command Start-Sleep 90' -PassThru -WindowStyle Hidden
$sw = [Diagnostics.Stopwatch]::StartNew(); $n = $n0
while ($n -le $n0 -and $sw.Elapsed.TotalSeconds -lt 80) { Start-Sleep 3; $n = @(Last | ConvertFrom-Json).Count }
Check 'AI 工具启动后自动建立还原点' ($n -gt $n0) (Get-Content "$env:LOCALAPPDATA\whodid\watch.log" -Raw)
Write-Host ("{0:n0} 秒后看到" -f $sw.Elapsed.TotalSeconds)
# 日志里还会有别的行，要等到这一行出现：系统里先看得到还原点，日志稍后才写。
while ([string](Get-Content "$env:LOCALAPPDATA\whodid\watch.log" -Raw) -notmatch 'Claude Code 启动' -and $sw.Elapsed.TotalSeconds -lt 120) { Start-Sleep 3 }
Get-Content "$env:LOCALAPPDATA\whodid\watch.log" | Out-Host
Write-Host ("{0:n0} 秒后写了日志" -f $sw.Elapsed.TotalSeconds)
Check '记下了是谁启动的' ((Get-Content "$env:LOCALAPPDATA\whodid\watch.log" -Raw) -match 'Claude Code 启动，已建立还原点')
Stop-Process $p -ErrorAction SilentlyContinue
& $Whodid status | Out-Host
& "$env:ProgramFiles\whodid\whodid.exe" uninstall | Out-Host
Finish
