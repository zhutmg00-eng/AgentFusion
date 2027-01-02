package client

import (
	"context"
	"net/url"
	"strings"
)

// Swarm is the read model of a session's newest /swarm (GET /api/sessions/:id,
// field "swarm"; contract in docs/SWARM.md). Bounded by the server: the newest
// 400 posts with bodies capped at 4000 characters.
type Swarm struct {
	ID         string        `json:"id"`
	Title      string        `json:"title"`
	Objective  string        `json:"objective"`
	Status     string        `json:"status"` // running | done | stopped | failed
	Summary    *string       `json:"summary"`
	StopReason *string       `json:"stop_reason"`
	CreatedAt  string        `json:"created_at"`
	UpdatedAt  string        `json:"updated_at"`
	PostCount  int           `json:"post_count"`
	Isolation  string        `json:"isolation"` // worktree | shared
	Landing    *SwarmLanding `json:"landing"`
	Members    []SwarmMember `json:"members"`
	Posts      []SwarmPost   `json:"posts"`
	Edges      []SwarmEdge   `json:"edges"`
}

// SwarmLanding is what happened to the integrated changes: applied to the
// project on finish (ok), or kept as a patch (failed to apply, or stopped early).
type SwarmLanding struct {
	OK        bool     `json:"ok"`
	Stopped   bool     `json:"stopped"`
	Files     []string `json:"files"`
	Added     int      `json:"added"`
	Removed   int      `json:"removed"`
	PatchPath *string  `json:"patch_path"`
	// Mode is "drafts" when the project (not a git work tree) was edited in place
	// with backups, "worktree" when the integrated patch was applied.
	Mode       string `json:"mode"`
	Restorable bool   `json:"restorable"`
	Restored   bool   `json:"restored"`
}

// SwarmMember is one named member (the coordinator first).
type SwarmMember struct {
	Name     string   `json:"name"`
	Role     string   `json:"role"`  // coordinator | worker | verifier | scout
	State    string   `json:"state"` // spawning | active | waiting | done | killed
	Brief    string   `json:"brief"`
	Owns     []string `json:"owns"`
	Model    *string  `json:"model"`
	Turns    int      `json:"turns"`
	Activity *string  `json:"activity"`
	LastSeq  int      `json:"last_seq"`
	Workdir  *string  `json:"workdir"` // own git worktree (worker) or the integration copy (verifier)
	Merges   int      `json:"merges"`
	Drafts   *string  `json:"drafts"` // private drafts folder (drafts mode)
}

// SwarmPost is one board post; seq is dense per swarm.
type SwarmPost struct {
	Seq       int      `json:"seq"`
	From      string   `json:"from"`
	Kind      string   `json:"kind"`
	Body      string   `json:"body"`
	Mentions  []string `json:"mentions"`
	ReplyTo   *int     `json:"reply_to"`
	Verdict   *string  `json:"verdict"`
	CreatedAt string   `json:"created_at"`
}

// SwarmEdge counts posts from one member that mention another.
type SwarmEdge struct {
	From  string `json:"from"`
	To    string `json:"to"`
	Count int    `json:"count"`
}

// RestoreSwarm puts back the project files the session's newest (finished,
// drafts-mode) swarm changed: POST /api/sessions/:id/swarm/restore.
func (c *Client) RestoreSwarm(ctx context.Context, sessionID string) error {
	if strings.TrimSpace(sessionID) == "" {
		return &Error{Kind: KindInvalidRequest, Op: "POST /api/sessions/:id/swarm/restore", Err: errEmptySessionID}
	}
	_, err := c.Do(ctx, "POST", "/api/sessions/"+url.PathEscape(sessionID)+"/swarm/restore", map[string]any{})
	return err
}
