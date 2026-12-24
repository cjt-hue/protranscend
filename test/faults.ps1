# 实验二：制造故障，看第一条答案是不是真正的原因。
# 每次故障都和三处无关改动混在同一次记录里。
param([switch]$Sysmon)
. $PSScriptRoot\common.ps1
$env:WHODID_DATA = Join-Path $env:TEMP "whodid-fault-$PID"
if ($Sysmon) { Install-Sysmon }
$NoiseName = 'noise'
. $PSScriptRoot\faultset.ps1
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
