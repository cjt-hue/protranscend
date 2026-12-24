# 故障样本：faults.ps1 和 aicompare.ps1 共用。点源引入前设置 $NoiseName（无关改动的名字）。
$w = Join-Path $env:TEMP 'tools'; New-Item -ItemType Directory -Force $w | Out-Null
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
    $n = "$NoiseName$i"
    Set-ItemProperty HKCU:\Environment $n.ToUpper() "$i"
    SetSys Path ((SysPath) + ';' + (Tool $n "$n.exe"))
    New-ItemProperty HKCU:\Software\Microsoft\Windows\CurrentVersion\Run $n -Value "$w\$n\$n.exe" -Force | Out-Null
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
