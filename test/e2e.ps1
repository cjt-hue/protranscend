# 端到端测试：真实地改动系统，检查 whodid 的记录和判断。
param([switch]$Sysmon)
. $PSScriptRoot\common.ps1
$env:WHODID_DATA = Join-Path $env:TEMP "whodid-e2e-$PID"
if ($Sysmon) { Install-Sysmon }

$t = Measure-Command { Snap }
Write-Host ("首次记录用时 {0:n2} 秒" -f $t.TotalSeconds)
$t = Measure-Command { $s = Json snap }
Write-Host ("再次记录用时 {0:n2} 秒" -f $t.TotalSeconds)
$s.Took.PSObject.Properties | ForEach-Object { '{0,-10} {1,8:n1} ms' -f $_.Name, ($_.Value / 1e6) } | Out-Host
Check '所有类别都能读取' (-not $s.Warnings) "$($s.Warnings)"
Write-Host "两次记录之间的变化：$(@($s.Changes | ForEach-Object { $_.category + ' ' + $_.key }) -join '; ')"

$w = Join-Path $env:TEMP 'e2e'; New-Item -ItemType Directory -Force "$w\new", "$w\svc" | Out-Null
Copy-Item C:\Windows\System32\whoami.exe "$w\svc\demo.exe"
$git = (Json cmd git).now.path
Check '能找到 git' $git

& $Whodid mark 一切正常 | Out-Host

# 1. 把假的 git 放到系统 PATH 最前面
Copy-Item C:\Windows\System32\whoami.exe "$w\new\git.exe"
[Environment]::SetEnvironmentVariable('Path', "$w\new;" + [Environment]::GetEnvironmentVariable('Path', 'Machine'), 'Machine')
# 2. 其他各类改动
setx WHODID_TOKEN secret-value-1 | Out-Null
sc.exe create e2edemo binPath= "$w\svc\demo.exe" start= auto | Out-Null
schtasks /create /f /tn e2etask /tr "$w\svc\demo.exe" /sc onlogon | Out-Null
New-Item HKCU:\Software\Microsoft\Windows\CurrentVersion\Run -ErrorAction SilentlyContinue | Out-Null
New-ItemProperty HKCU:\Software\Microsoft\Windows\CurrentVersion\Run -Name e2erun -Value "$w\svc\demo.exe --token=abcdef123" | Out-Null
$dl = Join-Path $env:USERPROFILE 'Downloads'; New-Item -ItemType Directory -Force $dl | Out-Null
Copy-Item "$w\svc\demo.exe" "$dl\e2e-setup.exe"
Set-Content "$dl\e2e-setup.exe:Zone.Identifier" "[ZoneTransfer]`r`nZoneId=3`r`nHostUrl=https://dl.example.com/x/e2e-setup.exe?sig=zzz"
Start-Sleep 3

$a = Json cmd git
Check 'cmd：指向新文件' ($a.now.path -eq "$w\new\git.exe") $a.now.path
Check 'cmd：记得原来的位置' ($a.steps[0].before.path -eq $git) $a.steps[0].before.path
Check 'cmd：原因是系统 PATH' ($a.steps[0].causes.Count -eq 1 -and $a.steps[0].causes[0].change.key -eq 'system\PATH')
Check 'cmd：撤掉原因后能恢复（内存验证）' ($a.steps[0].undo -match '就会回到') $a.steps[0].undo
& $Whodid cmd git | Out-Host

# AI 接口：以 MCP 客户端的身份连接并提问
go build -o "$w\mcpcall.exe" (Join-Path $PSScriptRoot 'mcpcall')
$t = Measure-Command { $ans = (& "$w\mcpcall.exe" $Whodid trace_command command=git) -join "`n" }
Write-Host ("AI 接口回答用时 {0:n2} 秒：`n{1}" -f $t.TotalSeconds, $ans)
Check 'AI 接口：能查出原因' ($LASTEXITCODE -eq 0 -and $ans.Contains('系统 PATH 新增') -and $ans.Contains('之前：git →'))
Check 'AI 接口：不含用户目录' (-not $ans.Contains($env:USERPROFILE) -and -not $ans.Contains('RUNNER~1'))
$ans = (& "$w\mcpcall.exe" $Whodid recent_changes since=1h) -join "`n"
Check 'AI 接口：能列出最近变化' ($ans.Contains('e2edemo') -and -not $ans.Contains('abcdef123'))

$log = Json log --since 1h
$log | ConvertTo-Json -Depth 20 | Set-Content "$w\log.json"
$all = @($log.entries)
foreach ($k in @{ env = 'user\WHODID_TOKEN'; service = 'e2edemo'; task = '\e2etask'; autostart = 'hkcu\run\e2erun' }.GetEnumerator()) {
    $e = $all | Where-Object { $_.change.category -eq $k.Key -and $_.change.key -eq $k.Value }
    Check "log：$($k.Key) 被记录" $e
    if ($Sysmon) { Check "log：$($k.Key) 有来源" ($e.source.level -ne 'unknown') ($e.source | ConvertTo-Json -Depth 5 -Compress) }
}
$d = $all | Where-Object { $_.change.category -eq 'download' -and $_.change.key -like '*e2e-setup.exe' }
Check '下载来源去掉了参数' ($d.change.new.a.host -eq 'https://dl.example.com/x/e2e-setup.exe') $d.change.new.a.host
& $Whodid log --since 1h | Out-Host
& $Whodid diff 一切正常 | Out-Host

# 数据库里不能出现明文密钥
Get-ChildItem $env:WHODID_DATA | ForEach-Object {
    $fs = [IO.File]::Open($_.FullName, 'Open', 'Read', 'ReadWrite'); $m = [IO.MemoryStream]::new(); $fs.CopyTo($m); $fs.Close()
    $txt = [Text.Encoding]::UTF8.GetString($m.ToArray())
    Check "没有明文密钥：$($_.Name)" (-not ($txt.Contains('abcdef123') -or $txt.Contains('secret-value-1')))
}

# proc 与 port
$l = [Net.Sockets.TcpListener]::new([Net.IPAddress]::Loopback, 45871); $l.Start()
$p = Json port 45871
Check 'port：找到占用者' ($p[0].pid -eq $PID -and $p[0].program[0].path -like '*pwsh.exe') ($p | ConvertTo-Json -Depth 5 -Compress)
& $Whodid port 45871 | Out-Host
$l.Stop()
& $Whodid proc svchost | Out-Host
& $Whodid proc demo.exe | Out-Host
Check 'proc：从记录里找到' ((Json proc demo.exe)[0].starts.Count -ge 2)
& $Whodid ext .txt | Out-Host
& $Whodid status | Out-Host

# 撤销后应恢复
[Environment]::SetEnvironmentVariable('Path', ([Environment]::GetEnvironmentVariable('Path', 'Machine')).Replace("$w\new;", ''), 'Machine')
sc.exe delete e2edemo | Out-Null; schtasks /delete /f /tn e2etask | Out-Null
$a = Json cmd git
Check '撤销后指回原处' ($a.now.path -eq $git) $a.now.path
Check '历史里有两次改变' ($a.steps.Count -eq 2) $a.steps.Count
Finish
