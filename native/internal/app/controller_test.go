package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"agentfusion/native/internal/client"
	"agentfusion/native/internal/state"
	"agentfusion/native/internal/views"
)

/* ------------------------------------------------------------- fake service */

type fakeReq struct {
	Method string
	Path   string
	Body   string
}

// fake is an httptest fake of the loopback service: it checks the bearer
// token, answers health / sessions / session / approvals / projects / SSE and
// records every write request body.
type fake struct {
	token string
	srv   *httptest.Server

	mu             sync.Mutex
	reqs           []fakeReq
	healthJSON     string
	sessionsJSON   string
	sessionJSON    string
	approvalsJSON  string
	contextJSON    string
	healthFail     bool
	sendConflict   bool
	decideConflict bool
	badSessionList bool
	// projectRows 是 GET /api/projects 的项目对象（原始 JSON 片段）；POST /api/projects
	// 会把新项目幂等并入（模拟服务端持久化），随后的 GET 能看到它。
	projectRows     []string
	projectActiveID string
	// POST /api/projects 的可配置应答（添加项目用）：status 0 视为 201。
	projectCreateJSON   string
	projectCreateStatus int
	// settings/models 是启动拉取（reloadAll）与新对话模型下拉用的固定应答；
	// PUT /api/settings 会把请求里的 model 并回 GET。
	settingsJSON    string
	modelsJSON      string
	failSettingsPUT string

	frames     chan string
	sseStarted chan struct{}
}

