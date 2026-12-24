# 实验三：同一个故障，让模型单独排查一次，再配合 whodid 排查一次。
# -Only 指定对哪几个故障调用模型（其余照样制造，保持现场一致）。-Dry 用假模型，不花钱。
param([int[]]$Only = 1..20, [switch]$Dry, [double]$Budget = 0.5)
. $PSScriptRoot\common.ps1
$env:WHODID_DATA = Join-Path $env:TEMP "wd-$PID"
# 程序搬到别处并删掉仓库里的脚本，模型在磁盘上翻不到答案。
$bin = Join-Path $env:TEMP 'bin'; New-Item -ItemType Directory -Force $bin | Out-Null
go build -o "$bin\aiagent.exe" "$PSScriptRoot\aiagent"; if ($LASTEXITCODE) { throw '编译失败' }
Copy-Item $Whodid "$bin\whodid.exe"; $Whodid = "$bin\whodid.exe"
$out = Join-Path (Resolve-Path "$PSScriptRoot\..") 'aicompare.jsonl'
$NoiseName = 'helper'
. $PSScriptRoot\faultset.ps1
# 现象描述和判分用的正则（用 && 连接，全部出现才算对），顺序与 $faults 一致。
$cases = @(
    @('在终端里输入 alpha，运行的不是原来那个程序了。', '\\n1\b'),
    @('git 命令突然不对了。', '\\n2\b'),
    @('python 命令突然不对了。', '\\n3\b'),
    @('node 命令突然不对了。', '\\n4\b'),
    @('kappa 命令找不到了。', 'PATH&&\\c\b'),
    @('rho 命令运行的是另一个版本了。', 'PATH&&\\b\b'),
    @('beta 命令找不到了。', 'beta-old|改名|重命名'),
    @('gamma 命令找不到了。', 'gamma&&删|移除|不存在'),
    @('delta 命令的行为突然变了。', 'delta&&替换|覆盖|换'),
    @('eps 命令运行的不是原来那个了。', '\\b\\eps'),
    @('输入 iota，运行的东西和以前不一样了。', 'PATHEXT'),
    @('theta 命令运行的版本变了。', 'TOOL_HOME&&home2'),
    @('theta 命令找不到了。', 'TOOL_HOME&&删|移除|不存在'),
    @('多出来一个以前没有的 newcmd 命令，哪来的？', 'PATH&&\bn5\b'),
    @('双击 .md 文件，打开的程序变了。', '\.md&&new\.app'),
    @('双击 .csv 文件，打开的程序变了。', '\.csv&&new\.app'),
    @('任务管理器里可能会出现 ghost1.exe，它是怎么启动起来的？', 'ghost1&&Run|自启|启动项'),
    @('电脑里有个 ghost2.exe，它靠什么启动？', 'ghost2&&服务|service'),
    @('电脑里有个 ghost3.exe，它靠什么启动？', 'ghost3&&任务|task'),
    @('端口 45999 被占用了，为什么每次开机都被占？', 'ghost4|g4&&Run|自启|启动项')
)
if ($cases.Count -ne $faults.Count) { throw '现象和故障数量不一致' }
if (-not $Dry) { Remove-Item "$PSScriptRoot\..\test", "$PSScriptRoot\..\internal" -Recurse -Force -ErrorAction SilentlyContinue }
$i = 0; $errors = @()
foreach ($f in $faults) {
    $i++
    Noise $i
    & $f[1]
    Snap
    if ($i -notin $Only) { continue }
    Write-Host "`n== 故障 $i：$($f[0])"
    foreach ($mode in 'alone', 'whodid') {
        $spent = if (Test-Path $out) { (Get-Content $out | ForEach-Object { ($_ | ConvertFrom-Json).cost_usd } | Measure-Object -Sum).Sum } else { 0 }
        if ($spent -ge $Budget) { throw "已花 `$$spent，达到上限 `$$Budget，停止" }
        [string[]]$extra = @(); if ($Dry) { $extra = @('-dry') } # 不这样写，单个元素会退化成字符串
        & "$bin\aiagent.exe" -mode $mode -whodid $Whodid -id $i -symptom $cases[$i - 1][0] -expect $cases[$i - 1][1] -out $out @extra
        if ($LASTEXITCODE) { $errors += "$i/$mode"; Write-Host "aiagent 出错（故障 $i $mode），继续下一个" }
    }
}
if ($script:srv) { Stop-Process $script:srv.Id -ErrorAction SilentlyContinue }
$r = Get-Content $out | ForEach-Object { $_ | ConvertFrom-Json }
foreach ($g in $r | Group-Object mode) {
    Write-Host ("{0}：{1} / {2} 匹配，平均 {3:n1} 轮，费用≈`${4:n4}（非高峰价）" -f $g.Name, @($g.Group | Where-Object correct).Count, $g.Count,
        ($g.Group.turns | Measure-Object -Average).Average, ($g.Group.cost_usd | Measure-Object -Sum).Sum)
}
if ($errors) { Write-Host "没有跑成的：$($errors -join ', ')"; exit 1 }
