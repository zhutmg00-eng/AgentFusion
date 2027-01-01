package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"agentfusion/native/internal/host"
	"agentfusion/native/internal/platform"
	"agentfusion/native/internal/views"
)

type e2ePlatformCrypto struct{}

func (e2ePlatformCrypto) Protect(plain []byte) ([]byte, error) {
	out, err := platform.Protect(plain)
	if err != nil {
		if errors.Is(err, platform.ErrUnsupported) {
			return nil, fmt.Errorf("%w: %v", host.ErrCryptoUnsupported, err)
		}
		return nil, err
	}
	return out, nil
}

func (e2ePlatformCrypto) Unprotect(sealed []byte) ([]byte, error) {
	out, err := platform.Unprotect(sealed)
	if err != nil {
		if errors.Is(err, platform.ErrUnsupported) {
			return nil, fmt.Errorf("%w: %v", host.ErrCryptoUnsupported, err)
		}
		return nil, err
	}
	return out, nil
}

// TestM1EndToEndRealNodeAndMockGateway verifies the complete M1 closed loop
// against the real Node desktop entry (src/desktop/entry.js), real DPAPI
// credential bridge, and a controllable loopback OpenAI-compatible mock gateway:
//
//	configure model (DPAPI key -> os persistence) -> create task (preset + input)
//	-> live streaming reply -> stop running turn -> accept -> restart -> read history.
func TestM1EndToEndRealNodeAndMockGateway(t *testing.T) {
	for _, backend := range []string{"node", "go"} {
		t.Run(backend, func(t *testing.T) { testDesktopModelTransport(t, backend == "go") })
	}
}

