package app

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"agentfusion/native/internal/client"
	"agentfusion/native/internal/views"
)

func makeNonCTempDir(t *testing.T, prefix string) string {
	t.Helper()
	tempRoot := t.TempDir()
	if runtime.GOOS == "windows" && len(tempRoot) >= 2 && (tempRoot[0] == 'C' || tempRoot[0] == 'c') && tempRoot[1] == ':' {
		base := filepath.Join(`D:\能力测试\temp\fusion-tests`, prefix+"-"+time.Now().Format("150405.000000"))
		if err := os.MkdirAll(base, 0o755); err == nil {
			t.Cleanup(func() { _ = os.RemoveAll(base) })
			return base
		}
	}
	return tempRoot
}

type nodeHarness struct {
	URL   string
	Meta  map[string]any
	stop  func()
	stdin io.WriteCloser
}

func startNodeHarness(t *testing.T, tempRoot, scriptSource string, extraArgs ...string) *nodeHarness {
	t.Helper()
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not in PATH")
	}
	repoRoot, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	scriptPath := filepath.Join(tempRoot, "harness_"+time.Now().Format("150405.000000")+".mjs")
	if err := os.WriteFile(scriptPath, []byte(scriptSource), 0o644); err != nil {
		t.Fatal(err)
	}
	args := append([]string{scriptPath, tempRoot}, extraArgs...)
	cmd := exec.Command(nodeBin, args...)
	cmd.Dir = repoRoot
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderrBuf strings.Builder
	cmd.Stderr = &stderrBuf
	if err := cmd.Start(); err != nil {
		t.Fatalf("start node: %v", err)
	}

	var stopOnce sync.Once
	stopFn := func() {
		stopOnce.Do(func() {
			_ = stdin.Close()
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			select {
			case <-done:
			case <-time.After(4 * time.Second):
				_ = cmd.Process.Kill()
				<-done
			}
		})
	}
	t.Cleanup(stopFn)

	reader := bufio.NewReader(stdout)
	var boot map[string]any
	for {
		line, rerr := reader.ReadString('\n')
		if rerr != nil {
			t.Fatalf("read node boot line: %v (stderr=%s)", rerr, stderrBuf.String())
		}
		if jsonPart, ok := strings.CutPrefix(strings.TrimSpace(line), "BOOT_JSON:"); ok {
			if err := json.Unmarshal([]byte(jsonPart), &boot); err != nil || boot["url"] == "" {
				t.Fatalf("bad boot json %q: %v (stderr=%s)", line, err, stderrBuf.String())
			}
			break
		}
	}
	go func() { _, _ = io.Copy(io.Discard, reader) }()

	return &nodeHarness{
		URL:   boot["url"].(string),
		Meta:  boot,
		stop:  stopFn,
		stdin: stdin,
	}
}

