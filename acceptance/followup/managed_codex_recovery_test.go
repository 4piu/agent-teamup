//go:build acceptance && managedagents

package followup

// A managed Codex agent whose session manager is killed comes back by itself on
// the same native conversation and still receives the mail sent while it was
// down. The app is the model-free fake of fake-codex-app, behind a real core and
// a real session-manager host in a scratch room; the room's own restart and
// recovery bounds apply, with no timing of its own beyond the waits below.
//
// Run: FU_BINARY=<core> FU_EXPECTED_SHA256=<sha> FU_SCRATCH=<short dir> \
//   go test -tags 'acceptance managedagents' -count=1 -timeout 20m -run '^TestManagedCodexRecovers' -v ./acceptance/followup

import (
	"bufio"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// ledgerEntry is one native event the fake app recorded.
type ledgerEntry struct {
	Kind     string            `json:"kind"`
	ThreadID string            `json:"thread_id"`
	Input    []json.RawMessage `json:"input"`
}

// nativeLedger is the fake app's record of every native request it served, in
// the order it served them.
func (r *codexRoom) nativeLedger() []ledgerEntry {
	var out []ledgerEntry
	var paths []string
	filepath.WalkDir(r.codexHome, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() == "ledger.ndjson" {
			paths = append(paths, p)
		}
		return nil
	})
	for _, p := range paths {
		fh, err := os.Open(p)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(fh)
		sc.Buffer(make([]byte, 1<<20), 1<<26)
		for sc.Scan() {
			var e ledgerEntry
			if json.Unmarshal(sc.Bytes(), &e) == nil {
				out = append(out, e)
			}
		}
		fh.Close()
	}
	return out
}

// inboxResults are the successful responses of the fake agent's inbox tool, in
// order, each as the text the tool returned.
func (r *codexRoom) inboxResults() []string {
	raw, _ := os.ReadFile(filepath.Join(r.wrapper, "frames.jsonl"))
	var out []string
	for _, line := range strings.Split(string(raw), "\n") {
		var f struct{ Dir, Frame string }
		if json.Unmarshal([]byte(line), &f) != nil || f.Dir != "mcp" || !strings.HasPrefix(f.Frame, "inbox -> ") {
			continue
		}
		var resp struct {
			Error  json.RawMessage `json:"error"`
			Result struct {
				IsError bool                          `json:"isError"`
				Content []struct{ Type, Text string } `json:"content"`
			} `json:"result"`
		}
		if json.Unmarshal([]byte(strings.TrimPrefix(f.Frame, "inbox -> ")), &resp) != nil || len(resp.Error) > 0 || resp.Result.IsError {
			continue
		}
		for _, c := range resp.Result.Content {
			if c.Type == "text" {
				out = append(out, c.Text)
			}
		}
	}
	return out
}

// inboxEntryBody is the body of the inbox entry headed by exactly this message
// ID, or false when no entry carries it.
func inboxEntryBody(text, id string) (string, bool) {
	var body []string
	found := false
	for _, line := range strings.Split(text, "\n") {
		switch {
		case found && strings.HasPrefix(line, "[complete:"):
			return strings.Join(body, "\n"), true
		case strings.HasPrefix(line, "[msg_"):
			if found {
				return strings.Join(body, "\n"), true
			}
			found = strings.HasPrefix(line, "["+id+"] ")
		case found:
			body = append(body, line)
		}
	}
	return strings.Join(body, "\n"), found
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

// receiptSeen reports whether the room holds a Seen receipt for the member on
// the message with exactly this ID and body.
func (r *codexRoom) receiptSeen(msgID, member, body string) bool {
	r.f.t.Helper()
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: filepath.Join(r.f.teamup(), "data", "room.sqlite3"), RawQuery: "mode=ro"}).String())
	if err != nil {
		return false
	}
	defer db.Close()
	var n int
	err = db.QueryRow(`SELECT count(*) FROM message_receipts e JOIN messages m ON m.message_id=e.message_id WHERE e.message_id=? AND e.member_id=? AND e.seen_at_us IS NOT NULL AND m.content_text=?`, msgID, member, body).Scan(&n)
	return err == nil && n == 1
}

