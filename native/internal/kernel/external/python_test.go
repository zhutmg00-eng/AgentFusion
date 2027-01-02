//go:build m16python

package external

import (
	"context"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestNativePythonPlugin(t *testing.T) {
	python, err := exec.LookPath("python")
	must(t, err)
	script, err := filepath.Abs("testdata/echo.py")
	must(t, err)
	t.Setenv("FUSION_SYNTHETIC_SECRET", "must not inherit")
	const name = "plugin__example__echo"
	factory := NativeFactory(t.TempDir(), []NativeSpec{{Kind: Plugin, Program: python, SHA256: digest(readt(t, python)), Script: script, ScriptSHA256: digest(readt(t, script))}})
	sup, err := New([]Tool{{Name: name, Kind: Plugin, AlwaysAsk: true}}, factory, func(_ context.Context, i Invocation) (bool, error) { return i.ID == "approved", nil })
	must(t, err)
	defer sup.Close()
	must(t, sup.Configure("test", Policy{Plugin: true, Tools: map[string]bool{name: true}}))
	b, err := sup.Invoke(t.Context(), call("test", "approved", name, `{"text":"脚本回声"}`))
	must(t, err)
	var result string
	must(t, json.Unmarshal(b, &result))
	if result != "脚本回声" {
		t.Fatal("bad script output")
	}
}
