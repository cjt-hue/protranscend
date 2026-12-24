# 实验一：来源判断的准确率。
#   -Mode single  逐个安装，得到每个软件会带来哪些变化（标准答案）
#   -Mode pair    两个软件同时安装，看每条变化能否归给正确的那一个
# 结果由 test/score 统计。
param([ValidateSet('single', 'pair')]$Mode, [switch]$Sysmon, [string]$Out = 'result.json')
. $PSScriptRoot\common.ps1
. $PSScriptRoot\packages.ps1
$env:WHODID_DATA = Join-Path $env:TEMP "whodid-exp-$PID"
$pkgs = Get-Packages
if ($Sysmon) { Install-Sysmon }
Snap
$rounds = if ($Mode -eq 'single') { ($Msi + $Exe) | ForEach-Object { , @($_[0]) } }
else { # 同时只能有一个 msi 在安装，所以每对都是一个 msi 加一个 exe
    $m = @($Msi | Where-Object { $pkgs[$_[0]] }); $x = @($Exe | Where-Object { $pkgs[$_[0]] })
    0..([Math]::Min($m.Count, $x.Count) - 1) | ForEach-Object { , @($m[$_][0], $x[$_][0]) }
}

$done = @([pscustomobject]@{ names = @(); ids = @() })
Start-Sleep 20 # 空闲一段时间，找出系统自己产生的变化
$done[0].ids = @((Json snap).Changes.id)
foreach ($r in $rounds) {
    $r = @($r | Where-Object { $pkgs[$_] })
    if (-not $r) { continue }
    $ps = foreach ($n in $r) { [pscustomobject]@{ Name = $n; Proc = Start-Package $pkgs[$n] } }
    foreach ($p in $ps) { Wait-Package $p.Name $p.Proc }
    Start-Sleep 3
    $s = Json snap
    Write-Host "$($r -join ' + ')：$(@($s.Changes).Count) 条变化"
    $done += [pscustomobject]@{ names = $r; ids = @($s.Changes.id) }
}
$last = Json snap # 补上稍晚写进日志的事件
$byId = @{}; foreach ($e in (Json log --all --since 3h).entries) { $byId[[long]$e.change.id] = $e }
$rows = foreach ($d in $done) {
    [pscustomobject]@{ names = @($d.names); files = @($d.names | ForEach-Object { Split-Path $pkgs[$_].File -Leaf })
        entries = @($d.ids | Where-Object { $_ } | ForEach-Object { $byId[[long]$_] } | Where-Object { $_ }) }
}
ConvertTo-Json @($rows) -Depth 30 | Set-Content $Out
& $Whodid status | Out-Host
