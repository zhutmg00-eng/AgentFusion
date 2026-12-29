# M0 调研 · Windows 构建（`mygo vet` / `mygo build` / 体积与签名首启）

**日期**：2026-12-29　**状态**：已实测

## 1. 环境与 `mygo doctor`

```powershell
cd native
go tool mygo vet ./...
go tool mygo doctor
```

- **已核实**：
  - `go tool mygo vet ./...`：**退出码 0，全仓 0 告警**（覆盖 `cmd/`、`internal/`、`spikes/`）。
  - `go tool mygo doctor`：`go1.27.5 windows/amd64`、`signtool.exe`（`C:\Program Files (x86)\Windows Kits\10\bin\10.0.26100.0\x64\signtool.exe`）、`gh.exe` 均就绪；本机未预装 `makensis`（`mygo build` 制作安装包时会自动下载 NSIS 3.13，便携构建可用 `-skip-installer`）。

## 2. Windows 产物体积实测对比

均在同一份 W3 工作树（`CGO_ENABLED=0`，`windows/amd64`）上实测：

| 构建方式 | 命令 | 产物体积 | 备注 |
| --- | --- | ---: | --- |
| 默认 `go build` | `go build ./cmd/agentfusion` | 27.97 MB (29,327,360 B) | 含调试符号与控制台子系统 |
| 禁 WebView 标签 | `go build -tags mygo_nowebview ./cmd/agentfusion` | 27.93 MB (29,281,792 B) | 纯原生路径本身未链接 WebView 代码 |
| 剥离符号 + GUI | `go build -tags mygo_nowebview -ldflags "-s -w -H windowsgui" ./cmd/agentfusion` | 19.59 MB (20,541,952 B) | 体积直降 30% |
| **`go tool mygo build`** | `go tool mygo build -skip-installer -platform windows/amd64` | **18.47 MB (19,368,960 B)** | 耗时 36.7 s；自动嵌版本信息/Per-Monitor DPI manifest/去开发期代码 |

> 坑记录：Windows PowerShell 5.1 的 `Set-Content -Encoding UTF8` 默认写入 UTF-8 BOM，`mygo.json` 带 BOM 会报 `invalid character '\ufeff'`；生成或提交 `mygo.json` 必须使用无 BOM UTF-8。

## 3. `mygo.json` 草案（供 M4 打包接入）

```json
{
  "name": "AgentFusion",
  "slug": "agentfusion",
  "identifier": "com.agentfusion.desktop",
  "version": "0.4.0",
  "main": "./cmd/agentfusion",
  "out": "../dist/native",
  "windows": {
    "displayName": "AgentFusion"
  }
}
```

- `mygo build` 默认按平台把 `AgentFusion.exe` 放进 `<out>/windows-amd64/`，并在存在 `resources/` 或配置 `resources` 白名单时把随包资源复制到 exe 同级目录。
- **整包预算提醒（`MYGO_DESKTOP.md` §5）**：18.47 MB 仅为 Go/MyGo 主外壳，最终便携包仍需加上随包私有 Node LTS 运行时、`src/` 与技能、以及 M3 预览解析进程；正式打包必须对齐 `scripts/build_portable.mjs` 的白名单并禁止打入数据根、密钥、Electron dist、`web/vendor`。

## 4. 签名与 Smart App Control 首启风险

- 依据 `DEV_CONVENTIONS.md` §2.5 与 `mygo-core.md` §7：Windows 上**未签名 exe + Smart App Control / Defender 扫描首启约 1.6 s**，代码签名后降至 **0.2–0.3 s**。
- `mygo.json` 支持 `windows.certificate`（`.pfx` 证书路径）直接调用本机已检出的 `signtool.exe` 完成签名（`mygo build` 会在生成安装包与更新包前先对 `AgentFusion.exe` 与随包可执行文件签名）。
- **待办（M4 发布前）**：
  1. 用自签名开发证书在本地跑通 `windows.certificate` + `signtool` 流程，对比未签名 vs 签名首启耗时（20 次冷启动 p50/p95）。
  2. 验证 `mygo build` 生成的 NSIS 安装包在无 Node 环境的 Windows 11 虚拟机上的安装、卸载保留数据根与升级回滚流程，与现有 `AgentFusion-<ver>-win-x64-setup.exe` 发布资产命名及 `.sha256` 校验保持一致。
