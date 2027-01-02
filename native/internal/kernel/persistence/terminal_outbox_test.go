package persistence

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"time"

	"encoding/json"
	"path/filepath"
	"testing"
)

func syntheticTerminalBatch() TerminalBatch {
	b := TerminalBatch{Session: "s", Turn: "t"}
	for i, topic := range []string{"message", "turn_completed", "updated"} {
		b.Frames[i] = json.RawMessage(`{"topic":"session.s.` + topic + `","sender":"server","payload":{}}`)
	}
	return b
}

func TestTerminalOutboxAtomicRollbackAndReplay(t *testing.T) {
	dir := t.TempDir()
	business, e := OpenPilotBusiness(filepath.Join(dir, "go-pilot.db"))
	if e != nil {
		t.Fatal(e)
	}
	defer business.Close()
	journal, _, e := OpenEventJournal(filepath.Join(dir, "events.db"))
	if e != nil {
		t.Fatal(e)
	}
	defer journal.Close()
	b := syntheticTerminalBatch()
	if e = business.SavePilotSession("s", json.RawMessage(`{"status":"running"}`)); e != nil {
		t.Fatal(e)
	}
	if e = business.exec("CREATE TEMP TRIGGER interrupt_queue BEFORE INSERT ON kv WHEN NEW.k LIKE 'agentfusion/go-terminal-v1/%' BEGIN SELECT RAISE(ABORT,'fixture'); END"); e != nil {
		t.Fatal(e)
	}
	state := json.RawMessage(`{"status":"complete"}`)
	if e = business.SavePilotTerminal("s", state, &b); e == nil {
		t.Fatal("accepted interrupted commit")
	}
	saved, e := business.LoadPilotSessions()
	if e != nil || string(saved["s"]) != `{"status":"running"}` {
		t.Fatal("business change survived failed queue insertion")
	}
	if e = business.exec("DROP TRIGGER interrupt_queue"); e != nil {
		t.Fatal(e)
	}
	if e = business.SavePilotTerminal("s", state, &b); e != nil {
		t.Fatal(e)
	}
	if e = journal.db.exec("CREATE TEMP TRIGGER interrupt_receipt BEFORE INSERT ON terminal_receipt BEGIN SELECT RAISE(ABORT,'fixture'); END"); e != nil {
		t.Fatal(e)
	}
	if _, e = journal.AppendTerminal(1, b); e == nil {
		t.Fatal("receipt fault did not abort")
	}
	rows, e := journal.ReadPage(t.Context(), "", 0, 4, 4)
	if e != nil || len(rows) != 0 {
		t.Fatal("frames escaped failed receipt", e)
	}
	if e = journal.db.exec("DROP TRIGGER interrupt_receipt"); e != nil {
		t.Fatal(e)
	}
	pending, e := business.NextTerminal()
	if e != nil || pending == nil {
		t.Fatal("lost queue after failure", e)
	}
	if fresh, e := journal.AppendTerminal(1, *pending); e != nil || !fresh {
		t.Fatal("recovery", e)
	}
	if fresh, e := journal.AppendTerminal(4, *pending); e != nil || fresh {
		t.Fatal("duplicate", e)
	}
	forged := *pending
	forged.Frames[1] = json.RawMessage(`{"topic":"session.s.turn_completed","sender":"server","payload":{"different":1}}`)
	if _, e = journal.AppendTerminal(4, forged); e == nil {
		t.Fatal("accepted changed event bytes")
	}
	if e = business.DeletePilotSession("s"); e != nil {
		t.Fatal(e)
	}
	if pending, e = business.NextTerminal(); e != nil || pending != nil {
		t.Fatal("deleted session remains queued", e)
	}
}

// Terminate the child process without deferred closes, first between the
// business and journal commits and then between journal commit and ACK.
func TestTerminalOutboxProcessExit(t *testing.T) {
	const key = "AF_M15_OUTBOX_TEST_CHILD"
	if stage := os.Getenv(key); stage == "before" || stage == "after" {
		dir, e := os.Getwd()
		if e != nil {
			t.Fatal(e)
		}
		if _, e = os.Stat(filepath.Join(dir, "synthetic-m15-test")); e != nil {
			t.Fatal(e)
		}
		business, e := OpenPilotBusiness(filepath.Join(dir, "go-pilot.db"))
		if e != nil {
			t.Fatal(e)
		}
		journal, _, e := OpenEventJournal(filepath.Join(dir, "events.db"))
		if e != nil {
			t.Fatal(e)
		}
		b := syntheticTerminalBatch()
		if e = business.SavePilotTerminal("s", json.RawMessage(`{"status":"complete"}`), &b); e != nil {
			t.Fatal(e)
		}
		if stage == "after" {
			if fresh, e := journal.AppendTerminal(1, b); e != nil || !fresh {
				t.Fatal(e)
			}
		}
		os.Exit(73)
	}
	for _, stage := range []string{"before", "after"} {
		t.Run(stage, func(t *testing.T) {
			dir := t.TempDir()
			if e := os.WriteFile(filepath.Join(dir, "synthetic-m15-test"), nil, 0600); e != nil {
				t.Fatal(e)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			exe, e := os.Executable()
			if e != nil {
				t.Fatal(e)
			}
			cmd := exec.CommandContext(ctx, exe, "-test.run=^TestTerminalOutboxProcessExit$")
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), key+"="+stage)
			var exit *exec.ExitError
			if err := cmd.Run(); !errors.As(err, &exit) || exit.ExitCode() != 73 {
				t.Fatal("did not reach simulated termination", err)
			}
			business, e := OpenPilotBusiness(filepath.Join(dir, "go-pilot.db"))
			if e != nil {
				t.Fatal(e)
			}
			defer business.Close()
			journal, seq, e := OpenEventJournal(filepath.Join(dir, "events.db"))
			if e != nil {
				t.Fatal(e)
			}
			defer journal.Close()
			if (stage == "before" && seq != 0) || (stage == "after" && seq != 3) {
				t.Fatal("unexpected journal cursor", seq)
			}
			pending, e := business.NextTerminal()
			if e != nil || pending == nil {
				t.Fatal("missing committed item", e)
			}
			if fresh, e := journal.AppendTerminal(seq+1, *pending); e != nil || fresh != (stage == "before") {
				t.Fatal("wrong replay decision", e)
			}
			if e = business.AckTerminal(*pending); e != nil {
				t.Fatal(e)
			}
			if next, e := business.NextTerminal(); e != nil || next != nil {
				t.Fatal("acknowledgement lost", e)
			}
			rows, e := journal.ReadPage(t.Context(), "", 0, 6, 6)
			if e != nil || len(rows) != 3 || rows[2].Seq != 3 {
				t.Fatal("non-unique event history", e)
			}
		})
	}
}