func newFake(t *testing.T) *fake {
	t.Helper()
	f := &fake{
		token: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		healthJSON: `{"status":"ok","version":"0.4.0","model":"gpt-x","data_root":"D:\\AgentFusion",` +
			`"gateway":{"ok":true,"url":"https://gw","models":3,"error":null},"sessions":1}`,
		sessionsJSON: `{"sessions":[{"session_id":"s1","id":"s1","title":"整理交付清单","state":"running",` +
			`"busy":true,"active":"turn-7","project_id":"p1","preset":"document","preset_label":"文档交付",` +
			`"model":"gpt-x","updated_at":"2026-12-29T10:24:00.000Z",` +
			`"message_count":2,"last_preview":"开始"}],"active_project_id":"p1"}`,
		sessionJSON: `{"session_id":"s1","id":"s1","title":"整理交付清单","preset":"document",` +
			`"preset_label":"文档交付","project_id":"p1","state":"running","busy":true,"active":"turn-7",` +
			`"model":"gpt-x","updated_at":"2026-12-29T10:24:00.000Z",` +
			`"messages":[` +
			`{"seq":1,"speaker":"user","kind":"user","content":"把验收记录整理成发布清单。","ts":"2026-12-29T10:20:00.000Z"},` +
			`{"seq":2,"speaker":"assistant","kind":"assistant","content":"已完成。","ts":"2026-12-29T10:24:00.000Z",` +
			`"meta":{"turn_id":"turn-6","model":"gpt-x","ms":1200,"timeline":[` +
			`{"type":"tool","tool_call_id":"call-1","name":"write_file","args_preview":"docs/release.md","ok":true,"ms":420},` +
			`{"type":"text","text":"已完成。"}]}}],` +
			`"files":[{"file_id":"f1","path":"inputs/1-notes.md","name":"notes.md","tags":["input"]},` +
			`{"file_id":"f2","path":"docs/release.md","name":"release.md","tags":[]}]}`,
		approvalsJSON: `{"approvals":[{"id":"ap-1","tool":"write_file","session_id":"s1","bot_id":"main",` +
			`"status":"pending","reason":"将写入 docs/release.md","expires_at":"2026-12-29T10:30:00.000Z",` +
			`"input":{"path":"docs/release.md"}}],"mode":"ask"}`,
		projectRows:     []string{`{"id":"p1","name":"产品研发","root_path":"D:\\work\\af","active":true}`},
		projectActiveID: "p1",
		settingsJSON: `{"provider":"openai","gateway_url":"https://gw","model":"gpt-x",` +
			`"api_key_configured":true,"credential_persistence":"os","version":"0.4.1"}`,
		modelsJSON: `{"object":"list","data":[{"id":"gpt-x","name":"GPT X","source":"catalog"},` +
			`{"id":"gpt-y","name":"GPT Y","source":"catalog"}],"current_model":"gpt-x","gateway_ok":true}`,
		contextJSON: `{"session_id":"s1","source":"live","members":[{"bot_id":"main","context_window_tokens":128000,"input_tokens":30720,"output_tokens":900,"compactions":1},{"bot_id":"run-1","input_tokens":1000,"output_tokens":200}]}`,
		frames:      make(chan string, 8),
		sseStarted:  make(chan struct{}, 1),
	}
	f.srv = httptest.NewServer(f)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+f.token {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
		return
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	path := r.URL.Path

	if path == "/api/events" {
		f.serveEvents(w, r)
		return
	}

	f.mu.Lock()
	f.reqs = append(f.reqs, fakeReq{Method: r.Method, Path: path, Body: string(body)})
	healthFail, healthJSON := f.healthFail, f.healthJSON
	sessionsJSON, sessionJSON := f.sessionsJSON, f.sessionJSON
	approvalsJSON, contextJSON := f.approvalsJSON, f.contextJSON
	projectRows := append([]string(nil), f.projectRows...)
	projectActiveID, projectCreateJSON, projectCreateStatus := f.projectActiveID, f.projectCreateJSON, f.projectCreateStatus
	settingsJSON, modelsJSON, failSettingsPUT := f.settingsJSON, f.modelsJSON, f.failSettingsPUT
	sendConflict, decideConflict, badList := f.sendConflict, f.decideConflict, f.badSessionList
	f.mu.Unlock()

	write := func(status int, payload string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(payload))
	}
	switch {
	case path == "/api/health":
		if healthFail {
			write(http.StatusServiceUnavailable, `{"error":"down"}`)
			return
		}
		write(http.StatusOK, healthJSON)
	case strings.HasSuffix(path, "/context"):
		write(http.StatusOK, contextJSON)
	case strings.HasSuffix(path, "/steer"):
		if sendConflict {
			write(http.StatusConflict, `{"error":"回合已结束"}`)
			return
		}
		write(http.StatusAccepted, `{"queued":true,"turn_id":"turn-7"}`)
	case strings.HasSuffix(path, "/messages"):
		if sendConflict {
			write(http.StatusConflict, `{"error":"任务正在执行，请等当前回合结束"}`)
			return
		}
		write(http.StatusAccepted, `{"status":"accepted","session_id":"s1"}`)
	case strings.HasSuffix(path, "/answer"):
		write(http.StatusOK, `{"ok":true}`)
	case strings.HasSuffix(path, "/abort"):
		write(http.StatusOK, `{"ok":true,"session_id":"s1","aborted":true}`)
	case strings.HasSuffix(path, "/accept"):
		write(http.StatusOK, sessionJSON)
	case strings.HasPrefix(path, "/api/approvals") && r.Method == http.MethodGet:
		write(http.StatusOK, approvalsJSON)
	case strings.HasPrefix(path, "/api/approvals") && r.Method == http.MethodPost:
		if decideConflict {
			write(http.StatusConflict, `{"ok":false,"error":"already_resolved"}`)
			return
		}
		write(http.StatusOK, `{"ok":true,"approval":{"id":"ap-1","status":"approved"}}`)
	case path == "/api/settings" && r.Method == http.MethodGet:
		write(http.StatusOK, settingsJSON)
	case path == "/api/settings" && r.Method == http.MethodPut:
		// 模拟服务端：PUT {model} 并回响应，GET 随后能读到新默认。
		if failSettingsPUT != "" {
			write(http.StatusBadRequest, `{"error":"`+failSettingsPUT+`"}`)
			return
		}
		var payload struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(body, &payload)
		st := map[string]any{}
		_ = json.Unmarshal([]byte(settingsJSON), &st)
		if payload.Model != "" {
			st["model"] = payload.Model
		}
		out, err := json.Marshal(st)
		if err != nil {
			write(http.StatusInternalServerError, `{"error":"encode"}`)
			return
		}
		write(http.StatusOK, string(out))
	case path == "/api/models" && r.Method == http.MethodGet:
		write(http.StatusOK, modelsJSON)
	case path == "/api/projects" && r.Method == http.MethodPost:
		// 模拟服务端：默认 201 新建；同一 root_path 已注册时调用方配置 200+existed。
		// 项目幂等并入列表（不重复、按 id 替换），随后的 GET /api/projects 可见。
		status := projectCreateStatus
		if status == 0 {
			status = http.StatusCreated
		}
		payload := projectCreateJSON
		if payload == "" {
			payload = `{"project":{"id":"p9","name":"新项目","root_path":"D:\\work\\new","active":true},"active_project_id":"p9"}`
		}
		if status == http.StatusOK || status == http.StatusCreated {
			var created struct {
				Project struct {
					ID       string `json:"id"`
					Name     string `json:"name"`
					RootPath string `json:"root_path"`
				} `json:"project"`
				ActiveProjectID string `json:"active_project_id"`
			}
			if json.Unmarshal([]byte(payload), &created) == nil && created.Project.ID != "" {
				row := `{"id":"` + created.Project.ID + `","name":"` + created.Project.Name +
					`","root_path":"` + created.Project.RootPath + `","active":true}`
				f.mu.Lock()
				replaced := false
				for i, existing := range f.projectRows {
					if strings.Contains(existing, `"id":"`+created.Project.ID+`"`) {
						f.projectRows[i] = row
						replaced = true
						break
					}
				}
				if !replaced {
					f.projectRows = append(f.projectRows, row)
				}
				f.projectActiveID = created.ActiveProjectID
				f.mu.Unlock()
			}
		}
		write(status, payload)
	case path == "/api/projects":
		active := projectActiveID
		if active == "" {
			active = "null"
		}
		write(http.StatusOK, `{"projects":[`+strings.Join(projectRows, ",")+`],"active_project_id":"`+active+`"}`)
	case path == "/api/sessions" && r.Method == http.MethodGet:
		if badList {
			write(http.StatusOK, `这不是 JSON`)
			return
		}
		write(http.StatusOK, sessionsJSON)
	case path == "/api/sessions" && r.Method == http.MethodPost:
		write(http.StatusCreated, `{"session_id":"s2","id":"s2","title":"新任务","preset":"collaborate",`+
			`"preset_label":"协作执行","state":"queued","updated_at":"2026-12-29T11:00:00.000Z","messages":[]}`)
	case strings.HasPrefix(path, "/api/sessions/"):
		write(http.StatusOK, sessionJSON)
	default:
		write(http.StatusNotFound, `{"error":"not found"}`)
	}
}

