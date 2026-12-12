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
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// nativeLedger is the fake app's record of every native request it served.
func (r *codexRoom) nativeLedger() []struct{ Kind, ThreadID string } {
	var out []struct{ Kind, ThreadID string }
	paths, _ := filepath.Glob(filepath.Join(r.f.root, "**", "ledger.ndjson"))
	deep, _ := filepath.Glob(filepath.Join(r.codexHome, "*", "ledger.ndjson"))
	paths = append(paths, deep...)
	if p := filepath.Join(r.codexHome, "ledger.ndjson"); fileExists(p) {
		paths = append(paths, p)
	}
	for _, p := range paths {
		fh, err := os.Open(p)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(fh)
		sc.Buffer(make([]byte, 1<<20), 1<<26)
		for sc.Scan() {
			var e struct {
				Kind     string `json:"kind"`
				ThreadID string `json:"thread_id"`
			}
			if json.Unmarshal(sc.Bytes(), &e) == nil {
				out = append(out, struct{ Kind, ThreadID string }{e.Kind, e.ThreadID})
			}
		}
		fh.Close()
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

	pids := r.hostPIDs()
	if len(pids) == 0 {
		t.Fatalf("fixture precondition: a session-manager process under %s", r.f.root)
	}
	r.killHost()
	r.f.waitFor(30*time.Second, func() bool {
		for _, p := range r.hostPIDs() {
			for _, old := range pids {
				if p == old {
					return false
				}
			}
		}
		return true
	}, "the killed session manager is gone")

	body := "(RECOVERY-MAIL) Read this once the manager is back."
	sent := r.f.post(r.person, r.channel, m, body, nil)

	r.f.waitFor(180*time.Second, func() bool {
		s, sub, _ := r.worker(m)
		return s == "running" && sub == "idle" && len(r.hostPIDs()) > 0
	}, "the manager restarts by itself and the agent returns to running")
	r.f.waitFor(120*time.Second, func() bool { return r.receiptSeen(sent.ID, m, body) },
		"the message sent while the manager was down is Seen by the agent with its original ID and body")

	if after := r.thread(m); after != before {
		t.Errorf("native conversation after recovery = %s, want the same %s", after, before)
	}
	started := map[string]bool{}
	resumed := false
	for _, e := range r.nativeLedger() {
		switch e.Kind {
		case "thread_started":
			started[e.ThreadID] = true
		case "thread_resumed":
			if e.ThreadID == before {
				resumed = true
			}
		}
	}
	if !resumed {
		t.Errorf("the app never resumed conversation %s after the kill", before)
	}
	// One conversation for the worker's setup turn; none besides it.
	if len(started) > 1 {
		t.Errorf("recovery started a second native conversation: %v", started)
	}
	if strings.Contains(r.hostLog(), "panic") {
		t.Errorf("host log carries a panic")
	}
}
