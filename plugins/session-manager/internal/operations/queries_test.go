package operations

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

type queryFixture struct {
	recoveries    map[string]*store.Recovery
	recoveryCalls *int
	bindings      []store.Binding
	wantAfter     string
	next          string
	err           error
}

func (fixture queryFixture) Get(_ context.Context, id string) (store.Binding, error) {
	for _, binding := range fixture.bindings {
		if binding.ID == id {
			return binding, nil
		}
	}
	return store.Binding{}, store.ErrNotFound
}
func (fixture queryFixture) GetByOrigin(_ context.Context, id string) (store.Binding, error) {
	for _, binding := range fixture.bindings {
		if binding.OriginCommandID == id {
			return binding, nil
		}
	}
	return store.Binding{}, store.ErrNotFound
}
func (fixture queryFixture) List(_ context.Context, after string, _ int) ([]store.Binding, string, error) {
	if fixture.err != nil {
		return nil, "", fixture.err
	}
	if after != fixture.wantAfter {
		return nil, "", errors.New("unexpected cursor")
	}
	return append([]store.Binding(nil), fixture.bindings...), fixture.next, nil
}

func TestInspectProjectsWithoutNativeLocator(t *testing.T) {
	now := time.Date(2026, 9, 20, 21, 0, 0, 0, time.UTC)
	binding := store.Binding{ID: testBinding, OriginCommandID: testCommand, ProfileID: "default", AdapterID: "codex-app-server", AdapterVersion: "0.153.4", SubjectNamespace: "codex", NativeLocator: "secret-thread", Revision: 2, BindingState: "creating", ConversationState: "unknown", ControllerState: "starting", TurnState: "unknown", AttachmentState: "pending", AvailabilityCode: "unverified", CreatedAt: now, UpdatedAt: now}
	fixture := queryFixture{bindings: []store.Binding{binding}}
	id := testBinding
	result, err := Inspect(context.Background(), fixture, InspectInput{BindingID: &id})
	if err != nil || result.BindingID != testBinding || result.NativeConversationID == nil || *result.NativeConversationID != "secret-thread" {
		t.Fatalf("inspect=%+v err=%v", result, err)
	}
	origin := testCommand
	byOrigin, err := Inspect(context.Background(), fixture, InspectInput{OriginCommandID: &origin})
	if err != nil || byOrigin.BindingID != result.BindingID {
		t.Fatalf("origin inspect=%+v err=%v", byOrigin, err)
	}
}

func TestListUsesOpaqueCursorAndNonNullArray(t *testing.T) {
	now := time.Date(2026, 9, 20, 21, 0, 0, 0, time.UTC)
	cursor, err := EncodeCursor(testBinding)
	if err != nil {
		t.Fatal(err)
	}
	member := "mem_0123456789abcdefghjkmnpqrs"
	fixture := queryFixture{wantAfter: testBinding, next: testBinding, bindings: []store.Binding{{ID: testBinding, OriginCommandID: testCommand, ProfileID: "default", MemberID: member, Revision: 3, BindingState: "managed", ConversationState: "available", ControllerState: "ready", TurnState: "idle", AttachmentState: "online", AvailabilityCode: "ready", CreatedAt: now, UpdatedAt: now}}}
	result, err := List(context.Background(), fixture, ListInput{Limit: 1, Cursor: &cursor})
	if err != nil || len(result.Bindings) != 1 || result.Bindings[0].MemberID == nil || *result.Bindings[0].MemberID != member || result.NextCursor == nil || *result.NextCursor == testBinding {
		t.Fatalf("list=%+v err=%v", result, err)
	}
	empty, err := List(context.Background(), queryFixture{}, ListInput{Limit: 50})
	if err != nil || empty.Bindings == nil || len(empty.Bindings) != 0 || empty.NextCursor != nil {
		t.Fatalf("empty=%+v err=%v", empty, err)
	}
}