func (f *fake) serveEvents(w http.ResponseWriter, r *http.Request) {
	header := w.Header()
	header.Set("Content-Type", "text/event-stream")
	header.Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("id: 1\n\n")) // cursor-only frame after connect
	flush(w)
	select {
	case f.sseStarted <- struct{}{}:
	default:
	}
	for {
		select {
		case <-r.Context().Done():
			return
		case frame, ok := <-f.frames:
			if !ok {
				return
			}
			_, _ = w.Write([]byte(frame))
			flush(w)
		}
	}
}

func flush(w http.ResponseWriter) {
	if fl, ok := w.(http.Flusher); ok {
		fl.Flush()
	}
}

func (f *fake) set(fn func(*fake)) {
	f.mu.Lock()
	fn(f)
	f.mu.Unlock()
}

func (f *fake) requests() []fakeReq {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeReq(nil), f.reqs...)
}

func (f *fake) requestsWith(pathSuffix, method string) []fakeReq {
	var out []fakeReq
	for _, r := range f.requests() {
		if r.Method == method && strings.HasSuffix(r.Path, pathSuffix) {
			out = append(out, r)
		}
	}
	return out
}

/* ----------------------------------------------------------------- launcher */

type fakeLauncher struct {
	mu       sync.Mutex
	launches int
	fail     error
	stopped  int
	exit     func()
}

func (l *fakeLauncher) launch(context.Context) (*Service, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.launches++
	if l.fail != nil {
		err := l.fail
		l.fail = nil // 重试默认成功
		return nil, err
	}
	done := make(chan struct{})
	var once sync.Once
	exit := func() { once.Do(func() { close(done) }) }
	l.exit = exit
	return &Service{
		BaseURL:  "http://127.0.0.1:1",
		Token:    "fake-token",
		Done:     done,
		Stderr:   func() string { return "stderr tail: boom" },
		Shutdown: func() error { l.markStopped(); exit(); return nil },
		Kill:     func() error { l.markStopped(); exit(); return nil },
	}, nil
}

func (l *fakeLauncher) markStopped() {
	l.mu.Lock()
	l.stopped++
	l.mu.Unlock()
}

func (l *fakeLauncher) counts() (launches, stopped int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.launches, l.stopped
}

func (l *fakeLauncher) crash() {
	l.mu.Lock()
	exit := l.exit
	l.mu.Unlock()
	if exit != nil {
		exit()
	}
}

// serialPost emulates the main thread: only one callback runs at a time.
type serialPost struct{ mu sync.Mutex }

func (p *serialPost) post(fn func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	fn()
}

func newController(t *testing.T, f *fake, l *fakeLauncher) *Controller {
	t.Helper()
	post := &serialPost{}
	c := New(Options{
		DataRoot: `D:\AgentFusion`,
		Launch:   l.launch,
		NewAPI: func(baseURL, token string) (API, error) {
			return client.New(f.srv.URL, f.token)
		},
		Post:            post.post,
		HealthInterval:  40 * time.Millisecond,
		OfflineAfter:    150 * time.Millisecond,
		RefreshDebounce: 5 * time.Millisecond,
		RequestTimeout:  2 * time.Second,
	})
	t.Cleanup(c.Close)
	return c
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("等待超时：%s", what)
}

/* -------------------------------------------------------------------- tests */

