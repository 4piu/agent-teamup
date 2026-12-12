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
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// ledgerEntry is one native event the fake app recorded.
type ledgerEntry struct {
	Kind     string `json:"kind"`
	ThreadID string `json:"thread_id"`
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

// inboxResults are the texts the fake agent's inbox tool returned, in order.
func (r *codexRoom) inboxResults() []string {
	raw, _ := os.ReadFile(filepath.Join(r.wrapper, "frames.jsonl"))
	var out []string
	for _, line := range strings.Split(string(raw), "\n") {
		var f struct{ Dir, Frame string }
		if json.Unmarshal([]byte(line), &f) == nil && f.Dir == "mcp" && strings.HasPrefix(f.Frame, "tools/call -> ") {
			out = append(out, strings.TrimPrefix(f.Frame, "tools/call -> "))
		}
	}
	return out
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
	// Hold the manager down: its program cannot start until the message is in the
	// room, so the mail is certainly sent while no manager runs.
	exe, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", pids[0]))
	if err != nil {
		t.Fatalf("fixture precondition: the manager's program: %v", err)
	}
	if err := os.Chmod(exe, 0o000); err != nil {
		t.Fatalf("fixture precondition: hold the manager's program: %v", err)
	}
	released := false
	release := func() {
		if !released {
			released = true
			_ = os.Chmod(exe, 0o755)
		}
	}
	t.Cleanup(release)
	r.killHost()
	r.f.waitFor(30*time.Second, func() bool { return len(r.hostPIDs()) == 0 }, "the killed session manager is gone and none replaces it")

	body := "(RECOVERY-MAIL) Read this once the manager is back."
	sent := r.f.post(r.person, r.channel, m, body, nil)
	if len(r.hostPIDs()) != 0 {
		t.Fatalf("fixture precondition: the message was admitted while no manager ran, but a manager runs")
	}
	release()

	r.f.waitFor(180*time.Second, func() bool {
		s, sub, _ := r.worker(m)
		return s == "running" && sub == "idle" && len(r.hostPIDs()) > 0
	}, "the manager restarts by itself and the agent returns to running")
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
	inboxOK := false
	for _, text := range r.inboxResults()[inboxBefore:] {
		// The result is JSON text: decode it so the body is compared exactly.
		decoded := text
		var envelope struct {
			Result struct {
				Content []struct{ Text string } `json:"content"`
			} `json:"result"`
		}
		if json.Unmarshal([]byte(text), &envelope) == nil {
			for _, c := range envelope.Result.Content {
				decoded += "\n" + c.Text
			}
		}
		if strings.Contains(decoded, sent.ID) && strings.Contains(decoded, body) {
			inboxOK = true
		}
	}
	if !inboxOK {
		t.Errorf("the agent's inbox result after the kill lacks message %s with its exact body: %v", sent.ID, r.inboxResults()[inboxBefore:])
	}
	if strings.Contains(r.hostLog(), "panic") {
		t.Errorf("host log carries a panic")
	}
}
