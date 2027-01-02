# Build an unsigned, standalone setup from the exact four-file portable release.
[CmdletBinding()]
param(
    [Parameter(Mandatory=$true)][string]$PortableDir,
    [Parameter(Mandatory=$true)][string]$OutputDir
)
$ErrorActionPreference='Stop'
if (-not [IO.Path]::IsPathFullyQualified($OutputDir) -or $OutputDir -notmatch '^[D-Z]:\\') { throw 'Use an absolute non-C local build directory.' }
$portable = (Resolve-Path -LiteralPath $PortableDir).Path
$module = (Resolve-Path -LiteralPath (Join-Path $PSScriptRoot '..\..\native')).Path
$setup = Join-Path $OutputDir 'AgentFusion-Go-setup.exe'
if ((Test-Path -LiteralPath $setup) -or (Test-Path -LiteralPath "$setup.sha256")) { throw 'Refusing to overwrite an existing release.' }
[IO.Directory]::CreateDirectory($OutputDir) | Out-Null
$builder = Join-Path $OutputDir ('.builder-' + [guid]::NewGuid().ToString('N') + '.exe')
$oldProxy = $env:GOPROXY
$oldToolchain = $env:GOTOOLCHAIN
try {
    $env:GOPROXY = 'off'
    $env:GOTOOLCHAIN = 'local'
    go -C $module build -trimpath -buildvcs=false -o $builder ./cmd/af-setup
    if ($LASTEXITCODE) { throw 'Failed to build the Go packer.' }
    & $builder pack -source $portable -out $setup
    if ($LASTEXITCODE) { throw 'Portable validation or setup packaging failed.' }
    $digest = (Get-FileHash -LiteralPath $setup -Algorithm SHA256).Hash.ToLowerInvariant()
    $sum = $digest + '  ' + [IO.Path]::GetFileName($setup)
    $stream = [IO.File]::Open("$setup.sha256", 'CreateNew', 'Write', 'None')
    try {
        $bytes = [Text.Encoding]::ASCII.GetBytes($sum + [Environment]::NewLine)
        $stream.Write($bytes,0,$bytes.Length)
    } finally { $stream.Dispose() }
    Write-Output $sum
} finally {
    $env:GOPROXY = $oldProxy
    $env:GOTOOLCHAIN = $oldToolchain
    if (Test-Path -LiteralPath $builder) { Remove-Item -LiteralPath $builder }
}
