package claude

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

var goldenRuntimeAt = time.Date(2026, 10, 15, 12, 0, 0, 123456789, time.UTC)

// The session manager encodes the status response it serves into its own
// copy of this file; core decodes the same bytes into this patch.
func TestDriverRuntimeGoldenDecode(t *testing.T) {
	golden, err := os.ReadFile(filepath.Join("testdata", "status-runtime.golden.json"))
	if err != nil {
		t.Fatal(err)
	}
	var response DriverResponse
	if err := readDriverFrame(bufio.NewReader(bytes.NewReader(golden)), &response); err != nil {
		t.Fatalf("strict decode of the golden response: %v", err)
	}
	patch, dropped := decodeDriverRuntime(response.Runtime)
	version, window := "2.1.288", int64(200000)
	want := connectorchat.RuntimePatch{
		Harness:     &connectorchat.RuntimeHarness{ID: "claude", Version: &version, ObservedAt: goldenRuntimeAt, Source: "claude.stream"},
		Model:       &connectorchat.RuntimeModel{ID: "claude-haiku-4-5-20251001", ObservedAt: goldenRuntimeAt.Add(time.Second), Source: "claude.stream"},
		Context:     &connectorchat.RuntimeContext{UsedTokens: 44406, WindowTokens: &window, ObservedAt: goldenRuntimeAt.Add(2 * time.Second), Source: "claude.stream"},
		SessionCost: &connectorchat.RuntimeSessionCost{USD: 0.024095199999999997, ObservedAt: goldenRuntimeAt.Add(2 * time.Second), Source: "claude.stream"},
	}
	got, _ := json.Marshal(patch)
	expected, _ := json.Marshal(want)
	if dropped != nil || !bytes.Equal(got, expected) {
		t.Fatalf("decoded %s (dropped %v), want %s", got, dropped, expected)
	}
}

