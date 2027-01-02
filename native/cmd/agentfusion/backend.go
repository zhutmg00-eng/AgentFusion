package main

import (
	"agentfusion/native/internal/app"
	"fmt"
	"regexp"
	"strings"
)

const standaloneBuild = true

func windowStateKey(_ flags) string { return "go-desktop" }

func backendFor(parsed flags) (string, app.Launcher, error) {
	return standaloneBackend(parsed)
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