func TestStartupLoadsAndMaps(t *testing.T) {
	f := newFake(t)
	l := &fakeLauncher{}
	c := newController(t, f, l)
	c.Start()

	waitFor(t, "进入工作台阶段", func() bool { return c.Phase() == PhaseWorkbench })

	row := func() []views.SessionSummary { return c.Model().Sessions.Peek() }
	waitFor(t, "会话列表加载", func() bool { return len(row()) == 1 })
	got := row()[0]
	if got.Title != "整理交付清单" || got.State != views.StateRunning || got.Approvals != 1 {
		t.Fatalf("会话行 = %+v", got)
	}
	if got.ProjectName != "产品研发" || got.Mode != "文档交付" || got.Model != "gpt-x" {
		t.Fatalf("会话行的项目/方式/模型 = %+v", got)
	}
	if !c.Model().ModelReady.Peek() {
		t.Fatal("gateway.ok + 有模型时 ModelReady 应为真")
	}
	if c.Model().Conn.Peek() != views.ConnOnline {
		t.Fatalf("连接状态 = %v", c.Model().Conn.Peek())
	}
	if ps := c.Model().Projects.Peek(); len(ps) != 1 || ps[0].Name != "产品研发" {
		t.Fatalf("项目 = %+v", ps)
	}

	// 选中会话：模型切换后拉最新快照。
	c.Model().SelectSession("s1")
	c.Actions().OnSelectSession("s1")
	waitFor(t, "当前会话快照", func() bool { return c.Model().Current() != nil })

	d := c.Model().Current()
	if d.Title != "整理交付清单" || d.State != views.StateRunning || d.Mode != "文档交付" {
		t.Fatalf("会话详情 = %+v", d)
	}
	if len(d.Blocks) != 3 {
		t.Fatalf("消息块数量 = %d: %+v", len(d.Blocks), d.Blocks)
	}
	if !d.Blocks[0].User || d.Blocks[1].Kind != views.KindTool || d.Blocks[1].Title != "write_file" {
		t.Fatalf("消息块 = %+v", d.Blocks)
	}
	if len(d.Inputs) != 1 || len(d.Deliverables) != 1 {
		t.Fatalf("文件分组 = %d/%d", len(d.Inputs), len(d.Deliverables))
	}
	if !d.Usage.HasData || d.Usage.Limit != 128000 || d.Usage.Used != 30720 || !d.Usage.Compacted {
		t.Fatalf("上下文用量 = %+v", d.Usage)
	}
	if len(d.Approvals) != 1 || d.Approvals[0].ID != "ap-1" || d.Approvals[0].Target != "docs/release.md" {
		t.Fatalf("待审批 = %+v", d.Approvals)
	}
	if len(c.Model().Sessions.Peek()) != 1 {
		t.Fatal("会话列表被清空")
	}
}

func TestStreamIncrementThenFinalMessageReplaces(t *testing.T) {
	f := newFake(t)
	l := &fakeLauncher{}
	c := newController(t, f, l)
	c.Start()
	waitFor(t, "进入工作台", func() bool { return c.Phase() == PhaseWorkbench })
	<-f.sseStarted

	c.Model().SelectSession("s1")
	c.Actions().OnSelectSession("s1")
	waitFor(t, "当前会话快照", func() bool { return c.Model().Current() != nil })

	// 临时增量（无 id）：流式正文出现。
	f.frames <- "data: " + `{"topic":"session.s1.turn_event","sender":"harness","payload":{"type":"stream","kind":"text","delta":"我先核对","turn_id":"turn-7"}}` + "\n\n"
	waitFor(t, "流式正文第一段", func() bool { return c.Model().Live.Peek().Text == "我先核对" })

	f.frames <- "data: " + `{"topic":"session.s1.turn_event","sender":"harness","payload":{"type":"stream","kind":"text","delta":"两份资料","turn_id":"turn-7"}}` + "\n\n"
	waitFor(t, "流式正文追加", func() bool { return c.Model().Live.Peek().Text == "我先核对两份资料" })

	// 封口 + 最终消息：持久消息替换实时占位，不重复追加。
	f.frames <- "data: " + `{"topic":"session.s1.turn_event","sender":"harness","payload":{"type":"text_segment","text":"我先核对两份资料。","turn_id":"turn-7"}}` + "\n\n"
	waitFor(t, "文本封口", func() bool {
		for _, b := range c.Model().Current().Blocks {
			if b.Kind == views.KindText && b.Body == "我先核对两份资料。" && b.Status == views.StatusDone {
				return true
			}
		}
		return false
	})

	f.frames <- "id: 7\ndata: " + `{"topic":"session.s1.message","sender":"server","payload":{"message":{"seq":3,"speaker":"assistant","kind":"assistant","content":"我先核对两份资料。","ts":"2026-12-29T10:30:00.000Z","meta":{"turn_id":"turn-7","timeline":[{"type":"text","text":"我先核对两份资料。"}]}}}}` + "\n\n"
	f.frames <- "id: 8\ndata: " + `{"topic":"session.s1.turn_completed","sender":"server","payload":{"turn_id":"turn-7","state":"ready"}}` + "\n\n"

	waitFor(t, "最终消息替换实时占位", func() bool {
		d := c.Model().Current()
		if d == nil {
			return false
		}
		texts := 0
		for _, b := range d.Blocks {
			if b.Kind == views.KindText && strings.Contains(b.Body, "我先核对两份资料。") {
				texts++
			}
		}
		return texts == 1 && d.State == views.StateReady
	})

	// 之后到达的临时增量不能再改写已结束的回合。
	f.frames <- "data: " + `{"topic":"session.s1.turn_event","sender":"harness","payload":{"type":"stream","kind":"text","delta":"迟到","turn_id":"turn-7"}}` + "\n\n"
	time.Sleep(80 * time.Millisecond)
	for _, b := range c.Model().Current().Blocks {
		if strings.Contains(b.Body, "迟到") {
			t.Fatalf("已结束的回合接受了迟到增量: %+v", b)
		}
	}
	if strings.Contains(c.Model().Live.Peek().Text, "迟到") {
		t.Fatalf("迟到增量进了流式正文: %q", c.Model().Live.Peek().Text)
	}
}

