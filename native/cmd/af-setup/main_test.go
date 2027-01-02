package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func testBundle(t *testing.T, v string) bundle {
	t.Helper()
	b := bundle{}
	for _, name := range payload {
		b[name] = []byte(v + " " + name)
	}
	if e := b.validate(); e != nil {
		t.Fatal(e)
	}
	return b
}

func TestSetupLifecycle(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "安装程序")
	a, b := testBundle(t, "old"), testBundle(t, "new")
	call := func(action string, payload bundle, want bool) {
		t.Helper()
		if e := deploy(action, dir, payload); (e == nil) != want {
			t.Fatal(action, e)
		}
	}
	call("install", a, true)
	side := filepath.Join(dir, "AgentFusion-GoData")
	if e := os.Mkdir(side, 0700); e != nil {
		t.Fatal(e)
	}
	keep := []string{filepath.Join(side, "session.db"), filepath.Join(dir, "unrelated.txt")}
	for _, p := range keep {
		if e := os.WriteFile(p, []byte("keep"), 0600); e != nil {
			t.Fatal(e)
		}
	}
	call("install", b, false)
	call("verify", b, false)
	call("uninstall", b, false)
	call("verify", a, true)
	call("upgrade", b, true)
	call("verify", b, true)
	call("uninstall", b, true)
	call("uninstall", b, false)
	for _, name := range managed {
		if _, e := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(e) {
			t.Fatal(name, e)
		}
	}
	for _, p := range keep {
		if data, e := os.ReadFile(p); e != nil || string(data) != "keep" {
			t.Fatal("lost user file")
		}
	}
}

func TestSetupRefusals(t *testing.T) {
	for _, s := range []string{"modified", "unknown", "unfinished", "forged", "link", "nested-root"} {
		t.Run(s, func(t *testing.T) {
			parent := t.TempDir()
			dir := filepath.Join(parent, "target")
			a, b := testBundle(t, "old"), testBundle(t, "new")
			if e := deploy("install", dir, a); e != nil {
				t.Fatal(e)
			}
			var e error
			switch s {
			case "modified":
				e = os.WriteFile(filepath.Join(dir, "LICENSE"), []byte("changed"), 0600)
			case "unknown":
				e = os.Remove(filepath.Join(dir, receipt))
			case "unfinished":
				e = os.Mkdir(filepath.Join(dir, transaction), 0700)
			case "forged":
				e = os.WriteFile(filepath.Join(dir, receipt), []byte(`{"../irrelevant":"any"}`), 0600)
			case "link":
				if e = os.Symlink(dir, filepath.Join(parent, "alias")); e != nil {
					t.Skip("symbolic links unavailable")
				}
				dir = filepath.Join(parent, "alias")
			case "nested-root":
				if e = deploy("install", filepath.Join(parent, "missing", "target"), a); e == nil {
					t.Fatal("accepted missing parent")
				}
				return
			}
			if e != nil {
				t.Fatal(e)
			}
			for _, act := range []string{"upgrade", "uninstall"} {
				if deploy(act, dir, b) == nil {
					t.Fatal("unsafe action", act)
				}
			}
			if got, e := os.ReadFile(filepath.Join(dir, app)); e != nil || !bytes.Equal(got, a[app]) {
				t.Fatal("modified existing application")
			}
		})
	}
}

func TestSetupRejectsUnexpectedPayload(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "src")
	if e := os.Mkdir(src, 0700); e != nil {
		t.Fatal(e)
	}
	for _, name := range append(payload, "config.db") {
		if e := os.WriteFile(filepath.Join(src, name), []byte("placeholder"), 0600); e != nil {
			t.Fatal(e)
		}
	}
	if e := pack("", src, filepath.Join(root, "output")); e == nil {
		t.Fatal("accepted private database")
	}
}
