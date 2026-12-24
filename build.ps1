# 编译出 dist\whodid.exe 和不显示窗口的 dist\whodidw.exe
$ErrorActionPreference = 'Stop'
$env:GOOS = 'windows'; $env:CGO_ENABLED = '0'
New-Item -ItemType Directory -Force "$PSScriptRoot\dist" | Out-Null
Push-Location $PSScriptRoot
try {
    go build -trimpath -ldflags '-s -w' -o dist\whodid.exe ./cmd/whodid
    if ($LASTEXITCODE) { throw '编译失败' }
    go build -trimpath -ldflags '-s -w -H windowsgui' -o dist\whodidw.exe ./cmd/whodid
    if ($LASTEXITCODE) { throw '编译失败' }
} finally { Pop-Location }
