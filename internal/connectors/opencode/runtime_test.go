package opencode

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

// sessionRuntime is the plugin's payload for the pinned OpenCode 2.0.22
// Session.Info (AT-26 evidence 3496ab3, session-after-1.json).
const sessionRuntime = `{"observed_at":"2026-10-15T13:50:13.077Z","model_id":"anthropic/claude-haiku-4-5-20251001","variant":"default","cost_usd":0.0144714}`

func TestDecodeRuntimeShapeAndRefusals(t *testing.T) {
	patch, err := decodeRuntime(json.RawMessage(sessionRuntime))
	at := time.Date(2026, 10, 15, 13, 50, 13, 77000000, time.UTC)
	if err != nil || patch.Model == nil || patch.Model.ID != "anthropic/claude-haiku-4-5-20251001" || patch.Model.Effort == nil || *patch.Model.Effort != "default" ||
		!patch.Model.ObservedAt.Equal(at) || patch.Model.Source != "opencode.session" ||
		patch.SessionCost == nil || patch.SessionCost.USD != 0.0144714 || patch.SessionCost.Source != "opencode.session" ||
		patch.Context != nil || patch.Harness != nil || len(patch.Limits) != 0 {
		t.Fatalf("patch = %+v, %v", patch, err)
	}
	// What the session lacks is null and its item is absent, never zero.
	if patch, err := decodeRuntime(json.RawMessage(`{"observed_at":"2026-10-15T13:50:13Z","model_id":null,"variant":null,"cost_usd":null}`)); err != nil || !patch.Empty() {
		t.Fatalf("all null = %+v, %v", patch, err)
	}
	if patch, err := decodeRuntime(json.RawMessage(`{"observed_at":"2026-10-15T13:50:13Z","model_id":"p/m","variant":null,"cost_usd":null}`)); err != nil || patch.Model.Effort != nil || patch.SessionCost != nil {
		t.Fatalf("model only = %+v, %v", patch, err)
	}
	for name, payload := range map[string]string{
		"missing key":   `{"observed_at":"2026-10-15T13:50:13Z","model_id":null,"variant":null}`,
		"unknown key":   `{"observed_at":"2026-10-15T13:50:13Z","model_id":null,"variant":null,"cost_usd":null,"tokens":{}}`,
		"null time":     `{"observed_at":null,"model_id":null,"variant":null,"cost_usd":null}`,
		"bad time":      `{"observed_at":"now","model_id":null,"variant":null,"cost_usd":null}`,
		"wrong type":    `{"observed_at":"2026-10-15T13:50:13Z","model_id":7,"variant":null,"cost_usd":null}`,
		"quoted cost":   `{"observed_at":"2026-10-15T13:50:13Z","model_id":null,"variant":null,"cost_usd":"1"}`,
		"overflow":      `{"observed_at":"2026-10-15T13:50:13Z","model_id":null,"variant":null,"cost_usd":1e999}`,
		"negative cost": `{"observed_at":"2026-10-15T13:50:13Z","model_id":null,"variant":null,"cost_usd":-1}`,
		"long model":    `{"observed_at":"2026-10-15T13:50:13Z","model_id":"` + strings.Repeat("m", 129) + `","variant":null,"cost_usd":null}`,
		"not object":    `[]`,
	} {
		if _, err := decodeRuntime(json.RawMessage(payload)); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	// The bridge's payload bound applies to the whole frame.
	oversized := `{"observed_at":"2026-10-15T13:50:13Z","model_id":"` + strings.Repeat("m", maximumPayloadBytes) + `","variant":null,"cost_usd":null}`
	if _, err := decodeRuntime(json.RawMessage(oversized)); err == nil {
		t.Fatal("an oversized payload was accepted")
	}
}

// The managed bridge passes the session's read to the room.
func TestManagedBridgePublishesSessionRuntime(t *testing.T) {
	room := newPersistentFakeRoom(connectorchat.Attachment{})
	bridge := &managedBridge{room: room}
	value, err := bridge.dispatch(context.Background(), "session.runtime", json.RawMessage(sessionRuntime))
	if err != nil || value.(map[string]any)["recorded"] != true {
		t.Fatalf("dispatch = %v, %v", value, err)
	}
	if _, err := bridge.dispatch(context.Background(), "session.runtime", json.RawMessage(`{"kind":"working"}`)); err == nil {
		t.Fatal("a malformed runtime was accepted")
	}
	room.mu.Lock()
	defer room.mu.Unlock()
	if len(room.runtimes) != 1 || room.runtimes[0].Model == nil || room.runtimes[0].SessionCost == nil {
		t.Fatalf("runtimes = %+v", room.runtimes)
	}
}

// BYOC records through the already-active, unfenced attachment only, and
// never attaches for telemetry.
func TestOwnerRuntimeUsesOnlyTheActiveAttachment(t *testing.T) {
	owner, fixture := newOwnerFixture(t, true)
	if value, err := ownerCall(t, owner, "session.runtime", sessionRuntime); err != nil || value["recorded"] != false {
		t.Fatalf("no attachment = %v, %v", value, err)
	}
	if fixture.buildCount() != 0 {
		t.Fatalf("telemetry attached: builds=%d", fixture.buildCount())
	}
	if _, err := ownerCall(t, owner, "session.runtime", `{"observed_at":null}`); err == nil {
		t.Fatal("a malformed runtime was accepted")
	}
	if value := mustJoin(t, owner, "runtime-join"); value["outcome"] != "joined_ready" {
		t.Fatalf("join = %v", value)
	}
	builds := fixture.buildCount()
	if value, err := ownerCall(t, owner, "session.runtime", sessionRuntime); err != nil || value["recorded"] != true {
		t.Fatalf("active attachment = %v, %v", value, err)
	}
	fixture.mu.Lock()
	room := fixture.rooms[len(fixture.rooms)-1]
	fixture.mu.Unlock()
	room.mu.Lock()
	recorded := len(room.runtimes)
	room.mu.Unlock()
	if recorded != 1 {
		t.Fatalf("runtimes = %d", recorded)
	}
	// A fenced attachment records nothing and builds no new room.
	room.fenceWith(nil)
	if value, err := ownerCall(t, owner, "session.runtime", sessionRuntime); err != nil || value["recorded"] != false {
		t.Fatalf("fenced attachment = %v, %v", value, err)
	}
	if fixture.buildCount() != builds {
		t.Fatalf("telemetry attached after the fence: builds %d -> %d", builds, fixture.buildCount())
	}
}
