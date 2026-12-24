# 模拟 AI 工具改动系统，检查 AI 改动清单和撤销。
# 没有 -Sysmon 时，由仿照 Claude Code 格式的会话记录作为线索；有 -Sysmon 时，由名为 claude.exe 的进程真正执行命令。
param([switch]$Sysmon)
. $PSScriptRoot\common.ps1
$env:WHODID_DATA = Join-Path $env:TEMP "whodid-ai-$PID"
$root = Join-Path $PSScriptRoot '..'
$w = Join-Path $env:TEMP 'ai'; New-Item -ItemType Directory -Force "$w\app" | Out-Null
Copy-Item C:\Windows\System32\whoami.exe "$w\app\demo.exe"
Push-Location $root; go test -c -o "$w\revert.exe" ./cmd/whodid; Pop-Location
if ($Sysmon) { Install-Sysmon }

$envKey = 'HKCU:\Environment'; $inet = 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Internet Settings'
$run = 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Run'; $hosts = "$env:SystemRoot\System32\drivers\etc\hosts"
function Raw($name) { (Get-Item $envKey).GetValue($name, $null, 'DoNotExpandEnvironmentNames') }
function Revert([string]$what, [string]$answers) {
    $env:WHODID_TEST_REVERT = $what; $env:WHODID_TEST_ANSWERS = $answers
    $script:RevertOut = (& "$w\revert.exe" '-test.run=TestRealRevert' '-test.v' 2>&1 | Out-String); $ok = $LASTEXITCODE -eq 0
    $env:WHODID_TEST_REVERT = $null
    Write-Host $script:RevertOut
    $ok
}
$session = [guid]::NewGuid().ToString(); $rec = "$env:USERPROFILE\.claude\projects\C--demo\$session.jsonl"
New-Item -ItemType Directory -Force (Split-Path $rec) | Out-Null
$n = 0
function AI([string]$command) { # 让“AI”执行一条命令
    if ($script:batch -is [Collections.ArrayList]) { [void]$script:batch.Add($command); return }
    $id = "t$((++$script:n))"
    if (-not $Sysmon) {
        @{ type = 'assistant'; sessionId = $session; cwd = 'C:\demo'; timestamp = [DateTime]::UtcNow.ToString('o'); message = @{ content = @(@{ type = 'tool_use'; id = $id; name = 'Bash'; input = @{ command = $command } }) } } | ConvertTo-Json -Depth 9 -Compress | Add-Content $rec
    }
    & $script:shell -NoProfile -ExecutionPolicy Bypass -Command $command | Out-Host
    if (-not $Sysmon) {
        @{ type = 'user'; sessionId = $session; timestamp = [DateTime]::UtcNow.ToString('o'); message = @{ content = @(@{ type = 'tool_result'; tool_use_id = $id; content = 'ok' }) } } | ConvertTo-Json -Depth 9 -Compress | Add-Content $rec
    }
}
$script:shell = "$env:SystemRoot\System32\WindowsPowerShell\v1.0\powershell.exe"
if ($Sysmon) { New-Item -ItemType Directory -Force "$w\bin" | Out-Null; Copy-Item $script:shell "$w\bin\claude.exe"; $script:shell = "$w\bin\claude.exe" }

# 出事之前的样子
$path0 = (1..30 | ForEach-Object { "C:\Users\demo\tools\some-long-directory-name-$_\bin" }) -join ';'
$path0 = '%USERPROFILE%\go\bin;' + $path0
$k = [Microsoft.Win32.Registry]::CurrentUser.OpenSubKey('Environment', $true); $k.SetValue('Path', $path0, 'ExpandString'); $k.Close()
[Environment]::SetEnvironmentVariable('DEMO_API_KEY', 'old-secret-value', 'User')
New-Item $run -ErrorAction SilentlyContinue | Out-Null
New-ItemProperty $run -Name demoapp -Value "`"$w\app\demo.exe`" --token=oldtoken123" -Force | Out-Null
Set-ItemProperty $inet ProxyEnable 0
git config --global user.name before
$git0 = Get-Content "$env:USERPROFILE\.gitconfig" -Raw
$hosts0 = Get-Content $hosts -Raw
Snap; Start-Sleep 1

# AI 干的事。有 Sysmon 时由同一个进程执行全部命令，和真实的一次会话一样
if ($Sysmon) { $script:batch = [Collections.ArrayList]@() }
AI "setx PATH `"$('C:\only\' + ('x' * 1200))`""        # setx 会截断到 1024 个字符（anthropics/claude-code 问题 6463 的情形）
AI "setx DEMO_API_KEY new-secret-value"
AI "Set-ItemProperty '$inet' ProxyServer 127.0.0.1:7890; Set-ItemProperty '$inet' ProxyEnable 1"
AI "git config --global user.name after"
AI "Add-Content '$hosts' '10.1.2.3 demo.example.com'"
AI "npm install -g cowsay@1.6.0"
AI "Remove-ItemProperty '$run' -Name demoapp"
AI "sc.exe create aidemo binPath= '$w\app\demo.exe'"
AI "schtasks /create /f /tn aitask /tr '$w\app\demo.exe' /sc onlogon"
if ($Sysmon) { $all = $batch -join "`n"; $script:batch = $null; AI $all }
Start-Sleep 3

