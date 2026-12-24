# 实验二：制造故障，看第一条答案是不是真正的原因。
# 每次故障都和三处无关改动混在同一次记录里。
param([switch]$Sysmon)
. $PSScriptRoot\common.ps1
$env:WHODID_DATA = Join-Path $env:TEMP "whodid-fault-$PID"
if ($Sysmon) { Install-Sysmon }
$w = Join-Path $env:TEMP 'faults'; New-Item -ItemType Directory -Force $w | Out-Null
$stub = 'C:\Windows\System32\whoami.exe'; $stub2 = 'C:\Windows\System32\hostname.exe'
$smEnv = 'HKLM:\SYSTEM\CurrentControlSet\Control\Session Manager\Environment'
function Tool([string]$dir, [string[]]$names, $src = $stub) {
    New-Item -ItemType Directory -Force "$w\$dir" | Out-Null
    foreach ($n in $names) { Copy-Item $src "$w\$dir\$n" -Force }
    "$w\$dir"
}
function SysPath { (Get-Item $smEnv).GetValue('Path', '', 'DoNotExpandEnvironmentNames') }
function SetSys([string]$name, [string]$v) { Set-ItemProperty $smEnv $name $v -Type ExpandString }
function Noise([int]$i) {
    Set-ItemProperty HKCU:\Environment "NOISE$i" "$i"
    SetSys Path ((SysPath) + ';' + (Tool "noise$i" "noise$i.exe"))
    New-ItemProperty HKCU:\Software\Microsoft\Windows\CurrentVersion\Run "noise$i" -Value "$w\noise$i\noise$i.exe" -Force | Out-Null
}
New-Item HKCU:\Software\Microsoft\Windows\CurrentVersion\Run -ErrorAction SilentlyContinue | Out-Null

# 准备“正常”的初始状态
$a = Tool 'a' 'alpha.exe', 'beta.exe', 'gamma.exe', 'delta.exe', 'eps.exe', 'eta.exe', 'rho.exe'
$b = Tool 'b' 'zeta.exe', 'iota.cmd', 'iota.exe', 'rho.exe'
$c = Tool 'c' 'kappa.exe'; $d = Tool 'd' 'mu.exe' $stub2
$h1 = Tool 'home1\bin' 'theta.exe'; $h2 = Tool 'home2\bin' 'theta.exe' $stub2
SetSys TOOL_HOME "$w\home1"
SetSys Path ("$c;$d;$a;$b;%TOOL_HOME%\bin;" + (SysPath))
foreach ($e in 'md', 'csv') {
    New-Item "HKCU:\Software\Classes\.$e" -Force -Value 'old.app' | Out-Null
}
New-Item HKCU:\Software\Classes\old.app\shell\open\command -Force -Value "`"$a\alpha.exe`" `"%1`"" | Out-Null
New-Item HKCU:\Software\Classes\new.app\shell\open\command -Force -Value "`"$b\zeta.exe`" `"%1`"" | Out-Null
Snap