func TestSubmitCreatesSessionAndClearsDraft(t *testing.T) {
	f := newFake(t)
	l := &fakeLauncher{}
	c := newController(t, f, l)
	c.Start()
	waitFor(t, "进入工作台", func() bool { return c.Phase() == PhaseWorkbench })

	c.Model().SetDraft("整理新版交付清单")
	c.Model().SetEffort(views.EffortHigh)
	c.Actions().OnSubmit("整理新版交付清单", "")

	waitFor(t, "创建会话请求", func() bool {
		return len(f.requestsWith("/api/sessions", http.MethodPost)) == 1
	})
	req := f.requestsWith("/api/sessions", http.MethodPost)[0]
	var sent map[string]any
	if err := json.Unmarshal([]byte(req.Body), &sent); err != nil {
		t.Fatalf("请求体: %v", err)
	}
	if sent["prompt"] != "整理新版交付清单" || sent["thinking_level"] != "high" {
		t.Fatalf("请求体 = %v", sent)
	}
	if id, _ := sent["request_id"].(string); len(id) != 32 || strings.ToLower(id) != id {
		t.Fatalf("request_id 不是 32 位小写 hex: %v", sent["request_id"])
	}
	if _, ok := sent["preset"]; ok {
		t.Fatalf("没指定 preset 时应该省略: %v", sent)
	}

	waitFor(t, "选中新会话并清空草稿", func() bool {
		return c.Model().Selected.Peek() == "s2" && c.Model().Draft.Peek() == ""
	})
	if c.Model().Drafts.Get(views.NewTaskKey) != "" {
		t.Fatal("新任务草稿没有清掉")
	}
}

func TestSubmitConflictKeepsDraft(t *testing.T) {
	f := newFake(t)
	f.set(func(f *fake) {
		f.sendConflict = true
		// 服务端已结束回合（非运行中），提交才会走到 409 分支；运行中的拦截在别处测。
		f.sessionJSON = `{"session_id":"s1","id":"s1","title":"整理交付清单","preset":"document",` +
			`"preset_label":"文档交付","project_id":"p1","state":"ready","active":null,"model":"gpt-x",` +
			`"updated_at":"2026-12-29T10:24:00.000Z","messages":[` +
			`{"seq":1,"speaker":"user","kind":"user","content":"把验收记录整理成发布清单。","ts":"2026-12-29T10:20:00.000Z"}]}`
	})
	l := &fakeLauncher{}
	c := newController(t, f, l)
	c.Start()
	waitFor(t, "进入工作台", func() bool { return c.Phase() == PhaseWorkbench })

	c.Model().SelectSession("s1")
	c.Actions().OnSelectSession("s1")
	waitFor(t, "当前会话快照", func() bool { return c.Model().Current() != nil })
	before := len(f.requestsWith("/api/sessions/s1", http.MethodGet))

	c.Model().SetDraft("再补一句")
	md := strings.Repeat("原文", 3000)
	c.Model().Markdown.Set(md)
	c.Actions().OnSubmit("再补一句", md)

	waitFor(t, "发送请求", func() bool { return len(f.requestsWith("/messages", http.MethodPost)) == 1 })
	waitFor(t, "409 后刷新快照", func() bool {
		return len(f.requestsWith("/api/sessions/s1", http.MethodGet)) > before
	})
	if got := c.Model().Draft.Peek(); got != "再补一句" {
		t.Fatalf("409 后应保留草稿，得到 %q", got)
	}
	req := f.requestsWith("/messages", http.MethodPost)[0]
	if c.Model().Markdown.Peek() != md || !strings.Contains(req.Body, `"markdown_input":"`+md+`"`) {
		t.Fatal("追问应携带长文本，冲突后保留原文")
	}
	if !strings.Contains(req.Body, `"content":"再补一句"`) {
		t.Fatalf("发送请求体 = %s", req.Body)
	}
}

