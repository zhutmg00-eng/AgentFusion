# AgentFusion

Windows native desktop application built with Go and MyGo.

## Requirements

- Windows x64
- Go >= 1.27.3 (see `native/go.mod`)
- PowerShell 7 (`pwsh`)

## Build & Run

```powershell
# Run from source (use an isolated non-C data root)
go -C native run -tags standalone ./cmd/agentfusion --data-root D:\AgentFusion-GoData

# Build standalone executable
pwsh -NoProfile -File scripts/build_native.ps1

# Build standalone portable package
pwsh -NoProfile -File scripts/build_go_desktop.ps1 -Output D:\AgentFusion-Go-Portable

# Build offline installer
pwsh -NoProfile -File scripts/go-installer/build.ps1 `
  -PortableDir D:\AgentFusion-Go-Portable `
  -OutputDir   D:\AgentFusion-Go-Installer
```

## Test

```powershell
go -C native test -count=1 -p 1 ./...
go -C native vet ./...
go -C native tool mygo vet ./...
```

## License

MIT — see [LICENSE](LICENSE).