# 名称、制造故障、查询命令、应当指出的变化
$sp = 'system\PATH'
$faults = @(
    @('alpha 被新目录挡住', { SetSys Path ((Tool 'n1' 'alpha.exe' $stub2) + ';' + (SysPath)) }, @('cmd', 'alpha'), $sp),
    @('git 被新目录挡住', { SetSys Path ((Tool 'n2' 'git.exe' $stub2) + ';' + (SysPath)) }, @('cmd', 'git'), $sp),
    @('python 被新目录挡住', { SetSys Path ((Tool 'n3' 'python.exe' $stub2) + ';' + (SysPath)) }, @('cmd', 'python'), $sp),
    @('node 被批处理挡住', { SetSys Path ((Tool 'n4' 'node.cmd' $stub2) + ';' + (SysPath)) }, @('cmd', 'node'), $sp),
    @('kappa 的目录被移出 PATH', { SetSys Path (((SysPath).Split(';') | Where-Object { $_ -ne $c }) -join ';') }, @('cmd', 'kappa'), $sp),
    @('PATH 顺序被调换', { SetSys Path ("$b;" + (((SysPath).Split(';') | Where-Object { $_ -ne $b }) -join ';')) }, @('cmd', 'rho'), $sp),
    @('beta 被改名', { Rename-Item "$a\beta.exe" beta-old.exe }, @('cmd', 'beta'), '*\beta.exe'),
    @('gamma 被删除', { Remove-Item "$a\gamma.exe" }, @('cmd', 'gamma'), '*\gamma.exe'),
    @('delta 被换成别的版本', { Copy-Item 'C:\Program Files\PowerShell\7\pwsh.exe' "$a\delta.exe" -Force }, @('cmd', 'delta'), '*\delta.exe'),
    @('前面的目录多出同名程序', { Copy-Item $stub2 "$b\eps.exe" }, @('cmd', 'eps'), '*\b\eps.exe'),
    @('PATHEXT 顺序被改', { SetSys PATHEXT '.CMD;.BAT;.COM;.EXE;.VBS;.JS;.WSF;.WSH;.MSC' }, @('cmd', 'iota'), 'system\PATHEXT'),
    @('TOOL_HOME 指向别处', { SetSys TOOL_HOME "$w\home2" }, @('cmd', 'theta'), 'system\TOOL_HOME'),
    @('TOOL_HOME 被删除', { Remove-ItemProperty $smEnv TOOL_HOME }, @('cmd', 'theta'), 'system\TOOL_HOME'),
    @('用户 PATH 带来新命令', { Set-ItemProperty HKCU:\Environment Path ((Get-Item HKCU:\Environment).GetValue('Path', '', 'DoNotExpandEnvironmentNames') + ';' + (Tool 'n5' 'newcmd.exe')) }, @('cmd', 'newcmd'), 'user\PATH'),
    @('.md 打开方式被改', { Set-Item HKCU:\Software\Classes\.md 'new.app' }, @('ext', '.md'), '.md'),
    @('.csv 打开方式被改', { Set-Item HKCU:\Software\Classes\.csv 'new.app' }, @('ext', '.csv'), '.csv'),
    @('不明程序来自自启项', { New-ItemProperty HKCU:\Software\Microsoft\Windows\CurrentVersion\Run ghost1 -Value (Tool 'g1' 'ghost1.exe' | ForEach-Object { "$_\ghost1.exe" }) | Out-Null }, @('proc', 'ghost1'), 'hkcu\run\ghost1'),
    @('不明程序来自服务', { sc.exe create ghost2 binPath= "$(Tool 'g2' 'ghost2.exe')\ghost2.exe" | Out-Null }, @('proc', 'ghost2'), 'ghost2'),
    @('不明程序来自计划任务', { schtasks /create /f /tn ghost3 /sc onlogon /tr "$(Tool 'g3' 'ghost3.exe')\ghost3.exe" | Out-Null }, @('proc', 'ghost3'), '\ghost3'),
    @('端口被开机自启的程序占用', {
            Copy-Item (Split-Path (Get-Command python).Source) "$w\g4" -Recurse
            $script:srv = Start-Process "$w\g4\python.exe" '-m http.server 45999 --bind 127.0.0.1' -PassThru -WindowStyle Hidden
            New-ItemProperty HKCU:\Software\Microsoft\Windows\CurrentVersion\Run ghost4 -Value "`"$w\g4\python.exe`" -m http.server 45999" | Out-Null
            Start-Sleep 3 }, @('port', '45999'), 'hkcu\run\ghost4')
)
$ok = 0; $src = 0; $i = 0
foreach ($f in $faults) {
    $i++
    Noise $i
    & $f[1]
    if ($Sysmon) { Start-Sleep 2 }
    $q = $f[2]
    try { $r = Json $q[0] $q[1] } catch { $r = $null }
    $e = switch ($q[0]) {
        'cmd' { @($r.steps)[0].causes }
        'ext' { @($r.steps)[0] }
        'proc' { @($r)[0].related }
        'port' { @(@($r)[0].program)[0].related }
    }
    $e = @($e | Where-Object { $_ })
    $good = $e.Count -ge 1 -and $e[0].change.key -like $f[3] -and @($e | Where-Object { $_.change.key -like '*noise*' }).Count -eq 0
    if ($good) { $ok++ }
    # 导出现场，供离线回放测试使用
    if ($good -and -not $Sysmon -and $q[0] -in 'cmd', 'ext') {
        $data = go run "$PSScriptRoot\fixture" "$env:WHODID_DATA\whodid.db" $q[0] $q[1] $f[3]
        Write-Host "FIXTURE $i $data"
    }
    $from = if ($e) { $e[0].source.source }
    if ($good -and $from) { $src++ }
    if (-not $good) {
        & $Whodid $q[0] $q[1] 2>&1 | Out-Host
        if ($q[0] -eq 'ext') { reg query "HKCU\Software\Microsoft\Windows\CurrentVersion\Explorer\FileExts\$($q[1])" /s 2>&1 | Out-Host; cmd /c assoc $q[1] | Out-Host }
    }
    Write-Host "$(if ($good) { '正确' } else { '错误' })  $($f[0]) → $(@($e.text) -join ' | ')  来源：$from"
}
if ($script:srv) { Stop-Process $script:srv.Id -ErrorAction SilentlyContinue }
Write-Host "`n第一条答案正确：$ok / $($faults.Count)；其中给出来源的：$src"
& $Whodid status | Out-Host
if ($ok -lt $faults.Count) { exit 1 }
