# 临时探针：改 .md/.csv 的 HKCU 默认值之后，Windows 接口说的、和双击实际启动的是不是同一个程序。查清后删除。
# 第二次运行：确认修正后的记录。
. $PSScriptRoot\common.ps1
$env:WHODID_DATA = Join-Path $env:TEMP "probe-$PID"
$w = Join-Path $env:TEMP 'probe'; New-Item -ItemType Directory -Force $w | Out-Null
foreach ($n in 'old', 'new') {
    Set-Content "$w\$n.cmd" "@echo $n> `"%~dp0ran.txt`"" -Encoding ascii
    New-Item "HKCU:\Software\Classes\$n.app\shell\open\command" -Force -Value "`"$w\$n.cmd`" `"%1`"" | Out-Null
}
function Probe([string]$label) {
    foreach ($e in '.md', '.csv') {
        $f = "$w\x$e"; Set-Content $f 'a'
        Remove-Item "$w\ran.txt" -ErrorAction SilentlyContinue
        $before = @(Get-Process).Id
        try { Start-Process $f -ErrorAction Stop } catch { Write-Host "启动失败 $_" }
        Start-Sleep 4
        $ran = if (Test-Path "$w\ran.txt") { Get-Content "$w\ran.txt" } else { '(我们的脚本没运行)' }
        $other = (Get-Process | Where-Object { $_.Id -notin $before -and $_.ProcessName -notin 'cmd', 'conhost' }).ProcessName -join ','
        $j = Json ext $e
        Write-Host "PROBE $label $e 实际运行=$ran 新进程=$other"
        Write-Host "PROBE $label $e whodid=$($j | ConvertTo-Json -Depth 6 -Compress)"
    }
}
foreach ($e in '.md', '.csv') { New-Item "HKCU:\Software\Classes\$e" -Force -Value 'old.app' | Out-Null }
Snap; Probe '改之前'
foreach ($e in '.md', '.csv') { Set-Item "HKCU:\Software\Classes\$e" 'new.app' }
Snap; Probe '改之后'
foreach ($e in '.md', '.csv') { reg query "HKCU\Software\Microsoft\Windows\CurrentVersion\Explorer\FileExts\$e" /s; reg query "HKLM\SOFTWARE\Classes\$e" /s }
