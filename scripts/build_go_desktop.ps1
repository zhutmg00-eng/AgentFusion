[CmdletBinding()]
param([Parameter(Mandatory)][string]$Output)
$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
if (-not [IO.Path]::IsPathFullyQualified($Output) -or $Output -notmatch '^[D-Zd-z]:[\\/]' -or (Test-Path -LiteralPath $Output)) {
    throw '请指定尚不存在的非系统盘输出目录'
}
$stage = New-Item -Type Directory -Path $Output
$oldFlags = $env:GOFLAGS
Push-Location $root
try {
    $env:GOFLAGS = '-tags=standalone'
    $tmp = Join-Path $env:TEMP ('af-go-build-' + [guid]::NewGuid().ToString('N'))
    go -C native tool mygo build -platform windows/amd64 -skip-installer -o $tmp
    if ($LASTEXITCODE) { throw 'MyGo 构建失败' }
    $binary = Join-Path $tmp 'windows-amd64\AgentFusion.exe'
    $info = go version -m $binary
    if ($LASTEXITCODE -or -not ($info -match 'tags=.*standalone')) { throw '缺少独立 Go 构建标志' }
    Copy-Item -LiteralPath $binary -Destination $stage.FullName
    Copy-Item -LiteralPath 'LICENSE' -Destination $stage.FullName
    Copy-Item -LiteralPath 'README.md' -Destination (Join-Path $Output 'README.md')
    $modules = go -C native list -deps -f '{{if .Module}}{{.Module.Path}}@{{.Module.Version}}|{{.Module.Dir}}{{end}}' ./cmd/agentfusion
    if ($LASTEXITCODE) { throw '无法枚举依赖' }
    $licenses = foreach ($line in ($modules | Sort-Object -Unique)) {
        if ($line -and -not $line.StartsWith('agentfusion/')) {
            $label, $dir = $line.Split('|')
            $label
            Get-Content -Encoding UTF8 -Raw -LiteralPath (Join-Path $dir 'LICENSE')
        }
    }
    $licenses += Get-Content -Encoding UTF8 -Raw -Path 'native/internal/components/fonts/OFL-*.txt'
    $licenses += Get-Content -Encoding UTF8 -Raw -LiteralPath 'native/internal/kernel/docread/cidmaps/README.md'
    $licenses += Get-Content -Encoding UTF8 -Raw -LiteralPath 'native/internal/kernel/officeskills/skills/NOTICE.md'
    $licenses += Get-Content -Encoding UTF8 -Raw -LiteralPath 'native/internal/kernel/officeskills/skills/pdf/LICENSE.txt'
    $licenses += Get-Content -Encoding UTF8 -Raw -LiteralPath (Join-Path (go env GOROOT) 'LICENSE')
    Set-Content -Encoding UTF8 -LiteralPath (Join-Path $Output 'LICENSE-THIRD-PARTY.txt') -Value $licenses
    Get-FileHash -LiteralPath (Join-Path $Output 'AgentFusion.exe')
} finally {
    $env:GOFLAGS = $oldFlags
    Pop-Location
}
