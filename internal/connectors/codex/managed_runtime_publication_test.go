package codex

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/roomtest"
)

func latestManagedRuntimeStatus(t *testing.T, wire *roomtest.Wire) (string, connectorchat.RuntimePatch) {
	t.Helper()
	var status struct {
		Status  string                     `json:"status"`
		Runtime connectorchat.RuntimePatch `json:"runtime"`
	}
	for _, r := range wire.Requests() {
		if r.Path == "/v1/session/agent-status" {
			if r.Intent != "passive" {
				t.Fatalf("status was not passive: %s", r.Intent)
			}
			if err := json.Unmarshal([]byte(r.Body), &status); err != nil {
				t.Fatal(err)
			}
		}
	}
	return status.Status, status.Runtime
}
func TestManagedRuntimePublicationTwoWindowsAndPrimaryOnly(t *testing.T) {
	wire := newCodexWire()
	response := ManagedDriverResponse{NativeThreadID: testThreadID, Outcome: "succeeded", Status: "busy", ObservedAt: managedRuntimeAt, Runtime: json.RawMessage(`{"limits":[` + managedWindowJSON("codex", "primary", "0") + `,` + managedWindowJSON("codex", "secondary", "90") + `],"plan":` + managedPlanJSON + `}`)}
	calls := 0
	driver := codexWakeDriver{execute: func(_ context.Context, method, id, text string) (ManagedDriverResponse, error) {
		calls++
		if method != "codex/status" || id != "" || text != "" {
			t.Error("telemetry started native input")
		}
		return response, nil
	}}
	room := testSharedCodexRoom(t, wire, driver)
	_, initial := latestManagedRuntimeStatus(t, wire)
	if !initial.Empty() {
		t.Fatal("runtime present before event")
	}
	room.refreshNativeActivity(context.Background())
	status, patch := latestManagedRuntimeStatus(t, wire)
	if status != "busy" || len(patch.Limits) != 2 || patch.Plan == nil || patch.Limits[0].UsedPercent != 0 || patch.Limits[0].BucketID != patch.Limits[1].BucketID {
		t.Fatalf("status=%s patch=%+v", status, patch)
	}
	secondaryAt := patch.Limits[1].ObservedAt
	response.Runtime = json.RawMessage(`{"limits":[` + managedWindowJSON("codex", "primary", "1") + `]}`)
	// A later source event is distinct from polling an already cached one.
	response.Runtime = json.RawMessage(stringReplaceAt(string(response.Runtime), "2026-10-15T12:00:01Z"))
	room.lastStatusRefresh = time.Time{}
	room.refreshNativeActivity(context.Background())
	_, patch = latestManagedRuntimeStatus(t, wire)
	if len(patch.Limits) != 2 || patch.Limits[0].UsedPercent != 1 || !patch.Limits[1].ObservedAt.Equal(secondaryAt) {
		t.Fatal("primary-only update lost secondary")
	}
	at := patch.Limits[0].ObservedAt
	room.lastStatusRefresh = time.Time{}
	room.refreshNativeActivity(context.Background())
	_, patch = latestManagedRuntimeStatus(t, wire)
	if !patch.Limits[0].ObservedAt.Equal(at) || calls != 3 {
		t.Fatal("poll redated source")
	}
}
func stringReplaceAt(s, newAt string) string {
	// The fixture's only timestamp at this point is the observation time plus
	// its Unix-zero reset; replace only the source timestamp.
	return strings.ReplaceAll(s, managedRuntimeAt, newAt)
}
func TestManagedRuntimePublicationIndependentFailuresAndCachedRetry(t *testing.T) {
	wire := newCodexWire()
	response := ManagedDriverResponse{NativeThreadID: testThreadID, Outcome: "succeeded", Status: "unknown", Runtime: json.RawMessage(`{"plan":` + managedPlanJSON + `,"limits":[null]}`)}
	var driverErr error
	driver := codexWakeDriver{execute: func(_ context.Context, method, _, _ string) (ManagedDriverResponse, error) {
		if method != "codex/status" {
			t.Error("unexpected native method")
		}
		return response, driverErr
	}}
	room := testSharedCodexRoom(t, wire, driver)
	wire.Set("room", "PUT", "/v1/session/agent-status", roomtest.Reply{Err: errors.New("publication transport failed")})
	room.refreshNativeActivity(context.Background())
	wire.Set("room", "PUT", "/v1/session/agent-status", roomtest.Reply{Status: http.StatusOK, Body: `{}`})
	if err := room.UpdateStatus(connectorchat.Passive(context.Background()), nativeActivity{Status: "unknown"}); err != nil {
		t.Fatal(err)
	}
	_, patch := latestManagedRuntimeStatus(t, wire)
	if patch.Plan == nil || patch.Plan.ObservedAt.Format(time.RFC3339Nano) != managedRuntimeAt {
		t.Fatal("transport failure dropped or redated accepted telemetry")
	}
	response.Status = "busy"
	response.ObservedAt = managedRuntimeAt
	response.Runtime = json.RawMessage(`null`)
	room.lastStatusRefresh = time.Time{}
	room.refreshNativeActivity(context.Background())
	status, patch := latestManagedRuntimeStatus(t, wire)
	if status != "busy" || patch.Plan == nil {
		t.Fatal("malformed runtime suppressed activity or cleared plan")
	}
	driverErr = errors.New("private envelope invalid")
	response.Runtime = json.RawMessage(`{"plan":{"name":"untrusted","source":"s","observed_at":"2026-10-15T12:00:02Z"}}`)
	room.lastStatusRefresh = time.Time{}
	room.refreshNativeActivity(context.Background())
	_, patch = latestManagedRuntimeStatus(t, wire)
	if patch.Plan.Name != "pro" {
		t.Fatal("failed private envelope was trusted")
	}
}
func TestManagedRuntimeLateClosedRoomCannotReachSuccessor(t *testing.T) {
	wire := newCodexWire()
	var captured *localRoom
	driver := codexWakeDriver{execute: func(context.Context, string, string, string) (ManagedDriverResponse, error) {
		captured.Fence()
		return ManagedDriverResponse{NativeThreadID: testThreadID, Outcome: "succeeded", Status: "unknown", Runtime: json.RawMessage(`{"plan":` + managedPlanJSON + `}`)}, nil
	}}
	captured = testSharedCodexRoom(t, wire, driver)
	before := wire.Count("room", "PUT", "/v1/session/agent-status")
	captured.refreshNativeActivity(context.Background())
	if got := wire.Count("room", "PUT", "/v1/session/agent-status"); got != before {
		t.Fatal("closed old Room published late telemetry")
	}
	nextWire := newCodexWire()
	next := testSharedCodexRoom(t, nextWire, fakeManagedDriver{})
	next.refreshNativeActivity(context.Background())
	_, patch := latestManagedRuntimeStatus(t, nextWire)
	if !patch.Empty() {
		t.Fatal("successor inherited old Room data")
	}
}

