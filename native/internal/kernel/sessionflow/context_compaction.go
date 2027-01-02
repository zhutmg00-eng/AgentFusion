package sessionflow

import (
	cv "agentfusion/native/internal/kernel/context"
	"agentfusion/native/internal/kernel/turn"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type ContextTrial struct {
	Window, Output, Reserve, MaxSummaryRequests, TranscriptChars int
	Archive                                                      bool
}

// productionSummaryRequests bounds summary calls per turn on desktop hosts.
const productionSummaryRequests = 8

type savedCut struct {
	After   int
	ID, At  string
	Payload M
	Archive *cv.Archive
}

func (v *Server) SetContextTrial(ctx context.Context, sid string, opts *ContextTrial) error {
	if opts != nil {
		if opts.Window < 128 || opts.Window > 128000 || opts.Output < 1 || opts.Output >= opts.Window || opts.Reserve < 0 || opts.Reserve+opts.Output >= opts.Window || opts.MaxSummaryRequests < 1 || opts.MaxSummaryRequests > 32 || opts.TranscriptChars < 0 || opts.TranscriptChars > 60000 {
			return errors.New("invalid bounded synthetic context grant")
		}
		// No profile keys/headers, proxy or redirects. This option is not wired to a paid provider.
		req, e := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(v.endpoint, "/")+"/models", nil)
		if e != nil {
			return e
		}
		cl := &http.Client{Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}, Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		resp, e := cl.Do(req)
		if e != nil {
			return errors.New("fixture handshake unavailable")
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 || resp.Header.Get("X-AgentFusion-Pilot-Fixture") != "1" {
			return errors.New("unmarked gateway cannot receive a summary")
		}
		var models struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		if e = json.NewDecoder(io.LimitReader(resp.Body, 32768)).Decode(&models); e != nil {
			return errors.New("invalid fixture catalog")
		}
		present := false
		for _, m := range models.Data {
			present = present || m.ID == "pilot-chat"
		}
		if !present {
			return errors.New("fixture model missing")
		}
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	r, ok := v.records[sid]
	if !ok || r.Active != "" || v.runs[sid] != nil || v.closing || ctx.Err() != nil {
		return errors.New("session absent or busy")
	}
	if opts == nil {
		delete(v.contextTrials, sid)
		return nil
	}
	if opts.Archive {
		rt, e := os.OpenRoot(v.root)
		if e != nil {
			return e
		}
		defer rt.Close()
		if e = rt.Mkdir("context-history", 0700); e != nil && !errors.Is(e, os.ErrExist) {
			return e
		}
		fi, e := rt.Lstat("context-history")
		if e != nil || !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
			return errors.New("invalid archive root")
		}
	}
	v.contextTrials[sid] = *opts
	return nil
}
func contextSnapshot(r record) (cv.Snapshot, error) {
	branch := make([]M, 0, len(r.History)+len(r.Compactions))
	k := 0
	for i := 0; i <= len(r.History); i++ {
		for k < len(r.Compactions) && r.Compactions[k].After == i {
			c := r.Compactions[k]
			branch = append(branch, M{"kind": "compaction", "entryId": c.ID, "payload": c.Payload, "createdAt": c.At})
			k++
		}
		if i < len(r.History) {
			branch = append(branch, M{"kind": "message", "entryId": "m-" + strconv.Itoa(i+1), "payload": M{"message": r.History[i]}})
		}
	}
	if k != len(r.Compactions) {
		return cv.Snapshot{}, errors.New("invalid context history")
	}
	return cv.ReplayBranch(branch, nil)
}
func (v *Server) contextPolicy(sid, tid string, model M) (func(M) error, turn.PrepareFunc) {
	opts, enabled := v.contextTrials[sid]
	get := func(c context.Context) (cv.Snapshot, error) {
		v.mu.Lock()
		defer v.mu.Unlock()
		r := v.records[sid]
		if c.Err() != nil || r.Active != tid {
			return cv.Snapshot{}, errors.New("inactive context")
		}
		return contextSnapshot(clone(r))
	}
	// Desktop hosts get the real compactor (summary + archive) on the session's
	// own model. Without it the only relief was PruneToolHistory, and a cut the
	// planner asked for failed the turn (turn.ErrNeedsCompaction).
	m, summaryModel, perTurn := model, s(model["id"]), 0
	if enabled {
		m = M{"id": "pilot-chat", "contextWindow": opts.Window, "maxOutputTokens": opts.Output, "reserveTokens": opts.Reserve}
		summaryModel = "pilot-chat"
	} else {
		if v.desktop == nil || summaryModel == "" {
			return turn.ContextPolicy(model, get)
		}
		opts = ContextTrial{MaxSummaryRequests: productionSummaryRequests, TranscriptChars: 60000, Archive: true}
		if e := os.MkdirAll(filepath.Join(v.root, "context-history"), 0700); e != nil {
			opts.Archive = false
		}
	}
	valid, _ := turn.ContextPolicy(m, nil)
	b := cv.NewTurnBudget(m)
	failedLeaf := ""
	return valid, func(ctx context.Context, req M) (M, error) {
		msgs, ok := req["messages"].([]M)
		if !ok {
			return nil, errors.New("invalid context history")
		}
		sys := s(req["system"])
		tools, _ := req["tools"].([]any)
		snap, e := get(ctx)
		if e != nil {
			return nil, e
		}
		v.mu.Lock()
		susp := o(v.records[sid].ContextSuspension)
		v.mu.Unlock()
		args := cv.Input{Snapshot: snap, Model: m, Budget: &b, System: sys, Tools: tools, Override: msgs, Suspension: susp, FailedLeaf: failedLeaf}
		if opts.Archive {
			args.ArchiveReserve = cv.PointerReserve()
		}
		planned := cv.Prepare(args)
		grantedStream := func(c context.Context, raw M, emit func(M) error) error {
			v.mu.Lock()
			v.quiesce(sid)
			r := clone(v.records[sid])
			// The synthetic trial caps summaries per session; production caps them per turn.
			if c.Err() != nil || r.Active != tid || enabled && r.SummaryRequests >= opts.MaxSummaryRequests || !enabled && perTurn >= opts.MaxSummaryRequests {
				v.mu.Unlock()
				return errors.New("summary request not granted")
			}
			perTurn++
			current, err := contextSnapshot(r)
			if err != nil || current.LeafEntryID != snap.LeafEntryID {
				v.mu.Unlock()
				return cv.ErrStale
			}
			r.SummaryRequests++
			e := v.save(r)
			v.mu.Unlock()
			if e != nil {
				return errors.New("summary budget reservation failed")
			}
			v.emitActivity(sid, tid, "compacting", nil)
			return v.gw.Stream(c, raw, emit)
		}
		summarize := cv.NewGatewaySummarizer(grantedStream, summaryModel, b, cv.PageLimits{MaxTranscriptChars: opts.TranscriptChars})
		var reminder string
		commit := func(c context.Context, leaf string, payload M) (cv.Snapshot, error) {
			v.mu.Lock()
			defer v.mu.Unlock()
			v.quiesce(sid)
			r := clone(v.records[sid])
			if c.Err() != nil {
				return cv.Snapshot{}, c.Err()
			}
			if r.Active != tid {
				return cv.Snapshot{}, cv.ErrStale
			}
			cur, e := contextSnapshot(r)
			if e != nil {
				return cv.Snapshot{}, e
			}
			if cur.LeafEntryID != leaf {
				return cv.Snapshot{}, cv.ErrStale
			}
			item := savedCut{After: len(r.History), ID: id("compact-"), At: now(), Payload: payload}
			if opts.Archive {
				fold := []M{}
				if planned.Cut.First < 0 || planned.Cut.First > len(cur.MessageEntries) {
					return cv.Snapshot{}, cv.ErrStale
				}
				for _, en := range cur.MessageEntries[:planned.Cut.First] {
					fold = append(fold, o(o(en["payload"])["message"]))
				}
				at := time.Now()
				source := cv.RenderArchive(fold, sid, s(payload["reason"]), at, cv.EstimateRequestTokens("", planned.Cut.Prefix, nil))
				a, e := cv.WriteArchive(filepath.Join(v.root, "context-history"), sid, at, source, s(payload["summary"]))
				if e != nil {
					return cv.Snapshot{}, errors.New("archive unavailable; original context retained")
				}
				item.Archive = &a
				payload["archivePath"] = a.Path
				reminder = cv.ActiveReminder(s(payload["summary"]), a.Path)
				payload["summary"] = s(payload["summary"]) + "\n" + cv.Pointer(a.Path)
			}
			r.Compactions = append(r.Compactions, item)
			n, e := contextSnapshot(r)
			if e != nil {
				return cv.Snapshot{}, e
			}
			post := b.Measure(sys, n.Messages, tools, nil, nil)
			r.ContextSuspension = nil
			if post.ThresholdReached {
				r.ContextSuspension = M{"entryId": item.ID, "baselineTokens": post.EffectiveTokens, "contextWindow": b.ContextWindow}
			}
			if c.Err() != nil {
				return cv.Snapshot{}, c.Err()
			}
			if e = v.save(r); e != nil {
				return cv.Snapshot{}, errors.New("compaction commit failed; outcome must be checked")
			}
			return n, nil
		}
		outcome := cv.Compact(ctx, args, summarize, commit)
		if outcome.Reason == "stale" || outcome.Reason == "aborted" || outcome.Reason == "commit_failed" {
			return nil, errors.New("compaction is not safe to send: " + outcome.Reason)
		}
		if outcome.Reason == "summary_failed" || outcome.Reason == "empty_summary" {
			failedLeaf = snap.LeafEntryID
		} else if outcome.Payload != nil {
			failedLeaf = ""
		}
		if outcome.Payload == nil {
			current, err := get(ctx)
			if err != nil || current.LeafEntryID != snap.LeafEntryID {
				return nil, cv.ErrStale
			}
		}
		result := outcome.Result
		if reminder != "" && outcome.Payload != nil {
			result.Messages = cv.ApplyReminder(result.Messages, reminder)
			result.Measurement = b.Measure(sys, result.Messages, tools, nil, nil)
		}
		result = cv.FinalView(result, sys, tools)
		if result.Measurement.OverBudget {
			return nil, fmt.Errorf("context input %d exceeds available %d after %s", int(result.Measurement.EffectiveTokens), result.Measurement.AvailableInputTokens, outcome.Reason)
		}
		q := M{}
		for k, x := range req {
			q[k] = x
		}
		q["messages"] = result.Messages
		q["maxOutputTokens"] = b.MaxOutputTokens
		return q, nil
	}
}
func (v *Server) contextArchiveRead(ctx context.Context, sid string, call M) (M, bool) {
	args := o(call["args"])
	p := strings.ReplaceAll(s(args["path"]), "\\", "/")
	if filepath.IsAbs(p) {
		v.mu.Lock()
		work := v.projectRoot(v.records[sid].Project)
		v.mu.Unlock()
		rel, e := filepath.Rel(work, filepath.FromSlash(p))
		if e != nil {
			return nil, false
		}
		p = filepath.ToSlash(rel)
	}
	p = path.Clean(p)
	if !strings.HasPrefix(p, ".agentfusion/compaction-archive/") {
		return nil, false
	}
	if call["name"] != "read" {
		return toolResult(call, "压缩归档仅允许本会话只读访问。", true), true
	}
	if e := checkedKeys(args, "path", "offset", "limit"); e != nil {
		return toolResult(call, "无效读取参数。", true), true
	}
	v.mu.Lock()
	r := v.records[sid]
	var a *cv.Archive
	for i := len(r.Compactions) - 1; i >= 0; i-- {
		x := r.Compactions[i].Archive
		if x != nil && (p == cv.ActiveWorkPath || p == x.Path) {
			y := *x
			a = &y
			break
		}
	}
	v.mu.Unlock()
	if a == nil || ctx.Err() != nil {
		return toolResult(call, "当前会话中没有已提交的归档。", true), true
	}
	text, e := cv.ReadArchive(filepath.Join(v.root, "context-history"), sid, *a, p)
	if e != nil {
		return toolResult(call, "归档不可读。", true), true
	}
	offset, limit := 1, 200
	if x, ok := args["offset"]; ok {
		offset = numberV(x)
		if offset < 1 {
			return toolResult(call, "offset 无效", true), true
		}
	}
	if x, ok := args["limit"]; ok {
		limit = numberV(x)
		if limit < 1 || limit > 10000 {
			return toolResult(call, "limit 无效", true), true
		}
	}
	lines := strings.Split(text, "\n")
	start := min(len(lines), offset-1)
	end := min(len(lines), start+limit)
	result := strings.Join(lines[start:end], "\n")
	if cv.EstimateTokens(result) > 8000 {
		result = cv.PreviewEvidence(result, 8000)
	}
	return toolResult(call, result, false), true
}
