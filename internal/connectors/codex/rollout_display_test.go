package codex

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

func TestRolloutHistoricalRootIsDisplayOnlyAndKeepsStartTime(t *testing.T) {
	fixture := newRolloutFixture(t)
	started := fixture.record("task_started", "root", "")
	fixture.record("task_started", "child", `,"root_turn_id":"root"`)
	expectActivity(t, fixture.poll(), "unknown", nil)
	expectActivity(t, fixture.observer.display, "busy", &started)
	fixture.record("task_complete", "child", "")
	expectActivity(t, fixture.poll(), "unknown", nil)
	expectActivity(t, fixture.observer.display, "busy", &started)
	ended := fixture.record("task_complete", "root", "")
	expectActivity(t, fixture.poll(), "idle", &ended)
	expectActivity(t, fixture.observer.display, "idle", &ended)
}

func TestRolloutDisplayRetainsObservationOnEvidenceLoss(t *testing.T) {
	for _, failure := range []string{"malformed", "oversized", "missing", "truncated", "unreadable"} {
		t.Run(failure, func(t *testing.T) {
			fixture := newRolloutFixture(t)
			fixture.poll()
			started := fixture.record("task_started", "root", "")
			expectActivity(t, fixture.poll(), "busy", &started)
			switch failure {
			case "malformed":
				fixture.append(`{"type":"event_msg","payload":{"type":"task_complete","turn_id":` + "\n")
			case "oversized":
				fixture.append(`{"type":"event_msg","payload":{"type":"task_complete","text":"` + strings.Repeat("x", rolloutMaxLineBytes) + "\n")
			case "missing":
				if err := os.Remove(fixture.path); err != nil {
					t.Fatal(err)
				}
			case "truncated":
				if err := os.WriteFile(fixture.path, nil, 0600); err != nil {
					t.Fatal(err)
				}
			case "unreadable":
				if err := os.Remove(fixture.path); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(fixture.path, 0700); err != nil {
					t.Fatal(err)
				}
			}
			raw := fixture.poll()
			expectActivity(t, raw, "unknown", nil)
			if raw.ObservedAt != nil {
				t.Fatal("routing retained a dated observation after evidence loss")
			}
			expectActivity(t, fixture.observer.display, "busy", &started)
		})
	}
}

func TestRolloutInvalidHistoricalRootDoesNotInventDisplayEvidence(t *testing.T) {
	fixture := newRolloutFixture(t)
	fixture.append(`{"timestamp":"invalid","type":"event_msg","payload":{"type":"task_started","turn_id":"root"}}` + "\n")
	expectActivity(t, fixture.poll(), "unknown", nil)
	expectActivity(t, fixture.observer.display, "unknown", nil)
	if fixture.observer.display.ObservedAt != nil {
		t.Fatal("invalid history invented an observation time")
	}
}

func TestRolloutLiveChildrenNeverRedateDisplayedRootStart(t *testing.T) {
	fixture := newRolloutFixture(t)
	fixture.poll()
	started := fixture.record("task_started", "root", "")
	fixture.poll()
	fixture.record("task_started", "child", `,"root_turn_id":"root"`)
	fixture.poll()
	expectActivity(t, fixture.observer.display, "busy", &started)
	fixture.record("task_complete", "root", "")
	fixture.poll()
	expectActivity(t, fixture.observer.display, "busy", &started)
	ended := fixture.record("task_complete", "child", "")
	fixture.poll()
	expectActivity(t, fixture.observer.display, "idle", &ended)
	if len(fixture.observer.roots) != 0 {
		t.Fatal("completed roots were retained")
	}
}

func TestRolloutChildWithoutRootDoesNotInventHistoricalBusy(t *testing.T) {
	fixture := newRolloutFixture(t)
	fixture.record("task_started", "child", `,"root_turn_id":"outside-window"`)
	expectActivity(t, fixture.poll(), "unknown", nil)
	expectActivity(t, fixture.observer.display, "unknown", nil)
}

func TestRolloutDatedFailureReplacesDisplayedBusy(t *testing.T) {
	fixture := newRolloutFixture(t)
	fixture.record("task_started", "root", "")
	fixture.poll()
	failed := fixture.record("task_complete", "root", `,"error":{"message":"failed"}`)
	fixture.poll()
	expectActivity(t, fixture.observer.display, "unknown", &failed)
	if fixture.observer.display.Reason == nil || fixture.observer.display.Reason.Code != "unknown_failure" {
		t.Fatal("lost failure reason")
	}
}

func TestCodexPublishesHistoricalBusyButRoutesFromRawEvidence(t *testing.T) {
	fixture := newRolloutFixture(t)
	started := fixture.record("task_started", "root", "")
	wire := newCodexWire()
	room := testSharedCodexRoom(t, wire, nil)
	room.rollout = fixture.observer
	room.refreshRolloutActivity(context.Background())
	if room.nativeActivity.Status != "unknown" || room.nativeActivity.ObservedAt != nil {
		t.Fatalf("historical display leaked into routing: %+v", room.nativeActivity)
	}
	var status nativeActivity
	for _, request := range wire.Requests() {
		if request.Path == "/v1/session/agent-status" {
			var body struct {
				Status     string     `json:"status"`
				ObservedAt *time.Time `json:"observed_at"`
			}
			if err := json.Unmarshal([]byte(request.Body), &body); err != nil {
				t.Fatal(err)
			}
			status.Status, status.ObservedAt = body.Status, body.ObservedAt
		}
	}
	expectActivity(t, status, "busy", &started)
	before := wire.Count("room", "PUT", "/v1/session/agent-status")
	if err := os.Remove(fixture.path); err != nil {
		t.Fatal(err)
	}
	room.rollout.lastPoll = time.Time{}
	room.refreshRolloutActivity(context.Background())
	if room.nativeActivity.Status != "unknown" || wire.Count("room", "PUT", "/v1/session/agent-status") != before {
		t.Fatal("evidence loss changed routing or erased the display publication")
	}
}
