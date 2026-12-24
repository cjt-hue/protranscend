# 测试脚本共用的函数。只应在一次性的测试机器上运行：会改动环境变量、服务和计划任务。
$ErrorActionPreference = 'Stop'
$PSNativeCommandUseErrorActionPreference = $false
[Console]::OutputEncoding = [Text.Encoding]::UTF8
$Whodid = Join-Path $PSScriptRoot '..\dist\whodid.exe'
$script:Failed = 0

function Json { # 运行命令并解析 JSON
    $out = & $Whodid @args --json 2>$null
    if ($LASTEXITCODE) { throw "whodid $args 失败" }
    ($out -join "`n") | ConvertFrom-Json -Depth 50
}
function Snap { & $Whodid snap | Out-Host; if ($LASTEXITCODE) { throw 'snap 失败' } }
function Check([string]$name, $ok, $detail = '') {
    if ($ok) { Write-Host "通过  $name" } else { $script:Failed++; Write-Host "失败  $name  $detail" }
}
function Finish { if ($script:Failed) { Write-Host "$script:Failed 项失败"; exit 1 }; Write-Host '全部通过' }

function Install-Sysmon { # 独立版 Sysmon，使用本工具的配置
    $d = Join-Path $env:TEMP 'sysmon'
    Invoke-WebRequest https://download.sysinternals.com/files/Sysmon.zip -OutFile "$d.zip"
    Expand-Archive "$d.zip" $d -Force
    & "$d\Sysmon64.exe" -accepteula -i (Join-Path $PSScriptRoot '..\internal\sysmon\config.xml') | Select-Object -Last 3 | Out-Host
    if ((Get-Service Sysmon64).Status -ne 'Running') { throw 'Sysmon 没有启动' }
}
