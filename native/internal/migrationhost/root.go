// Package migrationhost provides an explicit, isolated, in-process Go desktop pilot.
// It is not the default service, and never falls back after dispatching a request.
package migrationhost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const ModelID = "pilot-chat"
const ProjectID = "pilot-project"
const markerName = ".agentfusion-native-pilot-v1"

func validLocatedPath(p string) bool {
	if !filepath.IsAbs(p) || filepath.Clean(p) != p || strings.ContainsAny(p, "\r\n\x00") {
		return false
	}
	if runtime.GOOS == "windows" {
		v := filepath.VolumeName(p)
		if len(v) != 2 || v[1] != ':' || strings.EqualFold(v, "C:") {
			return false
		}
	}
	return true
}
func samePath(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// PrepareRoot only accepts a genuinely separate test root. Its existing parent
// must be real, and a reused directory must carry the exact pilot marker.
// A nonempty, unmarked root is rejected before any file in it is opened.
func PrepareRoot(dir string) (string, error) {
	return prepareData(dir, false)
}

// PrepareStandalone refuses the pilot, pre-migration roots and ambiguous paths.
// A standalone root never adopts a nonempty directory or reads legacy settings.
func PrepareStandalone(dir string) (string, error) {
	return prepareData(dir, true)
}
func prepareData(dir string, standalone bool) (string, error) {
	if standalone && (!validLocatedPath(dir) || filepath.Dir(dir) == dir) {
		return "", errors.New("Go 桌面需要非系统盘上的独立绝对数据目录")
	}
	if !standalone && (!validLocatedPath(dir) || !strings.HasPrefix(filepath.Base(dir), "go-migration-pilot-") || len(filepath.Base(dir)) <= len("go-migration-pilot-")) {
		return "", errors.New("Go 试用需显式指定非系统盘上的绝对 go-migration-pilot-<name> 独立数据根")
	}
	parent := filepath.Dir(dir)
	rp, err := filepath.EvalSymlinks(parent)
	if err != nil || !samePath(rp, parent) {
		return "", errors.New("试用目录的上级必须是已有真实目录")
	}
	info, err := os.Lstat(dir)
	if os.IsNotExist(err) {
		if err = os.Mkdir(dir, 0700); err != nil {
			return "", err
		}
	} else if err != nil {
		return "", err
	} else if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("拒绝非目录或链接的试用根")
	}
	rd, err := filepath.EvalSymlinks(dir)
	if err != nil || !samePath(rd, dir) {
		return "", errors.New("拒绝重解析的数据目录")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	marker := filepath.Join(dir, markerName)
	expected := "AgentFusion synthetic Go pilot v1\n" + dir + "\n"
	if standalone {
		marker = filepath.Join(dir, ".agentfusion-go-v1")
		expected = "AgentFusion Go desktop v1\n" + dir + "\n"
	}
	if len(entries) == 0 {
		f, e := os.OpenFile(marker, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
		if e != nil {
			return "", e
		}
		_, e = io.WriteString(f, expected)
		if e == nil {
			e = f.Sync()
		}
		ce := f.Close()
		if e != nil {
			return "", e
		}
		if ce != nil {
			return "", ce
		}
	} else {
		st, e := os.Lstat(marker)
		if e != nil || !st.Mode().IsRegular() || st.Size() != int64(len(expected)) {
			return "", errors.New("拒绝打开未标记或非空的既有数据根")
		}
		b, e := os.ReadFile(marker)
		if e != nil || string(b) != expected {
			return "", errors.New("试用标记不匹配")
		}
	}
	for _, entry := range entries {
		if entry.Type()&os.ModeSymlink != 0 {
			return "", errors.New("拒绝在试用数据根内跟随链接")
		}
	}
	dataDir := filepath.Join(dir, "data")
	df, e := os.ReadDir(dataDir)
	if e != nil && !os.IsNotExist(e) {
		return "", e
	}
	for _, old := range df {
		n := old.Name()
		if n == "go-pilot-sprints" && old.IsDir() && old.Type()&os.ModeSymlink == 0 {
			resolved, err := filepath.EvalSymlinks(filepath.Join(dataDir, n))
			if err == nil && samePath(resolved, filepath.Join(dataDir, n)) {
				continue
			}
		}
		allowed := false
		bases := []string{"go-pilot.db", "go-pilot-children.db"}
		if standalone {
			bases = append(bases, "go-events.db")
		}
		for _, base := range bases {
			for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
				if n == base+suffix {
					allowed = true
				}
			}
		}
		if !allowed || !old.Type().IsRegular() {
			return "", errors.New("试用根包含未识别或已有正式数据库；拒绝打开")
		}
	}
	work := filepath.Join(dir, "workspace")
	if e := os.MkdirAll(work, 0700); e != nil {
		return "", e
	}
	rw, e := filepath.EvalSymlinks(work)
	if e != nil || !samePath(rw, work) {
		return "", errors.New("试用工作区不是真实目录")
	}
	return dir, nil
}
func validateEndpoint(raw string) (string, error) {
	u, e := url.Parse(raw)
	if e != nil || u.Scheme != "http" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" || u.RawPath != "" || u.Path != "/v1" {
		return "", errors.New("试用网关必须是明确的 http://回环IP:端口/v1 合成服务")
	}
	h := u.Hostname()
	if h != "127.0.0.1" && h != "::1" {
		return "", errors.New("试用网关必须为数值回环地址")
	}
	p, e := strconv.Atoi(u.Port())
	if e != nil || p <= 0 || p > 65535 {
		return "", errors.New("缺少试用网关端口")
	}
	return u.String(), nil
}

// VerifyEndpoint prevents accidentally targeting a real paid provider behind a
// local proxy. No credential or prompt is sent during the single GET.
func VerifyEndpoint(ctx context.Context, raw string) (string, error) {
	u, e := validateEndpoint(raw)
	if e != nil {
		return "", e
	}
	tr := &http.Transport{Proxy: nil, DialContext: (&net.Dialer{Timeout: 2 * time.Second}).DialContext}
	defer tr.CloseIdleConnections()
	c := &http.Client{Transport: tr, Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, e := http.NewRequestWithContext(ctx, "GET", u+"/models", nil)
	if e != nil {
		return "", e
	}
	res, e := c.Do(req)
	if e != nil {
		return "", errors.New("本机试用网关握手不可用")
	}
	defer res.Body.Close()
	if res.StatusCode != 200 || res.Header.Get("X-AgentFusion-Pilot-Fixture") != "1" {
		return "", errors.New("网关未声明合成试用能力；不会发送对话")
	}
	b, e := io.ReadAll(io.LimitReader(res.Body, 65537))
	if e != nil || len(b) > 65536 {
		return "", errors.New("试用目录响应无效")
	}
	var v struct{ Data []struct{ ID string } }
	if json.Unmarshal(b, &v) != nil {
		return "", errors.New("试用目录响应无效")
	}
	for _, m := range v.Data {
		if m.ID == ModelID {
			return u, nil
		}
	}
	return "", fmt.Errorf("试用目录缺少 %s", ModelID)
}
