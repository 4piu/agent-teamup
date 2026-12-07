//go:build acceptance

package followup

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// real native refusal mechanism is an owned SQLite storage failure.
// No app API or promise is substituted. Only this process's soft file-size
// Limit is lowered, after attach; bridge/core limits and data stay unaffected.
func TestIntegrationOpenCodeOwnRejection(t *testing.T) {
	o := newOwnOCOptions(t, ownOCOptions{normalDelay: "0", privateStorage: true})
	var before unix.Rlimit
	if err := unix.Prlimit(o.cmd.Process.Pid, unix.RLIMIT_FSIZE, nil, &before); err != nil {
		t.Fatal(err)
	}
	limited := before
	limited.Cur = 1
	if err := unix.Prlimit(o.cmd.Process.Pid, unix.RLIMIT_FSIZE, &limited, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := unix.Prlimit(o.cmd.Process.Pid, unix.RLIMIT_FSIZE, &before, nil); err != nil {
			t.Errorf("restore owned native limit: %v", err)
		}
	})
	m := o.f.post(o.f.sender(), o.f.channelID(o.operator), o.member, "storage-refusal-real-native-storage-refusal", nil)
	o.f.waitFor(35*time.Second, func() bool { return len(o.observations("mail.land_result")) >= 12 }, "twelve actual native storage refusals return")
	var results []struct {
		Frame struct {
			Payload struct{ BatchID, Outcome, Reason string }
		}
	}
	raw, _ := os.ReadFile(o.frames)
	for _, line := range strings.Split(string(raw), "\n") {
		var frame struct {
			Frame struct {
				Method  string
				Payload json.RawMessage
			}
		}
		if json.Unmarshal([]byte(line), &frame) != nil || frame.Frame.Method != "mail.land_result" {
			continue
		}
		var v struct {
			Frame struct {
				Payload struct{ BatchID, Outcome, Reason string }
			}
		}
		_ = json.Unmarshal([]byte(line), &v)
		results = append(results, v)
	}
	if len(results) < 12 || results[0].Frame.Payload.Outcome != "refused" || results[0].Frame.Payload.Reason == "" {
		t.Fatalf("real native rejection missing: %+v", results)
	}
	if o.seen(m.ID) {
		t.Fatal("native refusal marked mail Seen")
	}
	file := filepath.Join(o.f.project, ".teamup", "logs", "connectors", o.member+".log")
	want := "OpenCode didn't accept the mail: " + results[0].Frame.Payload.Reason + "."
	for _, result := range results {
		if result.Frame.Payload.Outcome != "refused" || result.Frame.Payload.Reason != results[0].Frame.Payload.Reason {
			t.Fatalf("native storage refusal changed: %+v", result)
		}
	}
	var lines []string
	o.f.waitFor(5*time.Second, func() bool {
		b, _ := os.ReadFile(file)
		lines = strings.Split(strings.TrimSpace(string(b)), "\n")
		return len(lines) >= 12 && strings.Contains(string(b), want)
	}, "actual native refusals reach exact diagnostic file")
	info, err := os.Stat(file)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("diagnostic file mode: %v %v", info, err)
	}
	stderr, _ := os.ReadFile(filepath.Join(o.f.root, "bridge-stderr.log"))
	for _, line := range lines {
		stamp, text, ok := strings.Cut(line, " ")
		at, err := time.Parse(time.RFC3339Nano, stamp)
		if !ok || err != nil || at.Location() != time.UTC || text != want || !strings.Contains(string(stderr), line+"\n") {
			t.Fatalf("diagnostic sinks/time/text differ: %q stderr%s", line, stderr)
		}
	}
	// Read status on the same real connected Go bridge. This is explicitly a
	// test-client request, not a claimed native model/tool execution.
	request, _ := json.Marshal(map[string]any{"version": 1, "kind": "request", "id": "integration-storage-refusal-status", "method": "chat.status", "payload": map[string]any{}})
	if err := os.WriteFile(filepath.Join(o.f.root, "read-status.tmp"), request, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(o.f.root, "read-status.tmp"), filepath.Join(o.f.root, "read-status.json")); err != nil {
		t.Fatal(err)
	}
	var status string
	o.f.waitFor(2*time.Second, func() bool {
		raw, _ := os.ReadFile(o.frames)
		for _, line := range strings.Split(string(raw), "\n") {
			var v struct {
				Frame struct {
					ID      string
					Payload json.RawMessage
					Error   json.RawMessage
				}
			}
			if json.Unmarshal([]byte(line), &v) == nil && v.Frame.ID == "integration-storage-refusal-status" && !strings.Contains(line, "chat.status") {
				_ = json.Unmarshal(v.Frame.Payload, &status)
				return status != ""
			}
		}
		return false
	}, "status on the same native connector returns recent diagnostics")
	start := strings.Index(status, "Recent problems:\n")
	if start < 0 {
		t.Fatalf("status missing diagnostic heading: %s", status)
	}
	recent := strings.TrimSpace(strings.TrimPrefix(status[start:], "Recent problems:\n"))
	if i := strings.Index(recent, "\n\n#"); i >= 0 {
		recent = recent[:i]
	}
	_ = os.WriteFile(filepath.Join(o.f.root, "status.txt"), []byte(status), 0600)
	last := -1
	for i := len(lines) - 1; i >= len(lines)-10; i-- {
		position := strings.Index(recent, lines[i])
		if position <= last {
			t.Fatalf("status lost or reordered newest-ten diagnostic line %q; Recent problems=%q", lines[i], recent)
		}
		last = position
	}
	for _, line := range lines[:len(lines)-10] {
		if strings.Contains(recent, line) {
			t.Fatalf("status retained history older than last10: %q", line)
		}
	}
	if o.seen(m.ID) {
		t.Fatal("repeated refusals marked mail Seen")
	}
	roomMessages, roomRaw, _ := o.f.listMessages(o.operator, 100)
	if len(roomMessages) != 1 || roomMessages[0].ID != m.ID || strings.Contains(roomRaw, want) {
		t.Fatalf("diagnostics leaked into room: %s", roomRaw)
	}
	code, inbox := o.request("GET", "/api/session/"+o.session+"/inbox", nil)
	if code != 200 || strings.Contains(string(inbox), "Failed to execute statement") {
		t.Fatalf("diagnostics leaked into native inbox: %d %s", code, inbox)
	}
	var native struct{ Data []struct{ ID string } }
	if json.Unmarshal(inbox, &native) != nil || len(native.Data) != 1 || native.Data[0].ID != "msg_integration_attach00000000" {
		t.Fatalf("rejected native mail or diagnostics injected: %s", inbox)
	}
	_ = os.WriteFile(filepath.Join(o.f.root, "inbox-final.json"), inbox, 0600)
	_ = os.WriteFile(filepath.Join(o.f.root, "room-messages.txt"), []byte(roomRaw), 0600)
	t.Logf("%d actual native refusals; exact0600 member log/RFC3339UTC/stderr, status last10 newestfirst, not Seen; no room/native injection; native reason%q", len(results), results[0].Frame.Payload.Reason)
}
