# 实验用的安装包：都从各自的 GitHub 发布页下载最新版。
# 名称、仓库、文件名规则、静默参数（msi 不需要）
$Msi = @(
    @('pandoc', 'jgm/pandoc', 'windows-x86_64\.msi$'),
    @('neovim', 'neovim/neovim', 'win64\.msi$'),
    @('keepassxc', 'keepassxreboot/keepassxc', 'Win64\.msi$'),
    @('flameshot', 'flameshot-org/flameshot', 'win64\.msi$'),
    @('oh-my-posh', 'JanDeDobbeleer/oh-my-posh', 'x64\.msi$'),
    @('starship', 'starship/starship', 'x86_64-pc-windows-msvc\.msi$'),
    @('nushell', 'nushell/nushell', 'x86_64-pc-windows-msvc\.msi$'),
    @('gitextensions', 'gitextensions/gitextensions', '\.msi$'),
    @('cppcheck', 'danmar/cppcheck', '\.msi$'),
    @('sqlitebrowser', 'sqlitebrowser/sqlitebrowser', 'win64\.msi$')
)
$Exe = @(
    @('notepad++', 'notepad-plus-plus/notepad-plus-plus', 'Installer\.x64\.exe$', '/S'),
    @('sharex', 'ShareX/ShareX', 'setup.*\.exe$', '/VERYSILENT /NORESTART /NORUN'),
    @('winmerge', 'WinMerge/winmerge', 'x64-Setup\.exe$', '/VERYSILENT /NORESTART'),
    @('wezterm', 'wez/wezterm', 'setup\.exe$', '/VERYSILENT /NORESTART'),
    @('greenshot', 'greenshot/greenshot', 'INSTALLER.*\.exe$', '/VERYSILENT /NORESTART'),
    @('imagemagick', 'ImageMagick/ImageMagick', 'Q16-HDRI-x64-dll\.exe$', '/VERYSILENT /NORESTART /TASKS=modifypath'),
    @('autohotkey', 'AutoHotkey/AutoHotkey', 'setup\.exe$', '/silent'),
    @('naps2', 'cyanfish/naps2', 'win-x64\.exe$', '/VERYSILENT /NORESTART'),
    @('handbrake', 'HandBrake/HandBrake', 'x86_64-Win_GUI\.exe$', '/S'),
    @('altsnap', 'RamonUnch/AltSnap', 'x64.*inst\.exe$', '/S')
)

function Get-Packages { # 并行下载，返回 名称 → 文件和参数
    $dir = Join-Path $env:TEMP 'pkgs'; New-Item -ItemType Directory -Force $dir | Out-Null
    $all = ($Msi + $Exe) | ForEach-Object { [pscustomobject]@{ Name = $_[0]; Repo = $_[1]; Match = $_[2]; Args = $_[3] } }
    $got = $all | ForEach-Object -ThrottleLimit 6 -Parallel {
        $p = $_
        try {
            $h = if ($env:GH_TOKEN) { @{ Authorization = "Bearer $env:GH_TOKEN" } } else { @{} }
            $r = Invoke-RestMethod "https://api.github.com/repos/$($p.Repo)/releases/latest" -Headers $h
            $a = $r.assets | Where-Object name -Match $p.Match | Select-Object -First 1
            if (-not $a) { throw "没有符合的文件：$($r.assets.name -join ' ')" }
            $f = Join-Path $using:dir $a.name
            Invoke-WebRequest $a.browser_download_url -OutFile $f
            [pscustomobject]@{ Name = $p.Name; File = $f; Args = $p.Args }
        } catch { Write-Host "跳过 $($p.Name)：$_" }
    }
    $map = @{}; foreach ($g in $got) { $map[$g.Name] = $g }; $map
}
function Start-Package($p) {
    if ($p.File -like '*.msi') { Start-Process msiexec.exe "/i `"$($p.File)`" /qn /norestart" -PassThru }
    else { Start-Process $p.File $p.Args -PassThru }
}
function Wait-Package($name, $proc) {
    if (-not $proc.WaitForExit(150000)) { Write-Host "$name 超时未结束"; return }
    Write-Host "$name 退出码 $($proc.ExitCode)"
}
