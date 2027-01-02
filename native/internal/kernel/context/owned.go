package contextview

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
)

// Thin branch headers never contain other branches, a user's identity, model credentials,
// or complete history payloads. The selected branch is read by the single Node writer.
// We return content edits, not complete rewritten records: tool-call identifiers,
// original argument key order and untouched prefix bytes remain owned by the caller.
type ownedHead struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	Role      string `json:"role"`
	Synthetic bool   `json:"synthetic"`
}

// This distinct Go string type cannot come from ordinary provider messages. Its JSON form
// still reads "image" when returned to the Node holder for local-only reference resolution.
type scopedImageType string

const scopedImage scopedImageType = "image"

type ownedInput struct {
	Facts      *wireFacts  `json:"facts,omitempty"`
	MediaRefs  bool        `json:"mediaRefs,omitempty"`
	Version    int         `json:"version"`
	Mode       string      `json:"mode"`
	System     string      `json:"system"`
	Tools      []any       `json:"tools"`
	Model      Object      `json:"model"`
	Messages   Messages    `json:"messages"`
	Branch     []ownedHead `json:"branch"`
	EntryIDs   []string    `json:"entryIds"`
	LastUsage  Object      `json:"lastUsage"`
	Suspension Object      `json:"suspension"`
	FailedLeaf string      `json:"failedLeaf"`
	Leaf       string      `json:"leaf"`
	Budget     Budget      `json:"budget"`
	Keep       int         `json:"keep"`
	MinSteps   int         `json:"minSteps"`
	Force      bool        `json:"force"`
}
type contentPatch struct {
	Local   int `json:"local,omitempty"`
	Index   int `json:"index"`
	Content any `json:"content"`
}
type ownedOutput struct {
	FactsVersion int            `json:"factsVersion,omitempty"`
	MediaRefs    bool           `json:"mediaRefs,omitempty"`
	Version      int            `json:"version"`
	Reason       string         `json:"reason"`
	Patches      []contentPatch `json:"patches"`
	Measurement  Measurement    `json:"measurement"`
	First        int            `json:"first"`
	KeepFrom     string         `json:"keepFrom"`
	Allowance    int            `json:"allowance"`
	Displaced    int            `json:"displaced"`
}

// HandlePrepare is the synchronous pure part of a desktop-owned context operation.
// It has no model, filesystem, database or event writer. Malformed frames return
// static diagnostics rather than raw request material. Cancellation never retries.
func HandlePrepare(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(raw) > 32<<20 {
		return nil, errors.New("context prepare frame too large")
	}
	var header struct {
		Version int `json:"version"`
	}
	if len(raw) <= 16384 && json.Unmarshal(raw, &header) == nil && header.Version == 2 {
		return reduceContext(ctx, raw)
	}
	var w ownedInput
	if err := json.Unmarshal(raw, &w); err != nil {
		return nil, errors.New("invalid context prepare frame")
	}
	if w.Version != 1 || (w.Mode != "plan" && w.Mode != "view") || w.Messages == nil || len(w.Messages) > 100000 || len(w.Branch) > 200000 ||
		w.Budget.ContextWindow <= 0 || w.Budget.MaxOutputTokens < 0 || w.Budget.ReserveTokens < 0 || w.Budget.Threshold <= 0 || w.Budget.Threshold > 1 {
		return nil, errors.New("invalid context prepare inputs")
	}
	for _, v := range w.Messages {
		if v == nil {
			return nil, errors.New("invalid context message")
		}
		if w.MediaRefs {
			for j, x := range array(v["content"]) {
				block := obj(x)
				if block["type"] != "image" {
					continue
				}
				ref, rok := block["ref"].(float64)
				cost, cok := block["cost"].(float64)
				if len(block) != 3 || !rok || ref != float64(j) || !cok || cost < 800 || cost > 2147483647 || cost != float64(int(cost)) {
					return nil, errors.New("invalid scoped image reference")
				}
				block["type"] = scopedImage
			}
		}
	}
	if err := w.unpackFacts(ctx); err != nil {
		return nil, err
	}
	b := w.Budget
	var r Result
	if w.Mode == "view" {
		view := ProjectMessages(w.Messages, w.Model, b.Available()-EstimateRequestTokens(w.System, nil, w.Tools))
		r = FinalView(Result{Reason: "view", Messages: view, Budget: b, Measurement: b.Measure(w.System, view, w.Tools, w.LastUsage, nil), LastUsage: w.LastUsage}, w.System, w.Tools)
	} else {
		if w.Keep < 1 || w.MinSteps < 0 || len(w.EntryIDs) > len(w.Branch) {
			return nil, errors.New("invalid context plan inputs")
		}
		snap := Snapshot{LeafEntryID: w.Leaf, LastCompaction: -1}
		by := map[string]Object{}
		for i, h := range w.Branch {
			if i&255 == 0 {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
			}
			if h.ID == "" || by[h.ID] != nil {
				return nil, errors.New("invalid selected branch")
			}
			row := Object{"entryId": h.ID, "kind": h.Kind}
			if h.Kind == "message" {
				row["payload"] = Object{"message": Object{"role": h.Role, "synthetic": h.Synthetic}}
			}
			if h.Kind == "compaction" {
				snap.LastCompaction = i
			}
			by[h.ID] = row
			snap.Branch = append(snap.Branch, row)
		}
		if (len(w.Branch) == 0 && w.Leaf != "") || (len(w.Branch) > 0 && w.Branch[len(w.Branch)-1].ID != w.Leaf) {
			return nil, errors.New("invalid selected leaf")
		}
		// Only ever accept an ordered, duplicate-free subsequence from this lineage.
		at := 0
		for _, id := range w.EntryIDs {
			for at < len(w.Branch) && w.Branch[at].ID != id {
				at++
			}
			if at >= len(w.Branch) || w.Branch[at].Kind != "message" {
				return nil, errors.New("invalid retained branch entries")
			}
			snap.MessageEntries = append(snap.MessageEntries, by[id])
			at++
		}
		minSteps := w.MinSteps
		if minSteps == 0 {
			minSteps = -1
		}
		r = prepareWithUsage(Input{Snapshot: snap, Override: w.Messages, Model: w.Model, System: w.System, Tools: w.Tools, Budget: &b, Suspension: w.Suspension, FailedLeaf: w.FailedLeaf, KeepRecent: w.Keep, MinSteps: minSteps, Force: w.Force}, w.LastUsage)
	}
	if len(r.Messages) != len(w.Messages) {
		return nil, fmt.Errorf("context projection changed message count")
	}
	o := ownedOutput{MediaRefs: w.MediaRefs, Version: 1, Reason: r.Reason, Measurement: r.Measurement, Patches: []contentPatch{}, First: r.Cut.First, KeepFrom: r.Cut.KeepFromEntryID, Allowance: r.Cut.Allowance}
	if w.Facts != nil {
		o.FactsVersion = 1
	}
	if r.Reason == "ready" {
		o.Displaced = EstimateRequestTokens("", r.Cut.Prefix, nil)
	}
	for i, m := range r.Messages {
		if i&255 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		if v, ok := m[factsKey].(rowViews); ok {
			if v.index != 0 {
				o.Patches = append(o.Patches, contentPatch{Index: i, Local: v.index})
			}
			continue
		}
		if reflect.ValueOf(m).Pointer() != reflect.ValueOf(w.Messages[i]).Pointer() && !reflect.DeepEqual(m["content"], w.Messages[i]["content"]) {
			o.Patches = append(o.Patches, contentPatch{Index: i, Content: m["content"]})
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return json.Marshal(o)
}