func testDesktopModelTransport(t *testing.T, goModels bool) {
	if testing.Short() {
		t.Skip("M1 end-to-end test launches real Node processes")
	}
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not on PATH")
	}
	if _, err := platform.Protect([]byte("probe")); err != nil {
		t.Skip("DPAPI unavailable on this OS")
	}

	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	repoRoot := filepath.Clean(filepath.Join(wd, "..", "..", ".."))
	entry := filepath.Join(repoRoot, "src", "desktop", "entry.js")
	if _, err := os.Stat(entry); err != nil {
		t.Skipf("desktop entry missing: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(repoRoot, "temp"), 0o755); err != nil {
		t.Fatal(err)
	}
	dataRoot, err := os.MkdirTemp(filepath.Join(repoRoot, "temp"), "w3-m1-e2e-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dataRoot) })

	// Controllable loopback OpenAI-compatible mock gateway.
	var (
		slowTurn    atomic.Bool
		slowStarted = make(chan struct{}, 2)
		slowStopped = make(chan struct{}, 2)
		wantGo      atomic.Bool
		reject      atomic.Bool
		rejected    atomic.Int32
		authMu      sync.Mutex
		seenAuths   []string
	)
	const secretKey = "sk-m1-e2e-dpapi-key-987654"
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authMu.Lock()
		seenAuths = append(seenAuths, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
		authMu.Unlock()
		t.Logf("mock-gw: %s %s", r.Method, r.URL.Path)

		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"gpt-5-mock","object":"model"}]}`))
		case "/v1/chat/completions":
			if strings.HasPrefix(r.UserAgent(), "Go-http-client/") != wantGo.Load() || r.Header.Get("Authorization") != "Bearer "+secretKey {
				t.Error("unexpected completion transport or authorization")
			}
			if reject.Load() {
				rejected.Add(1)
				http.Error(w, "synthetic refusal", http.StatusServiceUnavailable)
				return
			}
			bodyBytes, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
			var body map[string]any
			_ = json.Unmarshal(bodyBytes, &body)
			stream, _ := body["stream"].(bool)
			if !stream {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"id":"cmpl-1","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"OK"},"finish_reason":"stop"}]}`))
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Cache-Control", "no-cache")
			w.WriteHeader(http.StatusOK)
			sendChunk := func(delta string) {
				payload, _ := json.Marshal(map[string]any{
					"id":      "chatcmpl-m1",
					"object":  "chat.completion.chunk",
					"created": 0,
					"model":   "gpt-5-mock",
					"choices": []map[string]any{{
						"index":         0,
						"delta":         map[string]any{"role": "assistant", "content": delta},
						"finish_reason": nil,
					}},
				})
				_, _ = w.Write([]byte("data: " + string(payload) + "\n\n"))
				flush(w)
			}
			if slowTurn.Load() {
				sendChunk("慢速流式首段内容，等待手动停止…")
				select {
				case slowStarted <- struct{}{}:
				default:
				}
				// Hold the stream open until client aborts or timeout.
				select {
				case <-r.Context().Done():
					slowStopped <- struct{}{}
					return
				case <-time.After(20 * time.Second):
					return
				}
			}
			sendChunk("第一段流式回复：")
			time.Sleep(30 * time.Millisecond)
			sendChunk("已完成 W3 端到端闭环验证。")
			stopPayload, _ := json.Marshal(map[string]any{
				"id":      "chatcmpl-m1",
				"object":  "chat.completion.chunk",
				"created": 0,
				"model":   "gpt-5-mock",
				"choices": []map[string]any{{
					"index":         0,
					"delta":         map[string]any{},
					"finish_reason": "stop",
				}},
			})
			_, _ = w.Write([]byte("data: " + string(stopPayload) + "\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
			flush(w)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer gw.Close()

	startShell := func(useGo bool) *Controller {
		wantGo.Store(useGo)
		post := &serialPost{}
		c := New(Options{
			DataRoot: dataRoot,
			Launch: HostLauncher(host.Options{
				GoModels:    useGo,
				ExtraEnv:    []string{"FUSION_GATEWAY=" + gw.URL + "/v1"},
				EntryScript: entry,
				InstallDir:  repoRoot,
				DataRoot:    dataRoot,
				Crypto:      e2ePlatformCrypto{},
			}),
			Post:            post.post,
			HealthInterval:  5 * time.Second,
			RefreshDebounce: 30 * time.Millisecond,
			RequestTimeout:  15 * time.Second,
		})
		c.Start()
		waitForLong(t, 45*time.Second, "进入工作台", func() bool { return c.Phase() == PhaseWorkbench })
		return c
	}

	// ---------- Phase 1: Configure model (DPAPI -> os), create task, stream, accept ----------
	c1 := startShell(goModels)
	defer c1.Close()

	c1.Actions().OnOpenSettings()
	waitForLong(t, 15*time.Second, "加载设置和实际模型执行方", func() bool {
		st := c1.Model().Settings.Peek()
		return !st.Loading && st.ModelTransport == map[bool]string{true: "go", false: "node"}[goModels]
	})

	keyCopy := secretKey
	c1.Actions().OnSaveConnection("custom", gw.URL+"/v1", &keyCopy)
	waitForLong(t, 15*time.Second, "DPAPI 密钥保存并持久化为 os", func() bool {
		st := c1.Model().Settings.Peek()
		return !st.Saving && st.APIKeyConfigured && st.CredentialPersistence == "os"
	})

	c1.Actions().OnRefreshModels()
	waitForLong(t, 15*time.Second, "刷新 mock 网关模型目录", func() bool {
		for _, m := range c1.Model().Settings.Peek().Models {
			if m.ID == "gpt-5-mock" {
				return true
			}
		}
		return false
	})

	c1.Actions().OnSelectModel("gpt-5-mock")
	waitForLong(t, 15*time.Second, "设为默认模型且 ModelReady", func() bool {
		return c1.Model().Settings.Peek().Model == "gpt-5-mock" && c1.Model().ModelReady.Peek()
	})

	// Create new task with preset + title + validated input material.
	att, err := views.ValidateAttachment("notes.md", []byte("# 输入资料\n请总结闭环结果。\n"))
	if err != nil {
		t.Fatal(err)
	}
	c1.Actions().OnCreateTask(views.NewTaskSubmit{
		Prompt: "请根据参考资料输出一句话总结。",
		Preset: "document",
		Title:  "M1 闭环任务",
		Effort: views.EffortDefault,
		Inputs: []views.Attachment{att},
	})

	// 普通问答（自然对话化 §03）：mock 网关只回正文、不交付产物，回合结束后服务端
	// 回到中性的 idle——保留在最近会话、可直接继续输入，不进待验收。
	waitForLong(t, 8*time.Second, "新任务完成流式回复并回到可继续输入", func() bool {
		d := c1.Model().Current()
		if d == nil || d.State != views.StateIdle {
			return false
		}
		for _, b := range d.Blocks {
			if !b.User && strings.Contains(b.Body, "已完成 W3 端到端闭环验证。") {
				return true
			}
		}
		return false
	}, func() string {
		d := c1.Model().Current()
		return fmt.Sprintf("selected=%q newTaskErr=%q sessions=%+v detail=%+v live=%+v",
			c1.Model().Selected.Peek(), c1.Model().NewTaskError.Peek(), c1.Model().Sessions.Peek(), d, c1.Model().Live.Peek())
	})
	sessionID := c1.Model().Current().ID
	if len(c1.Model().Current().Inputs) != 1 {
		t.Fatalf("输入资料未随会话保存: %+v", c1.Model().Current().Inputs)
	}

	// 普通问答没有可验收的交付物：idle 会话上验收被服务端拒绝（409），
	// 错误就地呈现，会话保持可继续输入。
	c1.Actions().OnAccept()
	waitForLong(t, 15*time.Second, "idle 会话验收被拒绝且会话不变", func() bool {
		d := c1.Model().Current()
		return d != nil && d.State == views.StateIdle && c1.Model().SessionError.Peek() != ""
	})

	// ---------- Phase 2: Create a slow streaming task and Stop it mid-stream ----------
	slowTurn.Store(true)
	c1.Actions().OnNewTask()
	waitForLong(t, 5*time.Second, "回到新任务面板", func() bool { return c1.Model().Selected.Peek() == "" })
	c1.Actions().OnCreateTask(views.NewTaskSubmit{
		Prompt: "开始一个将被中断的长流任务。",
		Preset: "collaborate",
		Title:  "中断测试任务",
		Effort: views.EffortDefault,
	})
	select {
	case <-slowStarted:
	case <-time.After(15 * time.Second):
		t.Fatal("等待慢速流启动超时")
	}
	waitForLong(t, 10*time.Second, "收到慢速流增量", func() bool {
		return strings.Contains(c1.Model().Live.Peek().Text, "慢速流式首段内容")
	})
	c1.Actions().OnStop()
	waitForLong(t, 15*time.Second, "停止后退出运行状态", func() bool {
		d := c1.Model().Current()
		return d != nil && !d.Running()
	})

	select {
	case <-slowStopped:
	case <-time.After(5 * time.Second):
		t.Fatal("停止没有传到供应商")
	}

	// Graceful shutdown of first service instance.
	c1.Close()

	// ---------- Phase 3: Restart fresh service instance -> verify DPAPI key & history ----------
	slowTurn.Store(false)
	c2 := startShell(!goModels)
	defer c2.Close()

	c2.Actions().OnOpenSettings()
	waitForLong(t, 15*time.Second, "重启后读取 DPAPI 密钥状态", func() bool {
		st := c2.Model().Settings.Peek()
		return !st.Loading && st.APIKeyConfigured && st.CredentialPersistence == "os" && st.Model == "gpt-5-mock" &&
			st.ModelTransport == map[bool]string{true: "go", false: "node"}[!goModels]
	})

	waitForLong(t, 15*time.Second, "重启后恢复历史会话列表", func() bool {
		for _, s := range c2.Model().Sessions.Peek() {
			if s.ID == sessionID && s.State == views.StateIdle {
				return true
			}
		}
		return false
	})

	c2.Model().SelectSession(sessionID)
	c2.Actions().OnSelectSession(sessionID)
	waitForLong(t, 15*time.Second, "重启后回看历史消息内容", func() bool {
		d := c2.Model().Current()
		if d == nil || d.ID != sessionID {
			return false
		}
		for _, b := range d.Blocks {
			if !b.User && strings.Contains(b.Body, "已完成 W3 端到端闭环验证。") {
				return true
			}
		}
		return false
	})

	// Issue a new POST against the same database after fallback or upgrade.
	// A 503 on Go must not reach the old provider transport or retry loop.
	reject.Store(!goModels)
	c2.Actions().OnNewTask()
	waitForLong(t, 5*time.Second, "返回新任务", func() bool { return c2.Model().Selected.Peek() == "" })
	c2.Actions().OnCreateTask(views.NewTaskSubmit{Prompt: "恢复后发起请求", Preset: "collaborate", Title: "恢复后请求", Effort: views.EffortDefault})
	waitForLong(t, 15*time.Second, "恢复后新请求结束", func() bool {
		d := c2.Model().Current()
		if d == nil || d.ID == sessionID || d.Running() {
			return false
		}
		if !goModels {
			return rejected.Load() > 0
		}
		for _, b := range d.Blocks {
			if !b.User && strings.Contains(b.Body, "已完成 W3 端到端闭环验证。") {
				return true
			}
		}
		return false
	})
	if !goModels && rejected.Load() != 1 {
		t.Fatalf("Go 请求遭拒后重放，共 %d 次", rejected.Load())
	}

	// Confirm the real gateway actually received our Bearer secret key.
	authMu.Lock()
	foundAuth := false
	for _, a := range seenAuths {
		if strings.Contains(a, "Bearer "+secretKey) {
			foundAuth = true
			break
		}
	}
	authMu.Unlock()
	if !foundAuth {
		t.Fatal("mock 网关未收到经 DPAPI 解密后的 Bearer API Key")
	}
}

func waitForLong(t *testing.T, timeout time.Duration, what string, cond func() bool, diag ...func() string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	extra := ""
	if len(diag) > 0 && diag[0] != nil {
		extra = " | " + diag[0]()
	}
	t.Fatalf("等待超时（%s）：%s%s", timeout, what, extra)
}
