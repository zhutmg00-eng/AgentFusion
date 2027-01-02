package main

import (
	"agentfusion/native/internal/app"
	"agentfusion/native/internal/kernel/sessionflow"
	"agentfusion/native/internal/migrationhost"
	"context"
	"os"
	"path/filepath"
)

func standaloneBackend(f flags) (string, app.Launcher, error) {
	dir := f.dataRoot
	if dir == "" {
		dir = filepath.Join(filepath.Dir(executablePath()), "AgentFusion-GoData")
	}
	root, err := migrationhost.PrepareStandalone(dir)
	if err != nil {
		return "", nil, err
	}
	scopes, err := parseLegacyScope(f.goLegacyScope)
	if err != nil {
		return "", nil, err
	}
	return root, func(ctx context.Context) (*app.Service, error) {
		p, err := migrationhost.Start(ctx, migrationhost.Options{Standalone: true, DataRoot: root, Version: "0.4.1", Open: func(c context.Context, root, _ string, pub func(string, string, string, any, bool) error) (migrationhost.App, error) {
			srv, err := sessionflow.OpenDesktop(c, root, dpapiCrypto{}, pub)
			if err != nil {
				return nil, err
			}
			if len(scopes) > 0 {
				err = srv.AttachLegacyCopy(scopes)
			}
			if err == nil && f.toolManifest != "" {
				err = srv.SetNativeTools(f.toolManifest)
			}
			if err != nil {
				_ = srv.Close()
				return nil, err
			}
			return srv, nil
		}})
		if err != nil {
			return nil, err
		}
		return &app.Service{BaseURL: p.BaseURL, Token: p.Token, PID: os.Getpid(), Done: p.Done, Stderr: func() string { return "" }, Shutdown: p.Shutdown, Kill: p.Shutdown, Close: p.Shutdown}, nil
	}, nil
}