func TestAbortUsesSnapshotTurn(t *testing.T) {
	f := newFake(t)
	l := &fakeLauncher{}
	c := newController(t, f, l)
	c.Start()
	waitFor(t, "进入工作台", func() bool { return c.Phase() == PhaseWorkbench })

	c.Model().SelectSession("s1")
	c.Actions().OnSelectSession("s1")
	waitFor(t, "当前会话快照", func() bool { return c.Model().Current() != nil })

	// run 里 active 是 turn-7；state 的 ActiveTurns 为空，靠快照里的 active 取值。
	c.Actions().OnStop()
	waitFor(t, "abort 请求", func() bool { return len(f.requestsWith("/abort", http.MethodPost)) == 1 })
	if body := f.requestsWith("/abort", http.MethodPost)[0].Body; !strings.Contains(body, `"turn_id":"turn-7"`) {
		t.Fatalf("abort 必须带快照里的 turn_id: %s", body)
	}

	// 没有在跑的回合时不盲发空 ID：只刷新，不发 abort。
	f.set(func(f *fake) {
		f.sessionJSON = `{"session_id":"s1","id":"s1","title":"整理交付清单","state":"ready","active":null,"messages":[]}`
	})
	c.Model().SelectSession("")
	c.Model().SelectSession("s1")
	c.Actions().OnSelectSession("s1")
	waitFor(t, "刷新后的无水回合快照", func() bool {
		return c.Model().Current() != nil && c.Model().Current().State == views.StateReady
	})
	before := len(f.requestsWith("/abort", http.MethodPost))
	c.Actions().OnStop()
	waitFor(t, "再刷新一次", func() bool {
		return len(f.requestsWith("/api/sessions/s1", http.MethodGet)) > 3
	})
	if got := len(f.requestsWith("/abort", http.MethodPost)); got != before {
		t.Fatalf("没有回合时不该发 abort，发了 %d 次", got-before)
	}
}

func TestApprovalMapsDecisionAndScope(t *testing.T) {
	f := newFake(t)
	l := &fakeLauncher{}
	c := newController(t, f, l)
	c.Start()
	waitFor(t, "进入工作台", func() bool { return c.Phase() == PhaseWorkbench })

	c.Actions().OnApproval("ap-1", views.DecideApproveSession)
	waitFor(t, "审批请求", func() bool { return len(f.requestsWith("/api/approvals/ap-1", http.MethodPost)) == 1 })
	var sent map[string]any
	_ = json.Unmarshal([]byte(f.requestsWith("/api/approvals/ap-1", http.MethodPost)[0].Body), &sent)
	if sent["decision"] != "allow" || sent["scope"] != "session" || sent["by"] != "user" {
		t.Fatalf("裁决请求体 = %v", sent)
	}
	// 同一个请求 ID 不重复发送。
	c.Actions().OnApproval("ap-1", views.DecideApproveOnce)
	time.Sleep(60 * time.Millisecond)
	if got := len(f.requestsWith("/api/approvals/ap-1", http.MethodPost)); got != 1 {
		t.Fatalf("同一审批 id 被重复裁决：%d 次", got)
	}
}

func TestApprovalMapsDenyAndNeverReplaysFailure(t *testing.T) {
	f := newFake(t)
	f.set(func(f *fake) { f.decideConflict = true })
	l := &fakeLauncher{}
	c := newController(t, f, l)
	c.Start()
	waitFor(t, "进入工作台", func() bool { return c.Phase() == PhaseWorkbench })

	c.Actions().OnApproval("ap-9", views.DecideDeny)
	waitFor(t, "审批请求", func() bool { return len(f.requestsWith("/api/approvals/ap-9", http.MethodPost)) == 1 })
	var sent map[string]any
	_ = json.Unmarshal([]byte(f.requestsWith("/api/approvals/ap-9", http.MethodPost)[0].Body), &sent)
	if sent["decision"] != "deny" || sent["scope"] != "once" {
		t.Fatalf("拒绝的请求体 = %v", sent)
	}
	// 409 之后不重放授权。
	c.Actions().OnApproval("ap-9", views.DecideApproveOnce)
	c.Actions().OnApproval("ap-9", views.DecideApproveOnce)
	time.Sleep(60 * time.Millisecond)
	if got := len(f.requestsWith("/api/approvals/ap-9", http.MethodPost)); got != 1 {
		t.Fatalf("失败的裁决被重放：%d 次", got)
	}
}

func TestAcceptRefreshes(t *testing.T) {
	f := newFake(t)
	l := &fakeLauncher{}
	c := newController(t, f, l)
	c.Start()
	waitFor(t, "进入工作台", func() bool { return c.Phase() == PhaseWorkbench })
	c.Model().SelectSession("s1")
	c.Actions().OnSelectSession("s1")
	waitFor(t, "当前会话快照", func() bool { return c.Model().Current() != nil })

	c.Actions().OnAccept()
	waitFor(t, "accept 请求", func() bool { return len(f.requestsWith("/accept", http.MethodPost)) == 1 })
	if got := f.requestsWith("/accept", http.MethodPost)[0].Path; got != "/api/sessions/s1/accept" {
		t.Fatalf("accept 路径 = %s", got)
	}
}