// The two golden copies are the same bytes, so the plugin's encoding and
// core's decoding are pinned to one wire form.
func TestDriverRuntimeGoldenCopiesAreIdentical(t *testing.T) {
	core, err := os.ReadFile(filepath.Join("testdata", "status-runtime.golden.json"))
	if err != nil {
		t.Fatal(err)
	}
	plugin, err := os.ReadFile(filepath.Join("..", "..", "..", "plugins", "session-manager", "internal", "claudedriver", "testdata", "status-runtime.golden.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(core, plugin) {
		t.Fatalf("golden copies differ:\ncore   %s\nplugin %s", core, plugin)
	}
}

// A core without the runtime field refuses the new response: the planned
// breaking change, so core and session manager update together.
func TestDriverRuntimeOldDecoderRefusesTheResponse(t *testing.T) {
	golden, err := os.ReadFile(filepath.Join("testdata", "status-runtime.golden.json"))
	if err != nil {
		t.Fatal(err)
	}
	var old struct {
		Version         int    `json:"version"`
		InputID         string `json:"input_id,omitempty"`
		CommandUUID     string `json:"command_uuid,omitempty"`
		NativeSessionID string `json:"native_session_id,omitempty"`
		Outcome         string `json:"outcome"`
		Code            string `json:"code,omitempty"`
		Summary         string `json:"summary,omitempty"`
		ReceiptState    string `json:"receipt_state,omitempty"`
		ManagedContext  any    `json:"managed_context,omitempty"`
		Status          string `json:"status,omitempty"`
		ObservedAt      string `json:"observed_at,omitempty"`
	}
	if err := readDriverFrame(bufio.NewReader(bytes.NewReader(golden)), &old); err == nil {
		t.Fatal("a decoder without runtime accepted the new response")
	}
}

// An unknown key or a non-object drops the whole runtime; a wrong type, an
// overflow or a failed validation drops that item alone.
func TestDriverRuntimeIsolatedDecoding(t *testing.T) {
	at := goldenRuntimeAt.Format(time.RFC3339Nano)
	good := `"model":{"id":"m","effort":null,"observed_at":"` + at + `","source":"claude.stream"}`
	for _, raw := range []string{`[]`, `"x"`, `7`, `null`, `{` + good + `,"limits":[]}`, `{` + good + `,"extra":1}`} {
		if patch, err := decodeDriverRuntime(json.RawMessage(raw)); err == nil || !patch.Empty() {
			t.Errorf("runtime %s = %+v, %v", raw, patch, err)
		}
	}
	for name, bad := range map[string]string{
		"wrong type":    `"context":{"used_tokens":"1","window_tokens":null,"observed_at":"` + at + `","source":"claude.stream"}`,
		"overflow":      `"context":{"used_tokens":99999999999999999999,"window_tokens":null,"observed_at":"` + at + `","source":"claude.stream"}`,
		"negative":      `"context":{"used_tokens":-1,"window_tokens":null,"observed_at":"` + at + `","source":"claude.stream"}`,
		"unknown field": `"session_cost":{"usd":1,"observed_at":"` + at + `","source":"claude.stream","currency":"usd"}`,
		"no time":       `"harness":{"id":"claude","version":null,"observed_at":"0001-01-01T00:00:00Z","source":"claude.stream"}`,
	} {
		patch, err := decodeDriverRuntime(json.RawMessage(`{` + good + `,` + bad + `}`))
		if err == nil || patch.Model == nil || patch.Model.ID != "m" || patch.Context != nil || patch.SessionCost != nil || patch.Harness != nil {
			t.Errorf("%s: patch %+v, err %v", name, patch, err)
		}
	}
	if patch, err := decodeDriverRuntime(nil); err != nil || !patch.Empty() {
		t.Fatalf("no runtime = %+v, %v", patch, err)
	}
}

// Only a status response may carry runtime.
func TestDriverRuntimeRefusedOutsideStatus(t *testing.T) {
	runtime := json.RawMessage(`{}`)
	queued := DriverResponse{Version: driverProtocolVersion, InputID: "inp_0", CommandUUID: "c", NativeSessionID: testSessionID, Outcome: "succeeded", ReceiptState: "queued", Runtime: runtime}
	if err := validateDriverResponse(queued, "inp_0", "c", testSessionID); err == nil || !strings.Contains(err.Error(), "runtime") {
		t.Fatalf("a delivery response with runtime = %v", err)
	}
	queued.Runtime = nil
	if err := validateDriverResponse(queued, "inp_0", "c", testSessionID); err != nil {
		t.Fatalf("a plain delivery response = %v", err)
	}
}

// The follower publishes the activity and passes the runtime to the room,
// whose merge keeps only newer items; a dropped item is reported once and
// never blocks the activity or its siblings.
func TestManagedClaudeFollowerPublishesRuntime(t *testing.T) {
	room := &runtimeRoom{deliveryRoom: newDeliveryRoomFor(testSessionID, "mem_claude"), patches: make(chan connectorchat.RuntimePatch, 64)}
	model := &connectorchat.RuntimeModel{ID: "claude-haiku-4-5-20251001", ObservedAt: goldenRuntimeAt, Source: "claude.stream"}
	driver := &statusDriver{status: "idle", runtime: connectorchat.RuntimePatch{Model: model}, dropped: errors.New("managed Claude runtime context: bad")}
	connector, err := NewManagedConnectorWithDriver(context.Background(), testSessionID, func(context.Context, string) (Room, error) { return room, nil }, driver)
	if err != nil {
		t.Fatal(err)
	}
	connector.statusEvery = 20 * time.Millisecond
	var diagnostics bytes.Buffer
	writer := &lockedWriter{writer: &diagnostics}
	connector.diagnostics = writer
	client := connectTestMCP(t, connector)
	if attached := callTool(t, client, "attach", map[string]any{"native_subject": testSessionID}); attached.IsError {
		t.Fatalf("attach = %+v", attached)
	}
	var cache connectorchat.RuntimePatch
	changes := 0
	for reads := 0; reads < 3; reads++ {
		select {
		case patch := <-room.patches:
			if patch.Model == nil || patch.Model.ID != model.ID || patch.Context != nil {
				t.Fatalf("patch = %+v", patch)
			}
			var changed bool
			if cache, changed = cache.Merge(patch); changed {
				changes++
			}
		case <-time.After(5 * time.Second):
			t.Fatal("no runtime published")
		}
	}
	if changes != 1 {
		t.Fatalf("repeated reads changed the room's runtime %d times", changes)
	}
	if got := room.statusValues(); len(got) == 0 || got[0] != "idle" {
		t.Fatalf("activity = %v", got)
	}
	if err := connector.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	writer.mu.Lock()
	defer writer.mu.Unlock()
	if strings.Count(diagnostics.String(), "managed Claude runtime not published") != 1 {
		t.Fatalf("diagnostics = %q", diagnostics.String())
	}
}

// A runtime problem is written once while it lasts; after a clean read the
// same problem is written again.
func TestRuntimeProblemIsReportedAgainAfterARecovery(t *testing.T) {
	var diagnostics bytes.Buffer
	connector := &Connector{diagnostics: &diagnostics}
	problem := errors.New("managed Claude runtime context: bad")
	for _, err := range []error{problem, problem, nil, problem} {
		connector.reportRuntimeProblem(err)
	}
	if got := strings.Count(diagnostics.String(), "managed Claude runtime not published: managed Claude runtime context: bad"); got != 2 {
		t.Fatalf("diagnostics = %q", diagnostics.String())
	}
}

// A null or missing number is never read as zero: the item is dropped, and
// its siblings and the activity still publish through the status read.
func TestDriverRuntimeNullOrMissingNumberDropsOnlyItsItem(t *testing.T) {
	at := goldenRuntimeAt.Format(time.RFC3339Nano)
	good := `"model":{"id":"m","effort":null,"observed_at":"` + at + `","source":"claude.stream"}`
	for name, bad := range map[string]string{
		"usd null":            `"session_cost":{"usd":null,"observed_at":"` + at + `","source":"claude.stream"}`,
		"usd missing":         `"session_cost":{"observed_at":"` + at + `","source":"claude.stream"}`,
		"used_tokens null":    `"context":{"used_tokens":null,"window_tokens":null,"observed_at":"` + at + `","source":"claude.stream"}`,
		"used_tokens missing": `"context":{"window_tokens":200000,"observed_at":"` + at + `","source":"claude.stream"}`,
	} {
		raw := json.RawMessage(`{` + good + `,` + bad + `}`)
		path, _, closeServer := startDriverServer(t, func(map[string]any) DriverResponse {
			return DriverResponse{Version: driverProtocolVersion, NativeSessionID: testSessionID, Outcome: "succeeded", Status: "busy", ObservedAt: at, Runtime: raw}
		})
		client, err := NewDriverClient(path, testBindingID, testSessionID)
		if err != nil {
			t.Fatal(err)
		}
		status, err := client.Status(context.Background())
		closeServer()
		if err != nil || status.Activity.Status != "busy" {
			t.Errorf("%s: activity %+v, %v", name, status.Activity, err)
			continue
		}
		patch := status.Runtime
		if status.Dropped == nil || patch.Model == nil || patch.Model.ID != "m" || patch.Context != nil || patch.SessionCost != nil {
			t.Errorf("%s: patch %+v (context %+v, cost %+v), dropped %v", name, patch, patch.Context, patch.SessionCost, status.Dropped)
		}
	}
}