func TestListProjectsEffectiveSettingsOnlyWhenObserved(t *testing.T) {
	now := time.Date(2026, 9, 20, 21, 0, 0, 0, time.UTC)
	observed := now.Add(time.Minute).Format(time.RFC3339Nano)
	model, effort := "gpt-6.1", "high"
	base := store.Binding{ID: testBinding, OriginCommandID: testCommand, ProfileID: "default", Revision: 3,
		BindingState: "managed", ConversationState: "available", ControllerState: "ready", TurnState: "idle",
		AttachmentState: "online", AvailabilityCode: "ready", CreatedAt: now, UpdatedAt: now}
	withSettings := base
	withSettings.EffectiveSettings = store.Settings{Model: &model, ReasoningEffort: &effort, ObservedAt: &observed}
	result, err := List(context.Background(), queryFixture{bindings: []store.Binding{withSettings, base}}, ListInput{Limit: 2})
	if err != nil || len(result.Bindings) != 2 {
		t.Fatalf("list=%+v err=%v", result, err)
	}
	if got := result.Bindings[0].EffectiveSettings; got == nil || got.Model == nil || *got.Model != model || got.ReasoningEffort == nil || *got.ReasoningEffort != effort || got.ObservedAt != observed {
		t.Fatalf("effective settings=%+v", got)
	}
	encoded, err := json.Marshal(result.Bindings[1])
	if err != nil || bytes.Contains(encoded, []byte(`"effective_settings"`)) {
		t.Fatalf("unset projection=%s err=%v", encoded, err)
	}
}

func TestListOffersSteerOnlyForCodexBindings(t *testing.T) {
	now := time.Date(2026, 9, 20, 21, 0, 0, 0, time.UTC)
	var bindings []store.Binding
	for i, adapter := range []string{"codex-app-server", "claude-code", "opencode-service", "copilot-acp"} {
		bindings = append(bindings, store.Binding{ID: testBinding + string(rune('a'+i)), OriginCommandID: testCommand, ProfileID: "default", AdapterID: adapter,
			Revision: 1, BindingState: "managed", ConversationState: "available", ControllerState: "ready", TurnState: "idle",
			AttachmentState: "online", AvailabilityCode: "ready", CreatedAt: now, UpdatedAt: now})
	}
	result, err := List(context.Background(), queryFixture{bindings: bindings}, ListInput{Limit: 4})
	if err != nil || len(result.Bindings) != 4 {
		t.Fatalf("list=%+v err=%v", result, err)
	}
	for i, binding := range result.Bindings {
		if binding.ConversationCapabilities.Steer != (i == 0) {
			t.Fatalf("binding %d capabilities=%+v", i, binding.ConversationCapabilities)
		}
	}
}

func (fixture queryFixture) BindingRemoval(context.Context, string) (*store.RemovalView, error) {
	return nil, nil
}

func (fixture queryFixture) RecoveryStates(_ context.Context, ids []string) (map[string]*store.Recovery, error) {
	if fixture.recoveryCalls != nil {
		*fixture.recoveryCalls++
	}
	return fixture.recoveries, nil
}

// The list asks for the recovery of its whole page in one call, and a binding without one shows null; inspect carries it
// too. A projection made without the query (a mutation receipt) is null.
func TestListAndInspectCarryTheOutstandingRecoveryFromOneQuery(t *testing.T) {
	now := time.Date(2026, 9, 20, 21, 0, 0, 0, time.UTC)
	other := "bnd_" + strings.Repeat("b", 26)
	failed := &store.Recovery{State: "failed", Code: "provider_unavailable", Summary: "Claude: OAuth session expired", At: now.Format(time.RFC3339Nano)}
	calls := 0
	fixture := queryFixture{recoveryCalls: &calls, recoveries: map[string]*store.Recovery{testBinding: failed}, bindings: []store.Binding{
		{ID: testBinding, OriginCommandID: testCommand, ProfileID: "default", Revision: 3, BindingState: "managed", CreatedAt: now, UpdatedAt: now},
		{ID: other, OriginCommandID: testCommand, ProfileID: "default", Revision: 3, BindingState: "managed", CreatedAt: now, UpdatedAt: now}}}
	list, err := List(context.Background(), fixture, ListInput{Limit: 10})
	if err != nil || calls != 1 || len(list.Bindings) != 2 || list.Bindings[0].Recovery == nil || *list.Bindings[0].Recovery != *failed || list.Bindings[1].Recovery != nil {
		t.Fatalf("list = %+v calls=%d err=%v", list.Bindings, calls, err)
	}
	id := testBinding
	inspected, err := Inspect(context.Background(), fixture, InspectInput{BindingID: &id})
	if err != nil || inspected.Recovery == nil || inspected.Recovery.Summary != failed.Summary {
		t.Fatalf("inspect = %+v err=%v", inspected.Recovery, err)
	}
	if receipt := fixture.bindings[0].Projection(); receipt.Recovery != nil {
		t.Fatalf("a mutation receipt carries a recovery: %+v", receipt.Recovery)
	}
}