func TestManagedCodexRecoversSameConversationAfterManagerKill(t *testing.T) {
	r := newTFRoom(t, tfTurns("complete", "complete"), false)
	m := r.createCodex("recovering-worker", "auto")
	before := r.thread(m)
	ledgerBefore := len(r.nativeLedger())
	inboxBefore := len(r.inboxResults())

	pids := r.hostPIDs()
	if len(pids) == 0 {
		t.Fatalf("fixture precondition: a session-manager process under %s", r.f.root)
	}
	// A count-only wake: the mail's body reaches the agent only through its inbox.
	var cfg struct {
		Revision string `json:"revision"`
	}
	r.f.do(http.MethodGet, "/v1/config", r.owner, nil).decode(t, &cfg)
	if put := r.f.do(http.MethodPut, "/v1/config/settings", r.owner, map[string]any{"expected_revision": cfg.Revision, "values": map[string]any{"land_message_count": 0}}); put.Status != http.StatusOK {
		t.Fatalf("fixture precondition: land_message_count 0: %d %s", put.Status, put.Body)
	}
	touch(t, r.wrapper, "inbox-read")

	// The replacement manager is launched by the room as usual, but its program
	// waits for a gate file before it becomes the real manager. The launch
	// succeeds, so no restart attempt is spent, and the real manager cannot start
	// until the message is in the room.
	exe, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", pids[0]))
	if err != nil {
		t.Fatalf("fixture precondition: the manager's program: %v", err)
	}
	real := exe + ".real"
	gate := filepath.Join(r.f.root, "manager-gate")
	openGate := func() {
		if err := os.WriteFile(gate, nil, 0o600); err != nil && !os.IsExist(err) {
			t.Fatalf("fixture precondition: open the manager gate: %v", err)
		}
	}
	t.Cleanup(openGate)
	if err := os.Rename(exe, real); err != nil {
		t.Fatalf("fixture precondition: move the manager's program: %v", err)
	}
	script := "#!/bin/sh\nwhile [ ! -e '" + gate + "' ]; do sleep 0.05; done\nexec '" + real + "' \"$@\"\n"
	if err := os.WriteFile(exe, []byte(script), 0o755); err != nil {
		t.Fatalf("fixture precondition: gate the manager's program: %v", err)
	}
	for _, pid := range pids {
		if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && err != syscall.ESRCH {
			t.Fatalf("fixture precondition: kill manager %d: %v", pid, err)
		}
	}
	r.f.waitFor(30*time.Second, func() bool {
		for _, pid := range pids {
			if _, err := os.Stat(fmt.Sprintf("/proc/%d", pid)); err == nil {
				return false
			}
		}
		return true
	}, "the original session manager has exited")
	body := "(RECOVERY-MAIL) Read this once the manager is back."
	sent := r.f.post(r.person, r.channel, m, body, nil)
	if running := codexProcesses(r.f.root, real); len(running) != 0 {
		t.Fatalf("fixture precondition: the real manager ran before the message was admitted: %v", running)
	}
	openGate()

	r.f.waitFor(180*time.Second, func() bool {
		s, sub, _ := r.worker(m)
		return s == "running" && sub == "idle" && len(r.hostPIDs()) > 0
	}, "the manager restarts by itself and the agent returns to running")
	var entry string
	r.f.waitFor(120*time.Second, func() bool {
		for _, text := range r.inboxResults()[inboxBefore:] {
			if b, ok := inboxEntryBody(text, sent.ID); ok {
				entry = b
				return true
			}
		}
		return false
	}, "the agent's inbox returns the message sent while the manager was down")
	if entry != body {
		t.Errorf("inbox entry %s body = %q, want exactly %q", sent.ID, entry, body)
	}
	r.f.waitFor(120*time.Second, func() bool { return r.receiptSeen(sent.ID, m, body) },
		"the room reports the message Seen for the agent")

	if after := r.thread(m); after != before {
		t.Errorf("native conversation after recovery = %s, want the same %s", after, before)
	}
	ledger := r.nativeLedger()
	starts, resumedAfter := 0, false
	for i, e := range ledger {
		switch e.Kind {
		case "thread_started":
			starts++
		case "thread_resumed":
			if i >= ledgerBefore && e.ThreadID == before {
				resumedAfter = true
			}
		}
	}
	if !resumedAfter {
		t.Errorf("after the kill the app never resumed conversation %s", before)
	}
	if starts != 1 {
		t.Errorf("native conversations started = %d, want exactly the one from the worker's creation", starts)
	}
	for _, e := range ledger[ledgerBefore:] {
		for _, in := range e.Input {
			if strings.Contains(string(in), "RECOVERY-MAIL") {
				t.Errorf("the wake carried the body, not only a count: %s", in)
			}
		}
	}
	if strings.Contains(r.hostLog(), "panic") {
		t.Errorf("host log carries a panic")
	}
}