$list = Json ai --since 1h
& $Whodid ai --since 1h | Out-Host
$entries = @($list.sessions | ForEach-Object { $_.entries })
Check '所有改动归在同一次会话' (@($list.sessions).Count -eq 1) @($list.sessions).Count
$want = [ordered]@{ path = 'env|user\PATH'; key = 'env|user\DEMO_API_KEY'; proxy = 'setting|proxy\user'; git = 'config|*gitconfig'; hosts = 'setting|hosts\demo.example.com'
    npm = 'package|*cowsay*'; run = 'autostart|hkcu\run\demoapp'; svc = 'service|aidemo'; task = 'task|\aitask' }
$id = @{}
foreach ($x in $want.GetEnumerator()) {
    $cat, $key = $x.Value -split '\|', 2
    $e = $entries | Where-Object { $_.change.category -eq $cat -and ($_.change.key -eq $key -or $_.change.key -like $key) } | Select-Object -First 1
    $any = @((Json log --since 1h).entries) | Where-Object { $_.change.category -eq $cat -and ($_.change.key -eq $key -or $_.change.key -like $key) } | Select-Object -First 1
    Check "清单里有 $($x.Key)" $e "记录里的：$($any | ConvertTo-Json -Depth 9 -Compress)"
    $id[$x.Key] = if ($e) { $e.change.id } else { $any.change.id }
}
$text = (& $Whodid ai --since 1h --all | Out-String) + (& $Whodid show $id.key | Out-String) + (& $Whodid show $id.run | Out-String)
Check '不显示密钥' (-not ($text -match 'secret-value|oldtoken123')) $text
Check '说明 setx 截断' ($text -match '被 setx 截断')
& $Whodid show $id.path | Out-Host
$db = [IO.File]::Open("$env:WHODID_DATA\whodid.db", 'Open', 'Read', 'ReadWrite'); $m = New-Object IO.MemoryStream; $db.CopyTo($m); $db.Close()
Check '数据库里没有明文密钥' (-not [Text.Encoding]::UTF8.GetString($m.ToArray()).Contains('old-secret-value'))

# 只有本人能在终端里撤销
& $Whodid revert $id.path 2>&1 | Out-String | Set-Variable refused
Check '不是本人操作时拒绝撤销' ($LASTEXITCODE -ne 0 -and $refused -match '本人') $refused

# 不确认就不动
Revert "$($id.path)" 'no' | Out-Null
Check '没有确认时不改动' ((Raw Path) -ne $path0)

