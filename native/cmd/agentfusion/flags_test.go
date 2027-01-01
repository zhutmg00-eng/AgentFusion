package main

import "testing"

func TestParseFlagsRejectsInvalidNormalMode(t *testing.T) {
	for _, args := range [][]string{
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
