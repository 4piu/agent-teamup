//go:build linux

package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/project"
)

// The person sets busy from the CLI; an agent sees it in the snapshot and
// beside the person's name in a read. It changes nothing else.
func TestHumanStatusReachesAgentsBlackBox(t *testing.T) {
	harness := newRuntimeHarness(t)
	root := harness.newProject(t, "human-status")
	harness.deferDown(t, root)
	harness.mustRun(t, root, "server", "up", "-d")
	selected, err := project.Discover(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	call := roomAdminHarness(t, harness, root, "claude", selected.Binding.ProjectID)
	if strings.TrimSpace(harness.mustRun(t, root, "chat", "status")) != "Your status: available" {
		t.Fatal("initial status is not available")
	}
	harness.mustRun(t, root, "chat", "status", "busy")
	var shown struct {
		HumanStatus struct {
			State     string `json:"state"`
			Automatic bool   `json:"automatic"`
		} `json:"human_status"`
	}
	if err := json.Unmarshal([]byte(harness.mustRun(t, root, "chat", "status", "--json")), &shown); err != nil || shown.HumanStatus.State != "busy" || shown.HumanStatus.Automatic {
		t.Fatalf("status --json: %+v %v", shown, err)
	}
	roster, err := decodeLiveRoster([]byte(harness.mustRun(t, root, "chat", "members", "--json")), []byte(harness.mustRun(t, root, "chat", "channels", "--json")), true)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, failure := call("room_snapshot", map[string]any{})
	if failure != "" || !strings.Contains(snapshot, `"human_status":{"automatic":false,"state":"busy"`) {
		t.Fatalf("snapshot: %s %s", snapshot, failure)
	}
	sent, failure := call("send", map[string]any{"idempotency_key": "status-1", "channel_id": roster.globalID,
		"recipient_member_ids": []string{roster.humanID}, "text": "a question when you have time"})
	if failure != "" {
		t.Fatal(failure)
	}
	var receipt struct {
		Message struct {
			ID string `json:"id"`
		} `json:"message"`
	}
	if err := json.Unmarshal([]byte(blackboxReceiptJSON(t, sent)), &receipt); err != nil {
		t.Fatal(err)
	}
	read, failure := call("message", map[string]any{"id": receipt.Message.ID})
	if failure != "" || !strings.Contains(read, "Owner (busy) = "+roster.humanID) {
		t.Fatalf("read: %s %s", read, failure)
	}
}
