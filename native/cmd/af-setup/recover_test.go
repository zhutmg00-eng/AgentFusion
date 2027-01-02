package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const crashCode = 83

func TestStoppedSetupHelper(t *testing.T) {
	dir := os.Getenv("M17_CUT_ROOT")
	if dir == "" {
		return
	}
	cut := os.Getenv("M17_CUT")
	action := os.Getenv("M17_ACTION")
	b := testBundle(t, "new")
	if action == "uninstall" {
		b = testBundle(t, "old")
	}
	if e := deployAt(action, dir, b, func(p string) {
		if p == cut {
			os.Exit(crashCode)
		}
	}); e != nil {
		t.Fatal(e)
	}
	t.Fatalf("never reached %s", cut)
}
func stopped(t *testing.T, dir, action, cut string) {
	t.Helper()
	c := exec.Command(os.Args[0], "-test.run=^TestStoppedSetupHelper$")
	c.Env = append(os.Environ(), "M17_CUT_ROOT="+dir, "M17_ACTION="+action, "M17_CUT="+cut)
	o, e := c.CombinedOutput()
	var ex *exec.ExitError
	if !errors.As(e, &ex) || ex.ExitCode() != crashCode {
		t.Fatalf("%s %s: %s %v", action, cut, o, e)
	}
}
func prepareCut(t *testing.T, action, dir string) bundle {
	t.Helper()
	a, b := testBundle(t, "old"), testBundle(t, "new")
	if action != "install" {
		if e := deploy("install", dir, a); e != nil {
			t.Fatal(e)
		}
		if e := os.WriteFile(filepath.Join(dir, "not-owned"), []byte("retain"), 0600); e != nil {
			t.Fatal(e)
		}
	}
	if action == "uninstall" {
		return a
	}
	return b
}
func TestCrashRecoveryMatrix(t *testing.T) {
	for _, op := range []string{"install", "upgrade", "uninstall"} {
		cuts := []string{"intent", "commit", "cleanup:intent"}
		for _, n := range managed {
			if op != "uninstall" {
				cuts = append(cuts, "stage:"+n, "publish:"+n, "cleanup:new-"+n)
			}
			if op != "install" {
				cuts = append(cuts, "backup:"+n, "cleanup:old-"+n)
			}
		}
		for _, point := range cuts {
			t.Run(op+"/"+point, func(t *testing.T) {
				dir := filepath.Join(t.TempDir(), "安装")
				b := prepareCut(t, op, dir)
				stopped(t, dir, op, point)
				if e := deploy("recover", dir, b); e != nil {
					t.Fatal(e)
				}
				didCommit := point == "commit" || strings.HasPrefix(point, "cleanup:")
				if op == "install" && !didCommit || op == "uninstall" && didCommit {
					for _, n := range managed {
						if _, e := os.Stat(filepath.Join(dir, n)); !os.IsNotExist(e) {
							t.Fatalf("unexpected %s: %v", n, e)
						}
					}
				} else {
					expected := b
					if !didCommit {
						expected = testBundle(t, "old")
					}
					if e := deploy("verify", dir, expected); e != nil {
						t.Fatal(e)
					}
				}
				if op != "install" {
					if p, e := os.ReadFile(filepath.Join(dir, "not-owned")); e != nil || string(p) != "retain" {
						t.Fatal("user file changed")
					}
				}
			})
		}
	}
}
func TestRecoveryCanBeInterrupted(t *testing.T) {
	for _, phase := range []string{"undo-new:" + app, "undo-old:" + app, "cleanup:old-" + app, "cleanup:intent"} {
		t.Run(phase, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "安装")
			b := prepareCut(t, "upgrade", dir)
			stopped(t, dir, "upgrade", "publish:"+receipt)
			stopped(t, dir, "recover", phase)
			if e := deploy("recover", dir, b); e != nil {
				t.Fatal(e)
			}
			if e := deploy("verify", dir, testBundle(t, "old")); e != nil {
				t.Fatal(e)
			}
		})
	}
}
func TestRecoveryNeverOverwritesUnknown(t *testing.T) {
	for _, test := range []string{"replace-same-bytes", "wrong-installer", "modified-backup", "unknown-private"} {
		t.Run(test, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "安装")
			b := prepareCut(t, "upgrade", dir)
			stopped(t, dir, "upgrade", "publish:"+receipt)
			switch test {
			case "replace-same-bytes":
				if e := os.Remove(filepath.Join(dir, app)); e != nil {
					t.Fatal(e)
				}
				if e := os.WriteFile(filepath.Join(dir, app), b[app], 0600); e != nil {
					t.Fatal(e)
				}
			case "wrong-installer":
				b = testBundle(t, "old")
			case "modified-backup":
				if e := os.WriteFile(filepath.Join(dir, transaction, "old-LICENSE"), []byte("changed"), 0600); e != nil {
					t.Fatal(e)
				}
			case "unknown-private":
				if e := os.WriteFile(filepath.Join(dir, transaction, "keep-private"), []byte("keep"), 0600); e != nil {
					t.Fatal(e)
				}
			}
			if e := deploy("recover", dir, b); e == nil {
				t.Fatal("unproven ownership was accepted")
			}
			for _, n := range managed {
				d, e := os.ReadFile(filepath.Join(dir, n))
				if e != nil || !bytes.Equal(d, testBundle(t, "new")[n]) {
					t.Fatal("live file changed:", n)
				}
			}
		})
	}
}
func TestInstallerExclusive(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "trial")
	b := testBundle(t, "old")
	observed := []string{}
	e := deployAt("install", dir, b, func(where string) {
		if where == "publish:"+receipt {
			for _, op := range []string{"verify", "upgrade", "recover", "uninstall"} {
				if e := deploy(op, dir, b); e == nil {
					t.Errorf("%s admitted during publish", op)
				} else {
					observed = append(observed, op)
				}
			}
		}
	})
	if e != nil || !slices.Equal(observed, []string{"verify", "upgrade", "recover", "uninstall"}) {
		t.Fatal(observed, e)
	}
}

func TestRecoverAfterCommitKeepsLastBackup(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "trial")
	b := prepareCut(t, "upgrade", dir)
	stopped(t, dir, "upgrade", "commit")
	if e := os.WriteFile(filepath.Join(dir, "README.md"), []byte("user replacement"), 0600); e != nil {
		t.Fatal(e)
	}
	if e := deploy("recover", dir, b); e == nil {
		t.Fatal("missing published release must retain recovery files")
	}
	if d, e := os.ReadFile(filepath.Join(dir, committedDir, "old-"+app)); e != nil || !bytes.Equal(d, testBundle(t, "old")[app]) {
		t.Fatal("lost previous release")
	}
}
func TestChangedIdentityAfterVerification(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "trial")
	b := prepareCut(t, "upgrade", dir)
	n := "README.md"
	path := filepath.Join(dir, n)
	e := deployAt("upgrade", dir, b, func(c string) {
		if c == "stage:"+receipt {
			// Hold the original name independently so FileID cannot be recycled.
			if e := os.Rename(path, path+".previous"); e != nil {
				t.Fatal(e)
			}
			if e := os.WriteFile(path, testBundle(t, "old")[n], 0600); e != nil {
				t.Fatal(e)
			}
		}
	})
	if e == nil {
		t.Fatal("replaced old file accepted")
	}
	if e := deploy("verify", dir, testBundle(t, "old")); e != nil {
		t.Fatal(e)
	}
}
