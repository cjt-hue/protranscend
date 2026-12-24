# 测试安装、后台自动记录和卸载。-Enhanced 时测试增强模式和 Windows 自带的 Sysmon。
param([switch]$Enhanced)
. $PSScriptRoot\common.ps1
$run = 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Run'
function UserPath { (Get-Item HKCU:\Environment).GetValue('Path', '', 'DoNotExpandEnvironmentNames') }
function UserPathKind { try { (Get-Item HKCU:\Environment).GetValueKind('Path') } catch { 'None' } }
function WaitFor([string]$key, [int]$sec) { # 等后台记录发现变化；log 命令本身不会触发记录
    $sw = [Diagnostics.Stopwatch]::StartNew()
    while ($sw.Elapsed.TotalSeconds -lt $sec) {
        $e = @((Json log --since 1h).entries) | Where-Object { $_.change.key -eq $key }
        if ($e) { Write-Host ("  {0:n1} 秒后发现" -f $sw.Elapsed.TotalSeconds); return $e }
        Start-Sleep 1
    }
}
$p0 = UserPath; $k0 = UserPathKind

& $Whodid install @(if ($Enhanced) { '--enhanced' }) | Out-Host
Check '安装成功' ($LASTEXITCODE -eq 0)
$dir = if ($Enhanced) { "$env:ProgramFiles\whodid" } else { "$env:LOCALAPPDATA\Programs\whodid" }
Check '程序已复制' ((Test-Path "$dir\whodid.exe") -and (Test-Path "$dir\whodidw.exe"))
Check 'PATH 已加入' ((UserPath).Split(';') -contains $dir)
Check 'PATH 类型不变' ($k0 -eq 'None' -or (UserPathKind) -eq $k0)
if ($Enhanced) { Check '计划任务已创建' (Get-ScheduledTask whodid -ErrorAction SilentlyContinue) }
else { Check '自启项已创建' ((Get-ItemProperty $run).whodid -like '*whodidw.exe" watch') }
$lnk = "$([Environment]::GetFolderPath('Programs'))\whodid 急救.lnk"
$appPath = 'HKCU:\Software\Microsoft\Windows\CurrentVersion\App Paths\whodid.exe'
# WScript.Shell 读不了中文文件名，复制成英文名再看内容。
if (Test-Path $lnk) { Copy-Item $lnk "$env:TEMP\whodid-rescue.lnk" -Force; $sc = (New-Object -ComObject WScript.Shell).CreateShortcut("$env:TEMP\whodid-rescue.lnk") }
Check '急救入口：开始菜单快捷方式' ($sc.TargetPath -eq "$dir\whodid.exe" -and $sc.Arguments -eq 'rescue') "$($sc.TargetPath) $($sc.Arguments)"
Check '急救入口：App Paths' ((Get-ItemProperty $appPath).'(default)' -eq "$dir\whodid.exe")
$sw = [Diagnostics.Stopwatch]::StartNew()
do { Start-Sleep 1; & $Whodid log 2>$null | Out-Null } while ($LASTEXITCODE -and $sw.Elapsed.TotalSeconds -lt 90)
Write-Host ("安装后 {0:n0} 秒完成首次记录" -f $sw.Elapsed.TotalSeconds)
& $Whodid status | Out-Host
$proc = Get-Process whodidw -ErrorAction SilentlyContinue
Check '后台正在运行' $proc

setx WHODID_BG 1 | Out-Null
$e = WaitFor 'user\WHODID_BG' 30
Check '后台自动发现环境变量变化' $e
if ($Enhanced) {
    Start-Sleep 5
    setx WHODID_BG2 1 | Out-Null   # 再触发一次，读入稍晚写进日志的事件
    WaitFor 'user\WHODID_BG2' 30 | Out-Null
    $e = @((Json log --since 1h).entries) | Where-Object { $_.change.key -eq 'user\WHODID_BG' }
    Check '自带的 Sysmon 能查到来源' ($e.source.source -eq 'setx.exe') ($e.source | ConvertTo-Json -Depth 5 -Compress)
}
# 危险改动要当场提醒：代理指向没有程序使用的端口
$inet = 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Internet Settings'
Set-ItemProperty $inet ProxyServer 127.0.0.1:7899; Set-ItemProperty $inet ProxyEnable 1
WaitFor 'proxy\user' 40 | Out-Null
Start-Sleep 8
$al = & $Whodid alerts | Out-String; Write-Host $al
Check '后台对危险改动发出提醒' ($al -match '没有程序在用' -and $al -match 'whodid revert')
Check '普通改动不提醒' ($al -notmatch 'WHODID_BG')
Set-ItemProperty $inet ProxyEnable 0; Remove-ItemProperty $inet ProxyServer
Get-Content "$env:LOCALAPPDATA\whodid\watch.log" -Tail 8 | Out-Host
& $Whodid watch | Out-Host
Check '不能重复启动后台记录' ($LASTEXITCODE -ne 0)
$oldPath = $env:PATH; $env:PATH = ''
$out = '' | & "$dir\whodid.exe" rescue 2>&1 | Out-String
$env:PATH = $oldPath
Write-Host $out
Check 'PATH 全空时急救命令仍能列出改动' ($out -match 'WHODID_BG')
& "$dir\whodid.exe" ui "$env:TEMP\whodid-ui.html" | Out-Host
Check '生成界面' ($LASTEXITCODE -eq 0 -and (Get-Content "$env:TEMP\whodid-ui.html" -Raw) -match 'WHODID_BG')
$ui = "$([Environment]::GetFolderPath('Programs'))\whodid.lnk"
Check '开始菜单里有界面入口' (Test-Path $ui)
$proc = Get-Process whodidw
Write-Host ("后台内存 {0:n1} MB，累计 CPU {1:n2} 秒" -f ($proc.PrivateMemorySize64 / 1MB), $proc.CPU)

& "$dir\whodid.exe" uninstall | Out-Host
Check '卸载成功' ($LASTEXITCODE -eq 0)
Start-Sleep 5
Check '后台已停止' (-not (Get-Process whodidw -ErrorAction SilentlyContinue))
Check '程序已删除' (-not (Test-Path $dir)) (Get-ChildItem $dir -ErrorAction SilentlyContinue)
Check 'PATH 已还原' ((UserPath) -eq $p0) (UserPath)
Check '自启已移除' (-not (Get-ItemProperty $run -ErrorAction SilentlyContinue).whodid -and -not (Get-ScheduledTask whodid -ErrorAction SilentlyContinue))
if ($Enhanced) {
    & $Whodid sysmon off | Out-Host
    Check 'Sysmon 已停用' ($LASTEXITCODE -eq 0 -and -not (Get-Service Sysmon -ErrorAction SilentlyContinue))
}
Check '急救入口已删除' (-not (Test-Path $lnk) -and -not (Test-Path $ui) -and -not (Test-Path $appPath))
Check '数据仍保留' (Test-Path "$env:LOCALAPPDATA\whodid\whodid.db")
& $Whodid purge --yes | Out-Host
Check '清空数据' (-not (Test-Path "$env:LOCALAPPDATA\whodid\whodid.db"))
Get-Content "$env:LOCALAPPDATA\whodid\watch.log" -ErrorAction SilentlyContinue | Out-Host
Finish