// TestBUG04ControllerArtifactsFullFlow verifies the full Go Controller -> Client -> real Node
// artifacts chain (left rail -> home groups -> project page -> preview -> historical version ->
// remove -> zero model calls -> error vs empty distinction).
func TestBUG04ControllerArtifactsFullFlow(t *testing.T) {
	tempRoot := makeNonCTempDir(t, "go-bug04")
	token := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	statsFile := filepath.Join(tempRoot, "model_calls.json")

	script := `
import fs from "node:fs";
import path from "node:path";
import { pathToFileURL } from "node:url";
process.env.FUSION_DATA_ROOT = process.argv[2];
process.env.FUSION_VERBOSE = "0";
const token = process.argv[3];
const statsFile = process.argv[4];
const load = (rel) => import(pathToFileURL(path.join(process.cwd(), rel)).href);
const { startServer } = await load("src/api/server.js");
const { ArtifactManager, DELIVER_ACTION_AGENT } = await load("src/artifacts/index.js");
const { ModelGateway } = await load("src/kernel/model/gateway.js");
const { closeKernelStores } = await load("src/harness/kernel_backend.js");

let modelCalls = 0;
fs.writeFileSync(statsFile, JSON.stringify({ modelCalls }), "utf8");
const adapter = {
  async *stream() {
    modelCalls += 1;
    fs.writeFileSync(statsFile, JSON.stringify({ modelCalls }), "utf8");
    yield { type: "text_delta", delta: "unexpected" };
    yield { type: "finish", message: { role: "assistant", content: [{ type: "text", text: "unexpected" }], stopReason: "stop", usage: { input: 1, output: 1, total: 2, cost: 0 } } };
  },
};
const model = { id: "fake-m", provider: "fake", contextWindow: 128000, maxTokens: 4096, reasoning: false };
const engine = {
  provider: "fake", defaultModelId: model.id, defaultModel: model, models: [model],
  modelGateway: new ModelGateway({ adapter, defaultModelId: model.id }),
  getModel: (id) => (id === model.id ? model : null),
  gatewayStatus: { ok: true, error: null },
};

const srv = await startServer({ host: "127.0.0.1", port: 0, desktop: { token }, engine, skipGateway: true });
const artMgr = new ArtifactManager({ store: srv.app.store });
const projDirA = path.join(process.argv[2], "projA");
const projDirB = path.join(process.argv[2], "projB");
fs.mkdirSync(projDirA, { recursive: true });
fs.mkdirSync(projDirB, { recursive: true });
const pA = srv.app.store.createProject({ name: "产品研发", root_path: projDirA });
const pB = srv.app.store.createProject({ name: "纯输入项目", root_path: projDirB });

const sA = srv.app.harness.create({ title: "A会话", project_id: pA.id, settings: { promptless: true } });
const sB = srv.app.harness.create({ title: "B会话", project_id: pB.id, settings: { promptless: true } });

// Project A: 2 formal delivered artifacts; a1 has v1 and v2.
const f1v1 = await sA.fileSpace.save({ name: "设计方案.md", content: "# 版本一内容\n初始方案", tags: ["deliverable"], description: "v1" });
const d1v1 = artMgr.deliver({
  sessionId: sA.session_id, projectId: pA.id, fileId: f1v1.file_id, fileSpace: sA.fileSpace,
  action: DELIVER_ACTION_AGENT, note: "初稿", eventKey: "bug04:a1:v1",
});
const f1v2 = await sA.fileSpace.save({ name: "设计方案.md", content: "# 版本二内容\n修订定稿", tags: ["deliverable"], description: "v2" });
const d1v2 = artMgr.deliver({
  sessionId: sA.session_id, projectId: pA.id, fileId: f1v2.file_id, fileSpace: sA.fileSpace,
  action: DELIVER_ACTION_AGENT, note: "定稿", eventKey: "bug04:a1:v2",
});
const f2 = await sA.fileSpace.save({ name: "交付清单.md", content: "# 交付清单\n- item 1", tags: ["deliverable"], description: "list" });
const d2 = artMgr.deliver({
  sessionId: sA.session_id, projectId: pA.id, fileId: f2.file_id, fileSpace: sA.fileSpace,
  action: DELIVER_ACTION_AGENT, note: "清单", eventKey: "bug04:a2:v1",
});

// Project B: ONLY user input upload (NOT a formal delivered artifact).
await sB.fileSpace.save({ name: "inputs/note.txt", content: "用户上传资料", tags: ["input"], actor: "user" });

process.stdout.write("BOOT_JSON:" + JSON.stringify({
  url: srv.url,
  projA: pA.id,
  projB: pB.id,
  sessionA: sA.session_id,
  a1: d1v2.artifact.artifact_id,
  a2: d2.artifact.artifact_id,
}) + "\n");
process.stdin.resume();
process.stdin.on("end", async () => {
  await srv.close();
  closeKernelStores();
  process.exit(0);
});
`
	h := startNodeHarness(t, tempRoot, script, token, statsFile)
	projA := h.Meta["projA"].(string)
	projB := h.Meta["projB"].(string)
	sessionA := h.Meta["sessionA"].(string)
	a1 := h.Meta["a1"].(string)
	a2 := h.Meta["a2"].(string)

	post := &serialPost{}
	c := New(Options{
		DataRoot: tempRoot,
		Launch: func(ctx context.Context) (*Service, error) {
			return &Service{BaseURL: h.URL, Token: token, Done: make(chan struct{})}, nil
		},
		Post:            post.post,
		HealthInterval:  10 * time.Second,
		RefreshDebounce: 20 * time.Millisecond,
		RequestTimeout:  5 * time.Second,
	})
	defer c.Close()
	c.Start()
	waitFor(t, "进入工作台", func() bool { return c.Phase() == PhaseWorkbench })

	// 1) Left rail click -> artifacts home shows ONLY Project A (total=2), NOT Project B.
	c.Actions().OnOpenArtifacts()
	waitFor(t, "产物首页加载完成", func() bool {
		return c.Model().Page.Peek() == views.PageArtifacts &&
			!c.Model().Artifacts.Loading.Peek() &&
			len(c.Model().Artifacts.Groups.Peek()) == 1
	})
	groups := c.Model().Artifacts.Groups.Peek()
	if groups[0].ProjectID != projA || groups[0].ProjectName != "产品研发" || groups[0].Total != 2 {
		t.Fatalf("首页分组应只有项目 A(total=2)，实际: %+v", groups)
	}
	for _, g := range groups {
		if g.ProjectID == projB {
			t.Fatalf("只有上传资料的项目 B 不应出现在产物首页: %+v", g)
		}
	}

	// 2) Enter Project A -> lists both formal artifacts.
	c.Actions().OnOpenArtifactsProject(projA)
	waitFor(t, "项目页加载完成", func() bool {
		p := c.Model().Artifacts.Project.Peek()
		return c.Model().Page.Peek() == views.PageArtifactsProject &&
			!c.Model().Artifacts.Loading.Peek() &&
			p != nil && p.ProjectID == projA && p.Total == 2 && len(p.Items) == 2
	})

	// 3) Open artifact a1 preview -> latest v2 with 2 versions and source session link.
	c.Actions().OnOpenArtifact(a1)
	waitFor(t, "产物预览加载 v2", func() bool {
		p := c.Model().ArtifactPreview.Peek()
		return c.Model().ArtifactPreviewOpen.Peek() && p != nil && !p.Loading && p.SelectedVersion == 2
	})
	prev := c.Model().ArtifactPreview.Peek()
	if !strings.Contains(prev.Text, "版本二内容") || len(prev.Versions) != 2 || prev.SessionID != sessionA {
		t.Fatalf("预览 v2 状态异常: %+v", prev)
	}

	// 4) Switch to historical version v1 -> reads exact v1 snapshot!
	c.Actions().OnSelectArtifactVersion(a1, 1)
	waitFor(t, "切换历史版本 v1", func() bool {
		p := c.Model().ArtifactPreview.Peek()
		return p != nil && !p.Loading && p.SelectedVersion == 1 && strings.Contains(p.Text, "版本一内容")
	})

	// 5) Remove a2 from project artifacts -> project page refreshes to Total == 1.
	c.Actions().OnRemoveArtifact(a2)
	waitFor(t, "移除 a2 后项目页刷新", func() bool {
		p := c.Model().Artifacts.Project.Peek()
		return p != nil && !c.Model().Artifacts.Loading.Peek() && p.Total == 1 && len(p.Items) == 1 && p.Items[0].ID == a1
	})

	// 6) Verify ZERO model calls across the entire artifacts journey.
	rawStats, err := os.ReadFile(statsFile)
	if err != nil {
		t.Fatal(err)
	}
	var st struct {
		ModelCalls int `json:"modelCalls"`
	}
	if err := json.Unmarshal(rawStats, &st); err != nil {
		t.Fatal(err)
	}
	if st.ModelCalls != 0 {
		t.Fatalf("浏览/切换版本/移除产物必须零模型调用，实际=%d", st.ModelCalls)
	}

	// 7) Error state vs empty state distinction on HTTP 500.
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/events":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("id: 1\n\n"))
			flush(w)
			<-r.Context().Done()
		case "/api/health":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "model": "m", "gateway": map[string]any{"ok": true, "models": 1}})
		case "/api/presets":
			_ = json.NewEncoder(w).Encode(map[string]any{"default_preset": "collaborate", "presets": []any{}})
		case "/api/projects":
			_ = json.NewEncoder(w).Encode(map[string]any{"projects": []any{}})
		case "/api/approvals":
			_ = json.NewEncoder(w).Encode(map[string]any{"approvals": []any{}, "mode": "smart"})
		case "/api/sessions":
			_ = json.NewEncoder(w).Encode(map[string]any{"sessions": []any{}})
		case "/api/artifacts":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"产物索引暂时不可用"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer errSrv.Close()
	cErr := New(Options{
		DataRoot: tempRoot,
		Launch: func(ctx context.Context) (*Service, error) {
			return &Service{BaseURL: errSrv.URL, Token: token, Done: make(chan struct{})}, nil
		},
		Post:            (&serialPost{}).post,
		HealthInterval:  10 * time.Second,
		RefreshDebounce: 20 * time.Millisecond,
		RequestTimeout:  2 * time.Second,
	})
	defer cErr.Close()
	cErr.Start()
	waitFor(t, "错误测试控制器进入工作台", func() bool { return cErr.Phase() == PhaseWorkbench })
	cErr.Actions().OnOpenArtifacts()
	waitFor(t, "错误态明确展示而非误报为空", func() bool {
		return !cErr.Model().Artifacts.Loading.Peek() &&
			strings.Contains(cErr.Model().Artifacts.Error.Peek(), "产物索引暂时不可用")
	})
}