# 第 1 级：设置
$ok = Revert "$($id.path)|$($id.key)|$($id.proxy)|$($id.git)|$($id.hosts)|$($id.run)" 'yes'
Check '撤销命令成功' $ok
Check 'PATH 完整恢复' ((Raw Path) -eq $path0 -and (Get-Item $envKey).GetValueKind('Path') -eq 'ExpandString') (Raw Path)
Check '密钥变量恢复' ((Raw DEMO_API_KEY) -eq 'old-secret-value')
Check '代理恢复' ((Get-ItemProperty $inet).ProxyEnable -eq 0)
Check '.gitconfig 恢复' ((Get-Content "$env:USERPROFILE\.gitconfig" -Raw) -eq $git0)
Check 'hosts 恢复' ((Get-Content $hosts -Raw).Trim() -eq $hosts0.Trim()) (Get-Content $hosts -Raw)
Check '启动项恢复' ((Get-ItemProperty $run).demoapp -eq "`"$w\app\demo.exe`" --token=oldtoken123") (Get-ItemProperty $run).demoapp

# 撤销之后不能再撤销一次；之后又被改过的值不动
Check '不能重复撤销' (-not (Revert "$($id.path)" 'yes') -and $RevertOut -match '已经撤销过')
AI "setx DEMO_TWO a"; Snap; AI "setx DEMO_TWO b"; Snap
$two = @((Json log --since 1h).entries) | Where-Object { $_.change.key -eq 'user\DEMO_TWO' -and $_.change.kind -eq 'added' }
Check '之后又改过的值不动' (-not (Revert "$($two.change.id)" 'yes') -and (Raw DEMO_TWO) -eq 'b')

# AI 覆盖 PATH 之后别的软件又正常加了一项：撤销时只还原 AI 改的部分，新加的要留下
$before = Raw Path
AI "setx PATH C:\ai-only"
Snap
$mine = @((Json log --since 1h).entries) | Where-Object { $_.change.key -eq 'user\PATH' } | Select-Object -Last 1
$k = [Microsoft.Win32.Registry]::CurrentUser.OpenSubKey('Environment', $true); $k.SetValue('Path', (Raw Path) + ';C:\later-tool', $k.GetValueKind('Path')); $k.Close()
Check '后来加过内容时仍能撤销' (Revert "$($mine.change.id)" 'yes')
Check 'PATH 恢复原有目录并保留后来加的' ((Raw Path) -eq "$before;C:\later-tool") (Raw Path)
Check '值的类型没有退化' ((Get-Item $envKey).GetValueKind('Path') -eq 'ExpandString')

# 版本管理工具那样只换链接目标：应当指出是链接变了，并能在内存里验证
New-Item -ItemType Directory -Force "$w\v1", "$w\v2" | Out-Null
Copy-Item C:\Windows\System32\whoami.exe "$w\v1\linked.exe"; Copy-Item C:\Windows\System32\hostname.exe "$w\v2\linked.exe"
New-Item -ItemType Junction "$w\current" -Target "$w\v1" | Out-Null
$k = [Microsoft.Win32.Registry]::CurrentUser.OpenSubKey('Environment', $true); $k.SetValue('Path', (Raw Path) + ";$w\current", $k.GetValueKind('Path')); $k.Close()
Snap
(Get-Item "$w\current").Delete(); New-Item -ItemType Junction "$w\current" -Target "$w\v2" | Out-Null
$c = Json cmd linked
& $Whodid cmd linked | Out-Host
Check '指出是链接目标变了' (@($c.steps)[0].causes[0].change.key -like 'link\*current') (@($c.steps)[0].causes | ConvertTo-Json -Depth 8 -Compress)

# 第 3 级：全局包、服务、计划任务
$ok = Revert "$($id.npm)|$($id.svc)|$($id.task)" 'yes'
Check '撤销包、服务和任务' $ok
Check 'npm 包已移除' (-not ((npm ls -g --depth=0) -match 'cowsay'))
Check '服务已删除' (-not (Get-Service aidemo -ErrorAction SilentlyContinue))
Check '任务已删除' (-not (Get-ScheduledTask aitask -ErrorAction SilentlyContinue))
Check '删除前有备份' ((Get-ChildItem "$env:WHODID_DATA\removed").Count -ge 2)

# 第 3 级：按软件名撤销，只挑其中一项，再卸载软件
Invoke-WebRequest https://github.com/ip7z/7zip/releases/download/25.01/7z2501-x64.msi -OutFile "$w\7z.msi"
Snap
if ((Get-ItemProperty HKLM:\Software\Microsoft\Windows\CurrentVersion\Uninstall\* | Where-Object DisplayName -like '7-Zip 25*')) { Write-Host '测试机器上已有这个版本' }
AI "Start-Process msiexec -Wait -ArgumentList '/i $w\7z.msi /qn /norestart INSTALLDIR=$w\seven'"
Start-Sleep 3; Snap
$sw = @((Json log --since 1h).entries) | Where-Object { $_.change.category -eq 'software' -and $_.change.new.a.name -like '7-Zip*' -and $_.change.kind -eq 'added' } | Select-Object -First 1
Check '记录了新软件' $sw
Set-Content "$w\seven\my-data.txt" x
Check '取消时不卸载' ((Revert '7-Zip' '') -and (Test-Path "$w\seven\7z.exe"))
Check '卸载软件' (Revert '7-Zip' "$($sw.change.id)")
Check '软件已不在' (-not (Test-Path "$w\seven\7z.exe"))
Check '提示残留的文件夹' ($RevertOut -match 'seven' -and $RevertOut -match '可能是你的数据')
$aiAll = @((Json ai --since 1h).sessions | ForEach-Object { $_.entries })
$e = $aiAll | Where-Object { $_.change.id -eq $sw.change.id }
Check '清单里有 AI 安装的软件' $e
Check '撤销时移除的命令不算在 AI 头上' (-not ($aiAll | Where-Object { $_.change.category -eq 'pathexe' -and $_.change.kind -eq 'removed' }))
& $Whodid ai --since 1h | Out-Host

# 第 2 级：受保护文件夹里的文件
$proj = "$w\proj"; New-Item -ItemType Directory -Force "$proj\src" | Out-Null
Set-Content "$proj\src\main.go" "package main`nfunc main() {}"; Set-Content "$proj\notes.txt" 重要笔记; Set-Content "$proj\mine.txt" 1
& $Whodid protect $proj | Out-Host
Check '开始保护文件夹' ($LASTEXITCODE -eq 0)
Start-Sleep 1
$rec2 = "$env:USERPROFILE\.claude\projects\C--demo\$([guid]::NewGuid()).jsonl"; $s2 = (Split-Path $rec2 -LeafBase)
function Rec($uses) { @{ type = 'assistant'; sessionId = $s2; cwd = $proj; timestamp = [DateTime]::UtcNow.ToString('o'); message = @{ content = @($uses) } } | ConvertTo-Json -Depth 9 -Compress | Add-Content $rec2 }
Rec @{ type = 'tool_use'; id = 'f1'; name = 'Edit'; input = @{ file_path = "$proj\src\main.go" } }
Set-Content "$proj\src\main.go" 坏了
Rec @{ type = 'tool_use'; id = 'f2'; name = 'Write'; input = @{ file_path = "$proj\new.go" } }
Set-Content "$proj\new.go" x
Rec @{ type = 'tool_use'; id = 'f3'; name = 'Bash'; input = @{ command = 'rm notes.txt' } }
Remove-Item "$proj\notes.txt"
Start-Sleep 4; Set-Content "$proj\mine.txt" 我自己改的
$t = Measure-Command { $f = Json files --since 1h }
& $Whodid files --since 1h | Out-Host
Write-Host ("列出文件变化用时 {0:n2} 秒" -f $t.TotalSeconds)
Check '文件归到这次会话' (@($f.sessions).Count -eq 1 -and @($f.sessions[0].entries | Where-Object level -ne 'unknown').Count -eq 3) ($f | ConvertTo-Json -Depth 9 -Compress)
Check '自己改的文件不算在 AI 头上' (@($f.other).Count -eq 1 -and $f.other[0].change.path -like '*mine.txt')
$env:WHODID_TEST_CMD = 'restore'
$lock = [IO.File]::Open("$proj\src\main.go", 'Open', 'Read', 'Read')
Revert $s2.Substring(0, 8) 'yes' | Out-Null
Check '文件被占用时说明是谁' ($RevertOut -match '进程号') $RevertOut
$lock.Close()
Check '按会话恢复文件' (Revert $s2.Substring(0, 8) 'yes')
Check '改坏的文件已恢复' ((Get-Content "$proj\src\main.go" -Raw) -match 'func main')
Check '删掉的文件已找回' ((Get-Content "$proj\notes.txt" -Raw).Trim() -eq '重要笔记')
Check '新建的文件已移除' (-not (Test-Path "$proj\new.go"))
Check '自己改的文件没有动' ((Get-Content "$proj\mine.txt" -Raw).Trim() -eq '我自己改的')
$env:WHODID_TEST_CMD = $null
& $Whodid ai --since 1h --all | Select-Object -Last 12 | Out-Host
Finish
