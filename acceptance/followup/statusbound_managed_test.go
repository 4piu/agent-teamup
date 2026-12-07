//go:build acceptance && workerhost

package followup

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Spec STATUSBOUND acceptance (needs the workerhost host stand-ins, like the
// other managed Claude cases).

// callManaged has the fake-claude stand-in call a tool of its connector the way
// the model would, and waits for its answer (at most 70 s).
func (h *managedRealHost) callManaged(tool string, args map[string]any) (text string, failed bool, took time.Duration, err error) {
	h.f.t.Helper()
	id := fmt.Sprintf("%d", time.Now().UnixNano())
	raw, _ := json.Marshal(map[string]any{"tool": tool, "args": args})
	req := filepath.Join(h.records, "call-"+id+".req")
	if werr := os.WriteFile(req+".tmp", raw, 0o600); werr != nil {
		h.f.t.Fatal(werr)
	}
	_ = os.Rename(req+".tmp", req)
	start := time.Now()
	for time.Since(start) < 70*time.Second {
		if data, rerr := os.ReadFile(filepath.Join(h.records, "call-"+id+".res")); rerr == nil {
			var answer struct {
				Text    string `json:"text"`
				IsError bool   `json:"is_error"`
				TookMS  int64  `json:"took_ms"`
				Error   string `json:"error"`
			}
			_ = json.Unmarshal(data, &answer)
			if answer.Error != "" {
				return "", true, time.Duration(answer.TookMS) * time.Millisecond, fmt.Errorf("%s", answer.Error)
			}
			return answer.Text, answer.IsError, time.Duration(answer.TookMS) * time.Millisecond, nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	return "", true, time.Since(start), fmt.Errorf("no answer within 70 s")
}

// A managed Claude worker, the room paused.
func TestStatusboundManagedClaudePausedRoom(t *testing.T) {
	h := newManagedRealHost(t)
	c := h.create("sb-worker", "sonnet", "medium")
	if cmd := h.waitCommand(c.MemberID, c.Command.CommandID, 40*time.Second); cmd.State != "done" {
		t.Fatalf("fixture precondition: the create ends done: %+v", cmd)
	}
	h.waitState(c.MemberID, "running", 30*time.Second)
	if text, failed, _, err := h.callManaged("status", map[string]any{}); err != nil || failed || !connectedText.MatchString(text) {
		t.Fatalf("fixture precondition: the managed connector's status works before the pause: %v %v %q", err, failed, text)
	}
	resume := pauseRoom(t, h.f)
	text, failed, took, err := h.callManaged("status", map[string]any{})
	expectUnreachable(t, "managed Claude Code", text, failed, took, err)
	resume()
	h.f.waitFor(30*time.Second, func() bool {
		text, failed, _, err := h.callManaged("status", map[string]any{})
		return err == nil && !failed && connectedText.MatchString(text)
	}, "STATUSBOUND_PRODUCT_FAILURE: the managed connector's status works again after the room answers")
}