// TestBUG05CrossLanguageRecapDecodeAckAndAuxSettings verifies:
//   - Real Node recap with numeric epoch-ms generatedAt decodes cleanly in Go;
//   - Failure or rapid session switch (A -> B) NEVER sends POST /recap/ack and preserves A's auto-show eligibility;
//   - Genuine open installs views.Recap and sends POST /recap/ack so the same recap doesn't auto-show twice;
//   - Background refresh (OnRefresh) NEVER calls /recap;
//   - OnSaveAuxSettings saves aux model/recap/reflection/budget settings to real Node and survives real Node restart.
func TestBUG05CrossLanguageRecapDecodeAckAndAuxSettings(t *testing.T) {
	tempRoot := makeNonCTempDir(t, "go-bug05")
	token := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

	bootScript := `
import path from "node:path";
import { pathToFileURL } from "node:url";
process.env.FUSION_DATA_ROOT = process.argv[2];
process.env.FUSION_VERBOSE = "0";
const token = process.argv[3];
const seedMode = process.argv[4] || "seed";
const load = (rel) => import(pathToFileURL(path.join(process.cwd(), rel)).href);
const { startServer } = await load("src/api/server.js");
const { ArtifactManager, DELIVER_ACTION_AGENT } = await load("src/artifacts/index.js");
const { ModelGateway } = await load("src/kernel/model/gateway.js");
const { closeKernelStores } = await load("src/harness/kernel_backend.js");

const adapter = {
  async *stream() {
    yield { type: "text_delta", delta: "ok" };
    yield { type: "finish", message: { role: "assistant", content: [{ type: "text", text: "ok" }], stopReason: "stop", usage: { input: 5, output: 3, total: 8, cost: 0 } } };
  },
};
const mMain = { id: "fake-main", provider: "fake", contextWindow: 128000, maxTokens: 4096, reasoning: false };
const mAux = { id: "fake-aux-mini", provider: "fake", contextWindow: 64000, maxTokens: 2048, reasoning: false };
const engine = {
  provider: "fake", defaultModelId: mMain.id, defaultModel: mMain, models: [mMain, mAux],
  modelGateway: new ModelGateway({ adapter, defaultModelId: mMain.id }),
  getModel: (id) => (id === mMain.id ? mMain : id === mAux.id ? mAux : null),
  gatewayStatus: { ok: true, error: null },
};

const srv = await startServer({ host: "127.0.0.1", port: 0, desktop: { token }, engine, skipGateway: true });
let sAId = "";
let sBId = "";
if (seedMode === "seed") {
  const sA = srv.app.harness.create({ title: "长对话A", settings: { promptless: true } });
  const sB = srv.app.harness.create({ title: "对话B", settings: { promptless: true } });
  sAId = sA.session_id;
  sBId = sB.session_id;
  srv.app.store.appendHarnessMessage({ session_id: sAId, role: "user", content: "排查问题" });
  srv.app.store.appendHarnessMessage({ session_id: sAId, role: "assistant", content: "已完成核心排查" });
  // Seed real numeric epoch-ms generatedAt + 75h old lastOpenedAt directly in store (exact Node format).
  const now = Date.now();
  const oldOpened = now - 75 * 3600 * 1000;
  srv.app.store.saveRecap(sAId, {
    id: "recap_numeric_ms_1",
    sessionId: sAId,
    coveredFrom: 1,
    coveredSeq: 2,
    generatedAt: now - 74 * 3600 * 1000,
    sections: {
      done: [{ text: "完成了核心排查", ref: 2 }],
      pending: [{ text: "待确认上线窗口" }],
      next: [{ text: "执行最终验证", source: "user" }],
    },
    summary: "已完成核心排查；下一步执行最终验证。",
  });
  srv.app.store.noteSessionOpened(sAId, oldOpened);
}
process.stdout.write("BOOT_JSON:" + JSON.stringify({ url: srv.url, sA: sAId, sB: sBId }) + "\n");
process.stdin.resume();
process.stdin.on("end", async () => {
  await srv.close();
  closeKernelStores();
  process.exit(0);
});
`
	h1 := startNodeHarness(t, tempRoot, bootScript, token, "seed")
	sA := h1.Meta["sA"].(string)
	sB := h1.Meta["sB"].(string)

	// Transparent reverse proxy to observe recap/ack requests and inject 1 transient failure + 1 slow response.
	upstream, err := url.Parse(h1.URL)
	if err != nil {
		t.Fatal(err)
	}
	rp := httputil.NewSingleHostReverseProxy(upstream)
	rp.FlushInterval = -1
	origDir := rp.Director
	rp.Director = func(req *http.Request) {
		origDir(req)
		req.Host = upstream.Host
	}
	var (
		mu             sync.Mutex
		failRecapOnce  = true
		delayRecapOnce = false
		recapHitsA     int
		ackHitsA       int
		recapStarted   = make(chan struct{}, 1)
		releaseRecap   = make(chan struct{})
	)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/api/sessions/"+sA+"/recap" {
			mu.Lock()
			recapHitsA++
			failNow := failRecapOnce
			if failRecapOnce {
				failRecapOnce = false
			}
			delayNow := !failNow && delayRecapOnce
			if delayRecapOnce {
				delayRecapOnce = false
			}
			mu.Unlock()
			if failNow {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"error":"simulated recap failure"}`))
				return
			}
			if delayNow {
				select {
				case recapStarted <- struct{}{}:
				default:
				}
				select {
				case <-releaseRecap:
				case <-r.Context().Done():
					return
				}
			}
		}
		if r.Method == http.MethodPost && r.URL.Path == "/api/sessions/"+sA+"/recap/ack" {
			mu.Lock()
			ackHitsA++
			mu.Unlock()
		}
		rp.ServeHTTP(w, r)
	}))
	defer proxy.Close()

	post := &serialPost{}
	c := New(Options{
		DataRoot: tempRoot,
		Launch: func(ctx context.Context) (*Service, error) {
			return &Service{BaseURL: proxy.URL, Token: token, Done: make(chan struct{})}, nil
		},
		Post:            post.post,
		HealthInterval:  10 * time.Second,
		RefreshDebounce: 20 * time.Millisecond,
		RequestTimeout:  5 * time.Second,
	})
	defer c.Close()
	c.Start()
	waitFor(t, "进入工作台", func() bool { return c.Phase() == PhaseWorkbench })

	// 0) Background refresh must NOT touch /recap at all.
	c.Actions().OnRefresh()
	time.Sleep(150 * time.Millisecond)
	mu.Lock()
	if recapHitsA != 0 || ackHitsA != 0 {
		mu.Unlock()
		t.Fatalf("后台刷新绝不能触发 /recap 或 /ack: recap=%d ack=%d", recapHitsA, ackHitsA)
	}
	mu.Unlock()

	// 1) Transient 500 on first open of sA -> MUST NOT send /ack!
	c.Model().SelectSession(sA)
	c.Actions().OnSelectSession(sA)
	waitFor(t, "首次失败读取结束", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return recapHitsA >= 1 && !c.Model().RecapLoading.Peek()
	})
	time.Sleep(100 * time.Millisecond)
	mu.Lock()
	if ackHitsA != 0 {
		mu.Unlock()
		t.Fatalf("recap 拉取失败时绝不能调用 ack，实际 ackHitsA=%d", ackHitsA)
	}
	delayRecapOnce = true
	mu.Unlock()

	// 2) Rapid switch sA -> sB while sA's recap is in flight -> MUST NOT leak or ack sA!
	c.Model().SelectSession(sA)
	c.Actions().OnSelectSession(sA)
	select {
	case <-recapStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("等待 sA 第二次 recap 请求超时")
	}
	c.Model().SelectSession(sB)
	c.Actions().OnSelectSession(sB)
	close(releaseRecap)
	waitFor(t, "已切到 sB", func() bool { return c.Model().Current() != nil && c.Model().Current().ID == sB })
	time.Sleep(150 * time.Millisecond)
	if r := c.Model().Recap.Peek(); r != nil {
		t.Fatalf("切到 sB 后不应展示 sA 的回顾: %+v", r)
	}
	mu.Lock()
	if ackHitsA != 0 {
		mu.Unlock()
		t.Fatalf("快速切走时绝不能提前消费 sA 的自动展示资格，实际 ackHitsA=%d", ackHitsA)
	}
	mu.Unlock()

	// 3) Now open sA normally -> real Node numeric-ms generatedAt decodes cleanly, Recap renders, and /ack fires!
	c.Model().SelectSession(sA)
	c.Actions().OnSelectSession(sA)
	waitFor(t, "sA 回顾解码并展示且确认 ack", func() bool {
		mu.Lock()
		acked := ackHitsA >= 1
		mu.Unlock()
		r := c.Model().Recap.Peek()
		return acked && r != nil && r.ID == "recap_numeric_ms_1" &&
			len(r.Sections[views.RecapDone]) == 1 &&
			r.Sections[views.RecapDone][0].Text == "完成了核心排查" &&
			r.NextStepDraft == "执行最终验证"
	})
	recap := c.Model().Recap.Peek()
	if recap.GeneratedAt == "" || recap.CoveredSeq != 2 {
		t.Fatalf("数值毫秒 generatedAt 解码异常: %+v", recap)
	}

	// 4) Re-open sA -> already acked, so same recap does NOT auto-show twice.
	c.Model().SelectSession(sB)
	c.Actions().OnSelectSession(sB)
	waitFor(t, "切到 sB", func() bool { return c.Model().Recap.Peek() == nil })
	c.Model().SelectSession(sA)
	c.Actions().OnSelectSession(sA)
	waitFor(t, "再次打开 sA 不再重复自动展示", func() bool {
		mu.Lock()
		hits := recapHitsA
		mu.Unlock()
		return hits >= 4 && !c.Model().RecapLoading.Peek()
	})
	if r := c.Model().Recap.Peek(); r != nil {
		t.Fatalf("已 ack 的同一版回顾不应再次自动展示: %+v", r)
	}

	// 5) Save Aux settings via Controller.OnSaveAuxSettings and verify persistence across REAL Node restart!
	c.Actions().OnOpenSettings()
	waitFor(t, "设置弹窗快照拉取完成", func() bool { return !c.Model().Settings.Peek().Loading })
	c.Actions().OnSaveAuxSettings(views.AuxSettingsSubmit{
		ModelID:              "fake-aux-mini",
		RecapEnabled:         true,
		ReflectionEnabled:    true,
		IdleDelayMinutes:     15,
		DisplayIntervalHours: 48,
		MoneyLimitText:       "3.5", PriceInput: "1.25", PriceOutput: "2.5",
	})
	waitFor(t, "辅助模型设置保存成功", func() bool {
		st := c.Model().Settings.Peek()
		return !st.SavingAux && st.AuxError == "" && st.AuxModel == "fake-aux-mini" &&
			st.AuxRecapEnabled && st.AuxReflectionEnabled && st.AuxIdleMinutes == 15 &&
			st.AuxDisplayHours == 48 && st.AuxMoneyLimit == "3.5"
	})

	// Stop controller + first Node server, then boot a FRESH Node server on the SAME data root!
	c.Close()
	h1.stop()

	h2 := startNodeHarness(t, tempRoot, bootScript, token, "restart")
	cli2, err := client.New(h2.URL, token)
	if err != nil {
		t.Fatal(err)
	}
	persisted, err := cli2.Settings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if persisted.Aux == nil || persisted.Aux.ModelID != "fake-aux-mini" ||
		!persisted.Aux.RecapEnabled || !persisted.Aux.ReflectionEnabled ||
		persisted.Aux.Recap == nil || persisted.Aux.Recap.IdleDelayMs != 900000 ||
		persisted.Aux.Recap.DisplayIntervalHours != 48 ||
		persisted.Aux.MoneyLimit == nil || *persisted.Aux.MoneyLimit != 3.5 {
		t.Fatalf("重启 Node 后辅助模型配置未完整持久化: %+v", persisted.Aux)
	}
}

// TestBUG12NewConversationOmitsPresetEndToEnd verifies that a default Go desktop new-conversation
// submission omits "preset" on the wire, creates a promptless Node session whose actual system prompt
// omits legacy task-preset boilerplate, finishes plain Q&A in idle (not pending_review), while
// explicit legacy preset="review" retains its preset and read-only enforcement.
func TestBUG12NewConversationOmitsPresetEndToEnd(t *testing.T) {
	tempRoot := makeNonCTempDir(t, "go-bug12")
	token := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	reportFile := filepath.Join(tempRoot, "prompts.json")

	script := `
import fs from "node:fs";
import path from "node:path";
import { pathToFileURL } from "node:url";
process.env.FUSION_DATA_ROOT = process.argv[2];
process.env.FUSION_VERBOSE = "0";
const token = process.argv[3];
const reportFile = process.argv[4];
const load = (rel) => import(pathToFileURL(path.join(process.cwd(), rel)).href);
const { startServer } = await load("src/api/server.js");
const { ArtifactManager, DELIVER_ACTION_AGENT } = await load("src/artifacts/index.js");
const { ModelGateway } = await load("src/kernel/model/gateway.js");
const { closeKernelStores } = await load("src/harness/kernel_backend.js");

const calls = [];
const adapter = {
  async *stream(req) {
    calls.push({
      system: String(req.system || ""),
      tools: (req.tools || []).map((t) => t.name),
    });
    fs.writeFileSync(reportFile, JSON.stringify({ calls }), "utf8");
    yield { type: "text_delta", delta: "HTTP 200 表示请求已成功处理。" };
    yield { type: "finish", message: { role: "assistant", content: [{ type: "text", text: "HTTP 200 表示请求已成功处理。" }], stopReason: "stop", usage: { input: 10, output: 12, total: 22, cost: 0 } } };
  },
};
const model = { id: "fake-m", provider: "fake", contextWindow: 128000, maxTokens: 4096, reasoning: false };
const engine = {
  provider: "fake", defaultModelId: model.id, defaultModel: model, models: [model],
  modelGateway: new ModelGateway({ adapter, defaultModelId: model.id }),
  getModel: (id) => (id === model.id ? model : null),
  gatewayStatus: { ok: true, error: null },
};
const srv = await startServer({ host: "127.0.0.1", port: 0, desktop: { token }, engine, skipGateway: true });
process.stdout.write("BOOT_JSON:" + JSON.stringify({ url: srv.url }) + "\n");
process.stdin.resume();
process.stdin.on("end", async () => {
  await srv.close();
  closeKernelStores();
  process.exit(0);
});
`
	h := startNodeHarness(t, tempRoot, script, token, reportFile)

	upstream, err := url.Parse(h.URL)
	if err != nil {
		t.Fatal(err)
	}
	rp := httputil.NewSingleHostReverseProxy(upstream)
	rp.FlushInterval = -1
	origDir := rp.Director
	rp.Director = func(req *http.Request) {
		origDir(req)
		req.Host = upstream.Host
	}
	var (
		mu             sync.Mutex
		createBodies   []string
		presetsFetched atomic.Int32
	)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/api/presets" {
			presetsFetched.Add(1)
		}
		if r.Method == http.MethodPost && r.URL.Path == "/api/sessions" {
			raw, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(strings.NewReader(string(raw)))
			mu.Lock()
			createBodies = append(createBodies, string(raw))
			mu.Unlock()
		}
		rp.ServeHTTP(w, r)
	}))
	defer proxy.Close()

	post := &serialPost{}
	defEffort := views.EffortDefault
	c := New(Options{
		DataRoot: tempRoot,
		Launch: func(ctx context.Context) (*Service, error) {
			return &Service{BaseURL: proxy.URL, Token: token, Done: make(chan struct{})}, nil
		},
		Post:            post.post,
		InitialEffort:   &defEffort,
		HealthInterval:  10 * time.Second,
		RefreshDebounce: 20 * time.Millisecond,
		RequestTimeout:  5 * time.Second,
	})
	defer c.Close()
	c.Start()
	waitFor(t, "进入工作台并拉取完 presets", func() bool {
		return c.Phase() == PhaseWorkbench && presetsFetched.Load() >= 1 && len(c.Model().Presets.Peek()) > 0
	})

	// Default model MUST keep NewTaskPreset == "" even after SetPresets receives default_preset="collaborate"!
	if got := c.Model().NewTaskPreset.Peek(); got != "" {
		t.Fatalf("默认新对话不应自动回填旧预设，实际 NewTaskPreset=%q", got)
	}

	// 1) Default new conversation -> wire JSON omits "preset", Node sets promptless=true, ends idle.
	c.Actions().OnCreateTask(views.NewTaskSubmit{
		Prompt: "什么是 HTTP 200？",
		Preset: c.Model().NewTaskPreset.Peek(),
		Effort: views.EffortDefault,
	})
	waitFor(t, "新对话回合完成并回到 idle", func() bool {
		d := c.Model().Current()
		if d == nil || d.State != views.StateIdle {
			return false
		}
		raw, err := os.ReadFile(reportFile)
		return err == nil && strings.Contains(string(raw), `"calls":[{`)
	})

	mu.Lock()
	if len(createBodies) < 1 {
		mu.Unlock()
		t.Fatal("未捕获到 POST /api/sessions 请求")
	}
	firstWire := createBodies[0]
	mu.Unlock()
	if strings.Contains(firstWire, `"preset"`) {
		t.Fatalf("默认新对话请求体必须省略 preset 字段，实际: %s", firstWire)
	}

	// Inspect created session directly from real Node API.
	cli, err := client.New(h.URL, token)
	if err != nil {
		t.Fatal(err)
	}
	sid1 := c.Model().Selected.Peek()
	sess1, err := cli.Session(context.Background(), sid1)
	if err != nil {
		t.Fatal(err)
	}
	if sess1.State != "idle" {
		t.Fatalf("普通问答结束后应为 idle（不得进入 pending_review），实际 state=%q", sess1.State)
	}
	var settings1 map[string]any
	_ = json.Unmarshal(sess1.Settings, &settings1)
	if settings1["promptless"] != true {
		t.Fatalf("默认新对话应以无预设模式创建（settings.promptless=true），实际 settings=%v", settings1)
	}

	rawReport, err := os.ReadFile(reportFile)
	if err != nil {
		t.Fatal(err)
	}
	var rep struct {
		Calls []struct {
			System string   `json:"system"`
			Tools  []string `json:"tools"`
		} `json:"calls"`
	}
	if err := json.Unmarshal(rawReport, &rep); err != nil || len(rep.Calls) < 1 {
		t.Fatalf("读取模型调用报告失败: %v (%s)", err, string(rawReport))
	}
	sys1 := rep.Calls[0].System
	if strings.Contains(sys1, "协作完成任务") || strings.Contains(sys1, "协作产出") {
		t.Fatalf("无预设新对话的 system prompt 不应包含旧 collaborate 任务预设文案: %s", sys1)
	}

	// 2) Legacy explicit preset="review" retains preset and read-only enforcement.
	c.Actions().OnNewTask()
	waitFor(t, "切回新对话", func() bool { return c.Model().Selected.Peek() == "" })
	c.Actions().OnCreateTask(views.NewTaskSubmit{
		Prompt: "审查这段配置",
		Preset: "review",
		Effort: views.EffortDefault,
	})
	waitFor(t, "显式旧预设 review 会话完成", func() bool {
		raw, err := os.ReadFile(reportFile)
		if err != nil {
			return false
		}
		var r2 struct {
			Calls []struct {
				System string   `json:"system"`
				Tools  []string `json:"tools"`
			} `json:"calls"`
		}
		return json.Unmarshal(raw, &r2) == nil && len(r2.Calls) >= 2 && c.Model().Current() != nil && c.Model().Current().State == views.StateIdle
	})
	sid2 := c.Model().Selected.Peek()
	sess2, err := cli.Session(context.Background(), sid2)
	if err != nil {
		t.Fatal(err)
	}
	if sess2.Preset != "review" {
		t.Fatalf("显式传 preset=review 应保留旧预设兼容，实际 preset=%q", sess2.Preset)
	}
	rawReport2, _ := os.ReadFile(reportFile)
	_ = json.Unmarshal(rawReport2, &rep)
	for _, toolName := range rep.Calls[1].Tools {
		if toolName == "write" || toolName == "edit" || toolName == "bash" {
			t.Fatalf("旧预设 review 应继续保持只读工具集，却出现 %q: %v", toolName, rep.Calls[1].Tools)
		}
	}
}
