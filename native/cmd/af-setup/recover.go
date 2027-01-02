package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const committedDir = transaction + ".committed"
const rolledBackDir = transaction + ".rolledback"

type intent struct {
	Version          int
	Action, New, Old string
}

func digest(p []byte) string       { return fmt.Sprintf("%x", sha256.Sum256(p)) }
func txfile(s, p, n string) string { return filepath.Join(s, p+n) }
func statOptional(r *os.Root, name string) (os.FileInfo, error) {
	i, e := r.Lstat(name)
	if os.IsNotExist(e) {
		return nil, nil
	}
	return i, e
}
func txState(r *os.Root) (string, error) {
	state := ""
	for _, p := range []string{transaction, committedDir, rolledBackDir} {
		s, e := statOptional(r, p)
		if e != nil {
			return "", e
		}
		if s != nil {
			if state != "" || !s.IsDir() || s.Mode()&os.ModeSymlink != 0 {
				return "", errors.New("事务目录冲突或链接")
			}
			state = p
		}
	}
	return state, nil
}
func oldHashes(j intent) (map[string]string, error) {
	m := map[string]string{}
	if j.Action == "install" {
		if j.Old != "" {
			return nil, errors.New("新安装含旧清单")
		}
		return m, nil
	}
	if json.Unmarshal([]byte(j.Old), &m) != nil || len(m) != len(payload) {
		return nil, errors.New("旧清单损坏")
	}
	for _, n := range payload {
		v := m[n]
		if len(v) != 64 || strings.Trim(v, "0123456789abcdef") != "" {
			return nil, errors.New("旧文件摘要无效")
		}
	}
	canonical, _ := json.Marshal(m)
	if string(canonical) != j.Old {
		return nil, errors.New("旧清单非标准")
	}
	m[receipt] = digest(canonical)
	return m, nil
}
func readIntent(r *os.Root, s string, b bundle) (intent, error) {
	var j intent
	p, e := readFile(r, txfile(s, "", "intent.json"))
	if e != nil {
		return j, e
	}
	if len(p) > 4096 || json.Unmarshal(p, &j) != nil || j.Version != 2 || !slices.Contains([]string{"install", "upgrade", "uninstall"}, j.Action) || j.New != digest(b[receipt]) {
		return j, errors.New("事务不属于此安装器或格式不明")
	}
	canonical, _ := json.Marshal(j)
	if !bytes.Equal(canonical, p) {
		return j, errors.New("事务清单不完整")
	}
	_, e = oldHashes(j)
	return j, e
}
func checkTxNames(r *os.Root, s string, j intent) error {
	f, e := r.Open(s)
	if e != nil {
		return e
	}
	defer f.Close()
	entries, e := f.ReadDir(-1)
	if e != nil {
		return e
	}
	for _, f := range entries {
		n := f.Name()
		ok := n == "intent.json" || j.Action != "install" && strings.HasPrefix(n, "old-") && slices.Contains(managed, n[4:]) || j.Action != "uninstall" && strings.HasPrefix(n, "new-") && slices.Contains(managed, n[4:])
		if !ok || !f.Type().IsRegular() {
			return errors.New("发现未知事务文件，不删除")
		}
	}
	return nil
}
func same(r *os.Root, a, b string) bool {
	x, e := r.Lstat(a)
	if e != nil || !x.Mode().IsRegular() {
		return false
	}
	y, e := r.Lstat(b)
	return e == nil && y.Mode().IsRegular() && os.SameFile(x, y)
}
func matchFile(r *os.Root, n, h string) error {
	p, e := readFile(r, n)
	if e != nil || digest(p) != h {
		return fmt.Errorf("文件不再匹配，保留原状：%s", n)
	}
	return nil
}

