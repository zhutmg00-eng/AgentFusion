package main

import (
	"strings"
	"testing"
)

func TestParseFlagsDoesNotLogValues(t *testing.T) {
	for _, args := range [][]string{{"--packaged=private-value"}, {"private-value"}} {
		if err := parseFlagsFrom(args).parseErr; err == nil || strings.Contains(err.Error(), "private-value") {
			t.Fatal("expected a redacted startup error")
		}
	}
}

func TestParseFlagsRejectsInvalidNormalMode(t *testing.T) {
	if parseFlagsFrom(nil).modelBackend != "go" || parseFlagsFrom([]string{"--model-backend=node"}).modelBackend != "node" {
		t.Fatal("desktop model transport selection")
	}
	for _, args := range [][]string{
		{"--model-backend=auto"},
		{"--native-pilot", "--data-root=D:/sandbox", "--pilot-endpoint=http://localhost", "--model-backend=node"},
		{"--data-rot", `D:\x`},             // typo: unknown flag
		{"--bogus", "--data-root", `D:\x`}, // parse stops: data-root silently dropped before
		{"--data-root"},                    // missing value
		{"--packaged=maybe"},               // invalid bool
		{"--data-root", `D:\x`, "stray"},   // positional leftover
	} {
		if f := parseFlagsFrom(args); f.parseErr == nil {
			t.Errorf("%q accepted", args)
		}
	}
	for _, args := range [][]string{nil, {"--data-root", `D:\x`}, {"--install-dir=..", "--packaged"}} {
		if f := parseFlagsFrom(args); f.parseErr != nil || f.nativePilot {
			t.Errorf("%q: %v", args, f.parseErr)
		}
	}
	if f := parseFlagsFrom([]string{"--native-pilot"}); f.parseErr == nil {
		t.Error("incomplete pilot accepted")
	}
}
