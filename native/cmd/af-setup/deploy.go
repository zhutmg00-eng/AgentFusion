package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
)

func stage(root *os.Root, path string, data []byte) error {
	f, e := root.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0700)
	if e != nil {
		return e
	}
	if _, e = f.Write(data); e == nil {
		e = f.Sync()
	}
	return errors.Join(e, f.Close())
}

func deploy(action, dir string, b bundle) error { return deployAt(action, dir, b, func(string) {}) }

// cut is an in-process observation point for tests only (no CLI/environment hook).
func deployAt(action, dir string, b bundle, cut func(string)) (err error) {
	if !slices.Contains([]string{"install", "upgrade", "verify", "uninstall", "recover"}, action) {
		return errors.New("未知操作")
	}
	if err = localDir(dir); err != nil {
		return err
	}
	release, err := setupLock(dir)
	if err != nil {
		return err
	}
	defer release()
	if action == "install" {
		if err = os.Mkdir(dir, 0700); err != nil {
			return errors.New("安装需要尚不存在的独立目录")
		}
		defer func() {
			if err != nil {
				_ = os.Remove(dir)
			}
		}()
	}
	st, e := os.Lstat(dir)
	if e != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return errors.New("安装路径无效或为链接")
	}
	root, e := os.OpenRoot(dir)
	if e != nil {
		return e
	}
	defer root.Close()
	state, e := txState(root)
	if e != nil {
		return e
	}
	if action == "recover" {
		if state == "" {
			return errors.New("没有待恢复事务")
		}
		return recoverTx(root, state, b, cut)
	}
	if state != "" {
		return errors.New("发现未完成事务，请用该次操作的安装器执行 recover")
	}
	var old bundle
	original := map[string]os.FileInfo{}
	if action != "install" {
		for _, n := range managed {
			original[n], e = root.Lstat(n)
			if e != nil {
				return e
			}
		}
		old, e = loadDir(root, managed)
		if e != nil {
			return fmt.Errorf("旧安装校验失败：%w", e)
		}
		if action != "upgrade" && !bytes.Equal(old[receipt], b[receipt]) {
			return errors.New("请使用与当前版本匹配的安装器")
		}
	}
	if action == "verify" {
		return nil
	}
	if e = root.Mkdir(transaction, 0700); e != nil {
		return e
	}
	j := intent{Version: 2, Action: action, New: digest(b[receipt])}
	if old != nil {
		j.Old = string(old[receipt])
	}
	raw, e := json.Marshal(j)
	if e != nil {
		return e
	}
	if e = stage(root, filepath.Join(transaction, "intent.json"), raw); e != nil {
		return e
	}
	cut("intent")
	defer func() {
		if err == nil {
			return
		}
		found, e := txState(root)
		if e != nil || found == "" {
			return
		}
		err = errors.Join(err, recoverTx(root, found, b, func(string) {}))
	}()
	if action != "uninstall" {
		for _, n := range managed {
			if e = stage(root, txfile(transaction, "new-", n), b[n]); e != nil {
				return e
			}
			cut("stage:" + n)
		}
	}
	if action != "install" {
		for _, n := range managed {
			now, e := root.Lstat(n)
			if e != nil || !os.SameFile(original[n], now) {
				return errors.New("文件自校验后已被替换")
			}
			if e = root.Rename(n, txfile(transaction, "old-", n)); e != nil {
				return fmt.Errorf("请先关闭应用：%w", e)
			}
			moved, e := root.Lstat(txfile(transaction, "old-", n))
			if e != nil || !os.SameFile(moved, original[n]) {
				return errors.New("备份文件身份发生变化")
			}
			data, e := readFile(root, txfile(transaction, "old-", n))
			if e != nil || !bytes.Equal(data, old[n]) {
				return errors.New("旧文件自校验后变化，保留事务供检查")
			}
			cut("backup:" + n)
		}
	}
	if action != "uninstall" {
		for _, n := range managed {
			if e = root.Link(txfile(transaction, "new-", n), n); e != nil {
				return e
			}
			cut("publish:" + n)
		}
		check, e := loadDir(root, managed)
		if e != nil || !bytes.Equal(check[receipt], b[receipt]) {
			return errors.New("发布校验失败")
		}
	}
	if e = root.Rename(transaction, committedDir); e != nil {
		return e
	}
	cut("commit")
	return cleanupTx(root, committedDir, j, b, cut)
}