func TestDisconnectDegradesThenOfflineThenRecovers(t *testing.T) {
	f := newFake(t)
	l := &fakeLauncher{}
	c := newController(t, f, l)
	c.Start()
	waitFor(t, "进入工作台", func() bool { return c.Phase() == PhaseWorkbench })
	c.Model().SelectSession("s1")
	c.Model().SetDraft("草稿不能丢")
	c.Actions().OnSelectSession("s1")
	waitFor(t, "当前会话快照", func() bool { return c.Model().Current() != nil })

	f.set(func(f *fake) { f.healthFail = true })
	waitFor(t, "降到重连中", func() bool { return c.Model().Conn.Peek() == views.ConnDegraded })

	// 断线期间草稿与已有历史保留。
	if c.Model().Draft.Peek() == "" || c.Model().Current() == nil {
		t.Fatal("断线时草稿或历史被清掉")
	}
	waitFor(t, "长离线变为断开", func() bool { return c.Model().Conn.Peek() == views.ConnOffline })

	before := len(f.requestsWith("/api/sessions", http.MethodGet))
	f.set(func(f *fake) { f.healthFail = false })
	waitFor(t, "恢复到已连接", func() bool { return c.Model().Conn.Peek() == views.ConnOnline })
	waitFor(t, "恢复后全量重拉", func() bool {
		return len(f.requestsWith("/api/sessions", http.MethodGet)) > before
	})
}

func TestServiceExitOfflineAndRefreshRelaunches(t *testing.T) {
	f := newFake(t)
	l := &fakeLauncher{}
	c := newController(t, f, l)
	c.Start()
	waitFor(t, "进入工作台", func() bool { return c.Phase() == PhaseWorkbench })

	l.crash()
	waitFor(t, "服务退出后断开", func() bool { return c.Model().Conn.Peek() == views.ConnOffline })

	c.Actions().OnRefresh()
	waitFor(t, "重新 launch", func() bool {
		launches, _ := l.counts()
		return launches == 2
	})
	waitFor(t, "重连后回到已连接", func() bool {
		return c.Model().Conn.Peek() == views.ConnOnline && c.Phase() == PhaseWorkbench
	})
}

func TestLaunchFailureShowsErrorPageAndRetrySucceeds(t *testing.T) {
	f := newFake(t)
	l := &fakeLauncher{fail: &LaunchError{Err: errors.New("子进程报告 fatal(bad_args)"), Tail: "stderr tail: bad_args"}}
	c := newController(t, f, l)
	c.Start()

	waitFor(t, "进入错误页", func() bool { return c.Phase() == PhaseError })
	fl := c.Failure()
	if !strings.Contains(fl.Detail, "bad_args") || fl.Stderr != "stderr tail: bad_args" {
		t.Fatalf("错误页内容 = %+v", fl)
	}
	if fl.DataRoot != `D:\AgentFusion` {
		t.Fatalf("错误页没有数据目录: %+v", fl)
	}

	c.Retry()
	waitFor(t, "重试后进入工作台", func() bool { return c.Phase() == PhaseWorkbench })
}

func TestInvalidResponsesDoNotCrash(t *testing.T) {
	// health 返回 200 但不是 JSON：启动失败进错误页，不崩。
	f := newFake(t)
	f.set(func(f *fake) { f.healthJSON = `<html>not json</html>` })
	l := &fakeLauncher{}
	c := newController(t, f, l)
	c.Start()
	waitFor(t, "进入错误页", func() bool { return c.Phase() == PhaseError })

	// 会话列表不是 JSON：仍然进工作台（可读历史不保证），不崩。
	f2 := newFake(t)
	f2.set(func(f *fake) { f.badSessionList = true })
	c2 := newController(t, f2, &fakeLauncher{})
	c2.Start()
	waitFor(t, "进入工作台", func() bool { return c2.Phase() == PhaseWorkbench })
	if len(c2.Model().Sessions.Peek()) != 0 {
		t.Fatal("坏响应不该造出会话行")
	}

	// SSE 里塞垃圾帧：不许崩，后续正常帧仍然处理。
	f2.set(func(f *fake) { f.badSessionList = false })
	<-f2.sseStarted
	f2.frames <- "data: not-json\n\n"
	f2.frames <- "data: " + `{"topic":"session.s1.updated","sender":"server","payload":{"session_id":"s1","title":"坏帧之后","state":"ready","updated_at":"2026-12-29T12:00:00.000Z"}}` + "\n\n"
	waitFor(t, "坏帧之后的正常帧仍被处理", func() bool {
		for _, s := range c2.Model().Sessions.Peek() {
			if s.Title == "坏帧之后" {
				return true
			}
		}
		return false
	})
}