// No paths from the journal are ever used to access the filesystem. Unknown
// replacements (including a byte-for-byte copy of a newly published file) win.
func recoverTx(r *os.Root, s string, b bundle, cut func(string)) error {
	if s != transaction {
		if info, e := statOptional(r, txfile(s, "", "intent.json")); e != nil {
			return e
		} else if info == nil {
			return r.Remove(s)
		} // only if already empty
	}
	j, e := readIntent(r, s, b)
	if e != nil {
		return e
	}
	if s != transaction {
		return cleanupTx(r, s, j, b, cut)
	}
	if e = checkTxNames(r, s, j); e != nil {
		return e
	}
	old, _ := oldHashes(j)
	type step struct {
		n               string
		remove, restore bool
	}
	steps := []step{}
	for _, n := range managed {
		orig, e := statOptional(r, n)
		if e != nil {
			return e
		}
		back := txfile(s, "old-", n)
		bi, e := statOptional(r, back)
		if e != nil {
			return e
		}
		fresh := txfile(s, "new-", n)
		fi, e := statOptional(r, fresh)
		if e != nil {
			return e
		}
		if fi != nil {
			if e = matchFile(r, fresh, digest(b[n])); e != nil {
				return e
			}
		}
		if bi != nil {
			if e = matchFile(r, back, old[n]); e != nil {
				return e
			}
		}
		step := step{n: n}
		switch {
		case orig == nil:
			if j.Action != "install" && bi == nil {
				return fmt.Errorf("旧文件和备份均缺失：%s", n)
			}
			step.restore = bi != nil
		case fi != nil && same(r, n, fresh):
			if j.Action != "install" && bi == nil {
				return fmt.Errorf("缺少旧备份：%s", n)
			}
			step.remove = true
			step.restore = bi != nil
		case bi != nil && same(r, n, back): // restored in previous interrupted recovery
		case j.Action != "install" && bi == nil:
			if e = matchFile(r, n, old[n]); e != nil {
				return e
			}
		default:
			return fmt.Errorf("发现新到达或所有权不明的文件：%s", n)
		}
		steps = append(steps, step)
	}
	for _, q := range steps {
		if q.remove {
			if !same(r, q.n, txfile(s, "new-", q.n)) {
				return errors.New("文件已变化")
			}
			if e = r.Remove(q.n); e != nil {
				return e
			}
			cut("undo-new:" + q.n)
		}
		if q.restore {
			if e = r.Link(txfile(s, "old-", q.n), q.n); e != nil {
				return e
			}
			cut("undo-old:" + q.n)
		}
	}
	if j.Action != "install" {
		restored, e := loadDir(r, managed)
		if e != nil || string(restored[receipt]) != j.Old {
			return errors.New("回滚校验失败")
		}
	}
	if e = r.Rename(s, rolledBackDir); e != nil {
		return e
	}
	return cleanupTx(r, rolledBackDir, j, b, cut)
}
func cleanupTx(r *os.Root, s string, j intent, b bundle, cut func(string)) error {
	if e := checkTxNames(r, s, j); e != nil {
		return e
	}
	old, e := oldHashes(j)
	if e != nil {
		return e
	}
	// Never discard a recovery copy if the published target changed after commit.
	absent := s == committedDir && j.Action == "uninstall" || s == rolledBackDir && j.Action == "install"
	if absent {
		for _, n := range managed {
			live, e := statOptional(r, n)
			if e != nil {
				return e
			}
			if live != nil {
				return errors.New("目标出现未预期文件，保留事务备份")
			}
		}
	} else {
		live, e := loadDir(r, managed)
		if e != nil {
			return fmt.Errorf("目标仍未完整，保留备份：%w", e)
		}
		want := j.Old
		if s == committedDir {
			want = string(b[receipt])
		}
		if string(live[receipt]) != want {
			return errors.New("目标不属于预期版本，保留备份")
		}
	}
	var paths []string
	for _, n := range managed {
		for _, prefix := range []string{"old-", "new-"} {
			p := txfile(s, prefix, n)
			i, e := statOptional(r, p)
			if e != nil {
				return e
			}
			if i == nil {
				continue
			}
			h := old[n]
			if prefix == "new-" {
				h = digest(b[n])
			}
			if e = matchFile(r, p, h); e != nil {
				return e
			}
			paths = append(paths, p)
		}
	}
	for _, p := range paths {
		if e = r.Remove(p); e != nil {
			return e
		}
		cut("cleanup:" + filepath.Base(p))
	}
	if e = r.Remove(txfile(s, "", "intent.json")); e != nil {
		return e
	}
	cut("cleanup:intent")
	return r.Remove(s)
}