func TestManagedRuntimeReconnectKeepsObservationTime(t *testing.T) {
	wire := newCodexWire()
	driver := fakeManagedDriver{response: ManagedDriverResponse{NativeThreadID: testThreadID, Outcome: "succeeded", Status: "unknown", Runtime: json.RawMessage(`{"plan":` + managedPlanJSON + `}`)}}
	room := testSharedCodexRoom(t, wire, driver)
	room.refreshNativeActivity(context.Background())
	before := room.SessionGeneration()
	beforePuts := wire.Count("room", "PUT", "/v1/session/agent-status")
	wire.Set("room", "POST", "/v1/sessions/agent", roomtest.Reply{Status: http.StatusCreated,
		Body: `{"room_instructions":` + codexEmptyRoomPolicyJSON + `,"session_handle":"ses_reconnected","session":{"id":"ses_reconnected"},"member":{"id":"` + codexFixtureMember + `","authority_epoch":1}}`})
	// Expiring the logical session does not replace the immutable native driver.
	wire.Set("room", "GET", "/v1/project", roomtest.Reply{Status: http.StatusUnauthorized, Body: `{}`})
	// Managed observation is passive: hand loss to the dormant Probe path,
	// rather than invoking Ensure against the fixture's disabled on-demand mode.
	if err := room.EnsureConnected(connectorchat.Passive(context.Background())); err == nil {
		t.Fatal("expired session unexpectedly succeeded")
	}
	waitCodex(t, func() bool { return room.SessionGeneration() > before && room.Connected() }, "passive fixture did not finish reattaching")
	// Use the existing status/heartbeat publication path without reading the
	// native runtime again. Require a new request after the committed attachment.
	afterAttachPuts := wire.Count("room", "PUT", "/v1/session/agent-status")
	if afterAttachPuts < beforePuts {
		t.Fatal("status history regressed")
	}
	if err := room.UpdateStatus(connectorchat.Passive(context.Background()), nativeActivity{Status: "unknown"}); err != nil {
		t.Fatal(err)
	}
	if wire.Count("room", "PUT", "/v1/session/agent-status") <= afterAttachPuts {
		t.Fatal("no new status publication after reattachment")
	}
	var authentication string
	for _, request := range wire.Requests() {
		if request.Path == "/v1/session/agent-status" {
			authentication = request.Authorization
		}
	}
	if authentication != "TeamupSession ses_reconnected" {
		t.Fatalf("status used previous attachment authentication: %q", authentication)
	}
	_, patch := latestManagedRuntimeStatus(t, wire)
	if patch.Plan == nil || patch.Plan.ObservedAt.Format(time.RFC3339Nano) != managedRuntimeAt {
		t.Fatal("reattachment redated or dropped native observation")
	}
}