func TestModelReadyNeedsGatewayAndModel(t *testing.T) {
	cases := []struct {
		name string
		json string
		want bool
	}{
		{"模型就绪", `{"model":"gpt-x","gateway":{"ok":true,"models":3}}`, true},
		{"网关不通", `{"model":"gpt-x","gateway":{"ok":false,"models":0}}`, false},
		{"没有模型目录", `{"model":"gpt-x","gateway":{"ok":true,"models":0}}`, false},
		{"还没选模型", `{"model":"","gateway":{"ok":true,"models":3}}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var h client.Health
			if err := json.Unmarshal([]byte(tc.json), &h); err != nil {
				t.Fatal(err)
			}
			if got := modelReady(&h); got != tc.want {
				t.Fatalf("modelReady = %v, want %v", got, tc.want)
			}
		})
	}

	f := newFake(t)
	f.set(func(f *fake) {
		f.healthJSON = `{"status":"ok","model":"","gateway":{"ok":true,"models":0}}`
	})
	c := newController(t, f, &fakeLauncher{})
	c.Start()
	waitFor(t, "进入工作台", func() bool { return c.Phase() == PhaseWorkbench })
	waitFor(t, "模型未就绪", func() bool { return !c.Model().ModelReady.Peek() })
}

func TestNewTaskClearsSelection(t *testing.T) {
	f := newFake(t)
	l := &fakeLauncher{}
	c := newController(t, f, l)
	c.Start()
	waitFor(t, "进入工作台", func() bool { return c.Phase() == PhaseWorkbench })
	c.Model().SelectSession("s1")
	c.Actions().OnSelectSession("s1")
	waitFor(t, "当前会话快照", func() bool { return c.Model().Current() != nil })

	c.Actions().OnNewTask()
	waitFor(t, "新任务空态", func() bool { return c.Model().Selected.Peek() == "" })
	if c.Model().Current() != nil {
		t.Fatal("新任务应切到空态")
	}
}

func TestApprovalWireMapping(t *testing.T) {
	cases := []struct {
		in       views.ApprovalDecision
		decision string
		scope    string
	}{
		{views.DecideApproveOnce, "allow", "once"},
		{views.DecideApproveSession, "allow", "session"},
		{views.DecideApproveAlways, "allow", "always"},
		{views.DecideDeny, "deny", "once"},
	}
	for _, tc := range cases {
		d, s := approvalWire(tc.in)
		if d != tc.decision || s != tc.scope {
			t.Fatalf("approvalWire(%v) = %s/%s", tc.in, d, s)
		}
	}
}

func TestTimeLabelAndTaskState(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.Local)
	if got := timeLabel("2026-12-29T10:24:00.000Z", now); got == "" {
		t.Fatal("同一天应有 HH:MM 标签")
	}
	if got := timeLabel("not-a-date", now); got != "" {
		t.Fatalf("非法时间应给空标签: %q", got)
	}
	if taskState("interrupted") != views.StateNeedsAttention || taskState("running") != views.StateRunning {
		t.Fatal("状态映射不对")
	}
	if taskState("idle") != views.StateIdle || taskState("nosuch") != views.StateStopped {
		t.Fatal("idle 应是中性的可继续输入，未知状态保守按已停止")
	}
	if state.NewDedupe(0) == nil {
		t.Fatal("dedupe")
	}
}

func refreshQuiet(c *Controller) func() bool {
	return func() bool {
		c.refreshMu.Lock()
		defer c.refreshMu.Unlock()
		return !c.dirty && !c.refreshing
	}
}

// TestRefreshSkipsSessionJustInstalled 回归：loadSession 刚把某会话的权威快照
// 装进内存、且之后没有任何代次/mark/列表行变化时，紧接着的防抖刷新不得重复
// 请求该会话；一旦会话又有新持久事件（mark 变化），刷新必须重新拉取。
func TestRefreshSkipsSessionJustInstalled(t *testing.T) {
	f := newFake(t)
	l := &fakeLauncher{}
	c := newController(t, f, l)
	c.Start()
	waitFor(t, "进入工作台", func() bool { return c.Phase() == PhaseWorkbench })
	<-f.sseStarted

	c.Model().SelectSession("s1")
	c.Actions().OnSelectSession("s1")
	waitFor(t, "当前会话快照安装", func() bool { return c.Model().Current() != nil })
	waitFor(t, "刷新停稳", refreshQuiet(c))

	sessionGets := func() int { return len(f.requestsWith("/api/sessions/s1", http.MethodGet)) }
	base := sessionGets()
	if base == 0 {
		t.Fatal("前置条件：选中会话应已通过 GET /api/sessions/s1 安装")
	}

	// 无新事件的后台刷新：跳过刚安装的会话，不重复请求。
	c.markDirty()
	waitFor(t, "后台刷新完成", refreshQuiet(c))
	if got := sessionGets(); got != base {
		t.Fatalf("刷新重复请求了刚安装的会话：%d → %d", base, got)
	}

	// 会话有新持久事件（mark 前进）后：刷新必须重新拉取该会话。
	f.frames <- "id: 20\ndata: " + `{"topic":"session.s1.updated","sender":"server","payload":{"session_id":"s1","title":"事件后","state":"running","busy":true,"updated_at":"2026-12-29T10:40:00.000Z"}}` + "\n\n"
	waitFor(t, "事件后的刷新重新拉取会话", func() bool { return sessionGets() > base })
	waitFor(t, "事件后状态进入视图", func() bool {
		for _, s := range c.Model().Sessions.Peek() {
			if s.ID == "s1" && s.State == views.StateRunning {
				return true
			}
		}
		return false
	})
}
