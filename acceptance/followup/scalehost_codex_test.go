//go:build acceptance && p62a

package followup

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// A-7 / R-8: the owner's real signed-in Codex, scratch project, only threads
// created by this fixture. Keep the full 30 x 5 workload; an assertion failure
// stops at its first decisive violation rather than attempting a green retry.
func TestSCALEHOSTA7ThirtyCodexWorkersFiveClears(t *testing.T) {
	r := newP62Room(t)
	native := r.native(r.work)
	var own struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	raw := native.call("thread/start", map[string]any{"cwd": r.work, "approvalPolicy": "never", "sandbox": "read-only"})
	if e := json.Unmarshal([]byte(raw), &own); e != nil || own.Thread.ID == "" {
		t.Fatalf("fixture person's own native conversation: %s", raw)
	}
	r.threads[own.Thread.ID] = true
	raw = native.call("turn/start", map[string]any{"threadId": own.Thread.ID, "input": []map[string]any{{"type": "text", "text": "Reply OK."}}})
	if strings.HasPrefix(raw, "error:") {
		t.Fatalf("fixture persist person's conversation: %s", raw)
	}
	native.waitMethod("turn/completed", 120*time.Second)
	members := make([]string, 30)
	for i := range members {
		members[i] = r.createCodex(fmt.Sprintf("scale-codex-%02d", i), "auto")
	}
	unarchived := func() map[string]bool {
		out := map[string]bool{}
		cursor := ""
		for {
			p := map[string]any{"limit": 100, "archived": false, "cwd": r.work}
			if cursor != "" {
				p["cursor"] = cursor
			}
			var d struct {
				Data []struct {
					ID  string `json:"id"`
					Cwd string `json:"cwd"`
				} `json:"data"`
				Next *string `json:"nextCursor"`
			}
			raw := native.call("thread/list", p)
			if e := json.Unmarshal([]byte(raw), &d); e != nil {
				t.Fatalf("native list: %s", raw)
			}
			for _, thread := range d.Data {
				if thread.Cwd == r.work {
					out[thread.ID] = true
				}
			}
			if d.Next == nil || *d.Next == "" {
				break
			}
			if *d.Next == cursor {
				t.Fatal("native pagination failed to advance")
			}
			cursor = *d.Next
		}
		return out
	}
	for round := 0; round < 5; round++ {
		for i, member := range members {
			old := r.thread(member)
			r.threads[old] = true
			c := r.run(member, "clear", nil, 200*time.Second)
			if c.State != "done" {
				t.Fatalf("clear round=%d worker=%d: %+v", round, i, c)
			}
			r.noteThread(member)
			fresh := r.thread(member)
			if fresh == old {
				t.Fatalf("clear reused old thread %s", old)
			}
			var archived struct {
				Thread struct {
					ID       string `json:"id"`
					Archived bool   `json:"archived"`
				} `json:"thread"`
			}
			raw := native.call("thread/read", map[string]any{"threadId": old})
			if e := json.Unmarshal([]byte(raw), &archived); e != nil || strings.HasPrefix(raw, "error:") {
				t.Fatalf("read old native thread: %s", raw)
			}
			// thread/list's archived=false filter is the native archive oracle even on
			// app versions whose thread/read record omits an archived flag.
			listed := unarchived()
			if listed[old] {
				t.Fatalf("A-7 round=%d worker=%d old thread %s is still unarchived", round, i, old)
			}
			if len(listed) != 31 || !listed[own.Thread.ID] || !listed[fresh] {
				t.Fatalf("unarchived scratch project threads=%d want 30 workers + person's own; fresh=%t own=%t", len(listed), listed[fresh], listed[own.Thread.ID])
			}
			t.Logf("clear %d/150 done; old %s excluded from unarchived list", round*30+i+1, old)
		}
	}
}