// Failures are attempt-scoped: earlier malformed telemetry must not make a
// later dropped item or publication failure silent for the lifetime of a Room.
func TestManagedRuntimeDiagnosticsReportEveryFailedAttempt(t *testing.T) {
	wire := newCodexWire()
	response := ManagedDriverResponse{NativeThreadID: testThreadID, Outcome: "succeeded", Status: "busy", ObservedAt: managedRuntimeAt,
		Runtime: json.RawMessage(`{"plan":` + managedPlanJSON + `,"limits":[null]}`)}
	driver := codexWakeDriver{execute: func(context.Context, string, string, string) (ManagedDriverResponse, error) { return response, nil }}
	room := testSharedCodexRoom(t, wire, driver)
	capture, err := os.CreateTemp(t.TempDir(), "managed-diagnostics-")
	if err != nil {
		t.Fatal(err)
	}
	previous := os.Stderr
	os.Stderr = capture
	defer func() { os.Stderr = previous; _ = capture.Close() }()
	poll := func() { room.lastStatusRefresh = time.Time{}; room.refreshNativeActivity(context.Background()) }
	poll() // Decode failure with a valid plan sibling and valid activity.
	poll() // The same failure remains visible on another poll.
	response.Runtime = json.RawMessage(stringReplaceAt(string(response.Runtime), "2026-10-15T12:00:01Z"))
	wire.Set("room", "PUT", "/v1/session/agent-status", roomtest.Reply{Status: http.StatusInternalServerError,
		Body: `{"error":{"code":"fixture_failure","message":"PRIVATE_TELEMETRY_MUST_NOT_APPEAR"}}`})
	poll() // Decode and runtime publication fail together: exactly one line.
	wire.Set("room", "PUT", "/v1/session/agent-status", roomtest.Reply{Status: http.StatusOK, Body: `{}`})
	response.Runtime = json.RawMessage(`{"plan":` + stringReplaceAt(managedPlanJSON, "2026-10-15T12:00:01Z") + `}`)
	poll() // Clean cached read/status publication: no diagnostic.
	bytes, err := os.ReadFile(capture.Name())
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(bytes)), "\n")
	if len(lines) != 3 {
		t.Fatalf("want one diagnostic per failed attempt and none for clean poll; got %d: %s", len(lines), bytes)
	}
	for _, line := range lines {
		if len(line) > 256 || !strings.Contains(line, "managed Codex runtime") || strings.Contains(line, "PRIVATE_TELEMETRY_MUST_NOT_APPEAR") {
			t.Fatalf("unbounded or sensitive diagnostic: %q", line)
		}
	}
	if !strings.Contains(lines[2], "read_or_decode=true") || !strings.Contains(lines[2], "publication=true") {
		t.Fatalf("combined failure omitted category: %q", lines[2])
	}
	status, patch := latestManagedRuntimeStatus(t, wire)
	if status != "busy" || patch.Plan == nil || patch.Plan.Name != "pro" || patch.Plan.ObservedAt.Format(time.RFC3339Nano) != "2026-10-15T12:00:01Z" {
		t.Fatalf("diagnostics suppressed valid activity/sibling: %s %+v", status, patch)
	}
}
