package app

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"agentfusion/native/internal/views"
)

func TestCreateTaskPreservesSwarmCommandAndLiveBoardRefresh(t *testing.T) {
	f := newFake(t)
	f.mu.Lock()
	f.sessionJSON = `{"session_id":"s2","id":"s2","title":"整理复习资料","preset":"collaborate","preset_label":"协作","project_id":"p1","state":"running","busy":true,"active":"turn-1","model":"gpt-x","updated_at":"2027-01-03T00:00:00.000Z","messages":[],"files":[],"swarm":{"id":"swarm-1","title":"整理复习资料","objective":"整理复习资料","status":"running","post_count":1,"isolation":"drafts","members":[{"name":"coordinator","role":"coordinator","state":"active"}],"posts":[{"seq":1,"from":"coordinator","kind":"task","body":"整理复习资料","mentions":[]}]}}`
	f.mu.Unlock()

	l := &fakeLauncher{}
	c := newController(t, f, l)
	c.Start()
	waitFor(t, "进入工作台", func() bool { return c.Phase() == PhaseWorkbench })
	<-f.sseStarted

	c.Actions().OnCreateTask(views.NewTaskSubmit{
		Prompt:    "整理复习资料",
		SwarmMode: true,
	})

	waitFor(t, "发出带 /swarm 的创建请求", func() bool {
		return len(f.requestsWith("/api/sessions", http.MethodPost)) == 1
	})
	rawBody := f.requestsWith("/api/sessions", http.MethodPost)[0].Body
	var sent struct {
		Prompt string `json:"prompt"`
	}
	if err := json.Unmarshal([]byte(rawBody), &sent); err != nil {
		t.Fatalf("unmarshal request: %v", err)
	}
	if sent.Prompt != "/swarm 整理复习资料" {
		t.Fatalf("CreateSession prompt = %q, want %q", sent.Prompt, "/swarm 整理复习资料")
	}

	waitFor(t, "看板初始加载", func() bool {
		d := c.model.Current()
		return d != nil && d.ID == "s2" && d.Swarm != nil && d.Swarm.PostCount == 1
	})

	// Update server snapshot to include newly spawned worker and push persistent swarm_updated SSE frame.
	f.mu.Lock()
	f.sessionJSON = `{"session_id":"s2","id":"s2","title":"整理复习资料","preset":"collaborate","preset_label":"协作","project_id":"p1","state":"running","busy":true,"active":"turn-1","model":"gpt-x","updated_at":"2027-01-03T00:00:05.000Z","messages":[],"files":[],"swarm":{"id":"swarm-1","title":"整理复习资料","objective":"整理复习资料","status":"running","post_count":2,"isolation":"drafts","members":[{"name":"coordinator","role":"coordinator","state":"active"},{"name":"reader1","role":"worker","state":"active","brief":"读取前6章"}],"posts":[{"seq":1,"from":"coordinator","kind":"task","body":"整理复习资料","mentions":[]},{"seq":2,"from":"coordinator","kind":"task","body":"@reader1 读取前6章","mentions":["reader1"]}]}}`
	f.mu.Unlock()

	f.frames <- "id: 101\ndata: {\"topic\":\"session.s2.swarm_updated\",\"sender\":\"server\",\"payload\":{\"session_id\":\"s2\"}}\n\n"

	waitFor(t, "swarm_updated 触发看板实时刷新", func() bool {
		d := c.model.Current()
		return d != nil && d.Swarm != nil && len(d.Swarm.Members) == 2 && d.Swarm.PostCount == 2
	})
}

func TestDetailSignatureCapturesSwarmIsolationAndLanding(t *testing.T) {
	base := &views.SessionDetail{
		ID: "s1", State: views.StateIdle,
		Swarm: &views.SwarmView{
			ID: "sw1", Title: "整理资料", Status: views.SwarmDone, PostCount: 3, Drafts: true,
			Members: []views.SwarmMember{{Name: "w1", Role: "worker", State: "done", Turns: 1, Merges: 0}},
			Landing: &views.SwarmLanding{OK: true, Drafts: true, Files: 2, Restorable: true, Restored: false},
		},
	}
	sig1 := detailSignature(base)

	restored := *base
	swCopy := *base.Swarm
	landCopy := *base.Swarm.Landing
	landCopy.Restorable = false
	landCopy.Restored = true
	swCopy.Landing = &landCopy
	restored.Swarm = &swCopy
	sig2 := detailSignature(&restored)
	if sig1 == sig2 {
		t.Fatal("detailSignature must change when Swarm.Landing.Restored flips")
	}

	merged := *base
	swCopy2 := *base.Swarm
	swCopy2.Members = []views.SwarmMember{{Name: "w1", Role: "worker", State: "done", Turns: 1, Merges: 1, Workdir: "/wt/w1"}}
	merged.Swarm = &swCopy2
	if detailSignature(&merged) == sig1 {
		t.Fatal("detailSignature must change when Swarm member Merges/Workdir changes")
	}

	fpA := newTaskFingerprint(views.NewTaskSubmit{Prompt: "same", SwarmMode: false})
	fpB := newTaskFingerprint(views.NewTaskSubmit{Prompt: "same", SwarmMode: true})
	if fpA == fpB || strings.TrimSpace(fpB) == "" {
		t.Fatalf("newTaskFingerprint must distinguish SwarmMode: %q vs %q", fpA, fpB)
	}
}
