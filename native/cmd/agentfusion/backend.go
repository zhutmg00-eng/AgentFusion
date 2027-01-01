package main

import (
	"agentfusion/native/internal/app"
	"agentfusion/native/internal/host"
	"agentfusion/native/internal/kernel/external"
	"agentfusion/native/internal/kernel/sessionflow"
	"agentfusion/native/internal/migrationhost"
	"context"
	"fmt"
	"github.com/egoist/mygo"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

func windowStateKey(f flags) string {
	if f.nativePilot {
		return "migration-pilot"
	}
	return "main"
}

// Each mode resolves exactly one backend before any request. The pilot never
// resolves a Node executable, reads installation data-root config, or opens
// a production SQLite file. It cannot be selected by a normal restart.
type pilotObserver struct{ start, close func(external.Kind, int) }

func backendFor(parsed flags) (string, app.Launcher, error) {
	return backendWithObserver(parsed, pilotObserver{})
}
func backendWithObserver(parsed flags, observed pilotObserver) (string, app.Launcher, error) {
	if parsed.nativePilot {
		if parsed.dataRoot == "" || parsed.pilotEndpoint == "" {
			return "", nil, fmt.Errorf("试用需要独立数据根和显式回环网关")
		}
		protocol, err := migrationhost.NormalizeProtocol(parsed.pilotProtocol)
		if err != nil {
			return "", nil, err
		}
		legacy, err := parseLegacyScope(parsed.pilotLegacyScope)
		if err != nil {
			return "", nil, err
		}
		if parsed.pilotBrowserClose && (!filepath.IsAbs(parsed.pilotToolNode) || !fileExists(parsed.pilotToolNode) || !filepath.IsAbs(parsed.installDir) || !fileExists(filepath.Join(parsed.installDir, "src", "desktop", "entry.js"))) {
			return "", nil, fmt.Errorf("试用工具需要指向候选安装目录及明确的 Node 可执行文件")
		}
		root := parsed.dataRoot
		for _, dir := range []string{parsed.installDir, filepath.Dir(executablePath())} {
			if dir == "" {
				continue
			}
			a, er := filepath.Abs(dir)
			if er != nil {
				return "", nil, er
			}
			if rel, err := filepath.Rel(a, root); err == nil && (rel == "." || rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))) {
				return "", nil, fmt.Errorf("试用数据目录必须与安装目录分离")
			}
		}
		root, err = migrationhost.PrepareRoot(root)
		if err != nil {
			return "", nil, err
		}
		return root, func(ctx context.Context) (*app.Service, error) {
			p, e := migrationhost.Start(ctx, migrationhost.Options{DataRoot: root, Endpoint: parsed.pilotEndpoint, Version: "0.4.1", Protocol: protocol, Open: func(c context.Context, dir, u string, pub func(string, string, string, any, bool) error) (migrationhost.App, error) {
				s, err := sessionflow.OpenWithProtocol(c, dir, u, protocol, pub)
				if err != nil {
					return nil, err
				}
				if len(legacy) > 0 {
					if err = s.AttachLegacyCopy(legacy); err != nil {
						_ = s.Close()
						return nil, err
					}
				}
				if parsed.pilotBrowserClose {
					if err = s.SetExternal(&sessionflow.ExternalOptions{AllowBrowserClose: true, OnStart: observed.start, OnClose: observed.close, InstallDir: parsed.installDir, Node: parsed.pilotToolNode, DataRoot: filepath.Join(dir, "external-runtime")}); err != nil {
						_ = s.Close()
						return nil, err
					}
				}
				return s, nil
			}})
			if e != nil {
				return nil, e
			}
			return &app.Service{BaseURL: p.BaseURL, Token: p.Token, PID: os.Getpid(), Done: p.Done, Stderr: func() string { return "" }, Shutdown: p.Shutdown, Kill: p.Shutdown, Close: p.Shutdown}, nil
		}, nil
	}
	installDir, err := resolveInstallDir(parsed)
	if err != nil {
		return "", nil, err
	}
	nodePath, err := resolveNode(parsed, installDir)
	if err != nil {
		return "", nil, err
	}
	dataRoot, err := host.ResolveDataRoot(host.DataRootOptions{
		Override:  firstNonEmpty(parsed.dataRoot, os.Getenv("FUSION_DATA_ROOT")),
		Packaged:  parsed.packaged || mygo.App.IsPackaged(),
		ConfigDir: installDir,
		Platform:  runtime.GOOS,
		ExecPath:  executablePath(),
	})
	if err != nil {
		return "", nil, err
	}
	return dataRoot, app.HostLauncher(host.Options{
		NodePath: nodePath, EntryScript: filepath.Join(installDir, "src", "desktop", "entry.js"),
		InstallDir: installDir, DataRoot: dataRoot, Crypto: dpapiCrypto{},
		GoModels: parsed.modelBackend != "node",
	}), nil
}

var scopeID = regexp.MustCompile("^[A-Za-z0-9_-]{1,80}$")

func parseLegacyScope(raw string) (map[string]string, error) {
	scopes := map[string]string{}
	if raw == "" {
		return scopes, nil
	}
	if len(raw) > 16200 {
		return nil, fmt.Errorf("旧库只读范围过大")
	}
	for _, part := range strings.Split(raw, ",") {
		sid, pid, ok := strings.Cut(part, "=")
		if !ok || !scopeID.MatchString(sid) || !scopeID.MatchString(pid) || pid == "pilot-project" || len(scopes) >= 100 {
			return nil, fmt.Errorf("旧库范围仅可用非重复的会话ID=项目ID，不可填路径或试用项目")
		}
		if _, dup := scopes[sid]; dup {
			return nil, fmt.Errorf("重复的旧库会话范围")
		}
		scopes[sid] = pid
	}
	return scopes, nil
}
