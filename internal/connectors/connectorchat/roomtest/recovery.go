package roomtest

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
	"github.com/4piu/agent-teamup/internal/settings"
)

var recoveryPin = connectorchat.PinnedMember{MemberID: "mem_00000000000000000000000004", AuthorityEpoch: 4}

func bootstrapReply(pin connectorchat.PinnedMember) Reply {
	snapshot, _ := settings.NewSnapshot(settings.Defaults())
	data, _ := json.Marshal(map[string]any{"session_handle": "ses_new", "member": map[string]any{"id": pin.MemberID, "authority_epoch": pin.AuthorityEpoch}, "channel_ids": []string{}, "instructions": []connectorchat.Instruction{}, "room_instructions": fixtureRoomPolicy(), "settings": snapshot})
	return Reply{Status: 201, Body: string(data)}
}

func recoveryFixture(t *testing.T, factory Factory) *fixture {
	t.Helper()
	fixture := makeFixture(t, factory, true)
	fixture.SetPin(recoveryPin)
	fixture.wire.Set("new", "POST", "/v1/sessions/agent", bootstrapReply(recoveryPin))
	return fixture
}

func awaitState(t *testing.T, what string, condition func() bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for !condition() {
		select {
		case <-ctx.Done():
			t.Fatalf("%s did not complete", what)
		case <-ticker.C:
		}
	}
}

func assertIdentity(t *testing.T, fixture *fixture) {
	t.Helper()
	if fixture.Pin() != recoveryPin || fixture.Incarnation() != recoveryPin {
		t.Fatalf("identity changed: pin=%+v attachment=%+v", fixture.Pin(), fixture.Incarnation())
	}
}

func assertPassive(t *testing.T, fixture *fixture) {
	t.Helper()
	for _, intent := range fixture.wire.Discoveries() {
		if intent != connectorchat.IntentPassive {
			t.Fatalf("background discovery intent = %q", intent)
		}
	}
	for _, request := range fixture.wire.Requests() {
		// Cleanup has its own bounded context. The server always treats DELETE
		// session as passive; it is not a discover/bootstrap authority.
		if request.Method != "DELETE" && request.Intent != connectorchat.IntentPassive {
			t.Fatalf("background request intent = %+v", request)
		}
		if request.Path == "/v1/sessions/agent" {
			var body struct {
				Pin connectorchat.PinnedMember `json:"pinned_member"`
			}
			if err := json.Unmarshal([]byte(request.Body), &body); err != nil || body.Pin != recoveryPin {
				t.Fatalf("bootstrap lost the pin: %s (%v)", request.Body, err)
			}
		}
	}
}

// RunRecovery is the shared behavior contract for the three real room engines.
// The fixture replaces only runtime discovery and HTTP, not establish, dormant,
// generation/pin validation, retry pacing, fencing or Close.
func RunRecovery(t *testing.T, factory Factory, sentinels Sentinels) {
	t.Helper()
	t.Run("ordinary_intent", func(t *testing.T) {
		fixture := recoveryFixture(t, factory)
		for _, ctx := range []context.Context{context.Background(), connectorchat.Passive(context.Background())} {
			if err := fixture.Call(ctx); err != nil {
				t.Fatal(err)
			}
		}
		requests := fixture.wire.Requests()
		if len(requests) != 2 || requests[0].Intent != connectorchat.IntentUse || requests[1].Intent != connectorchat.IntentPassive || len(fixture.wire.Discoveries()) != 0 {
			t.Fatalf("ordinary calls = %+v, discoveries=%v", requests, fixture.wire.Discoveries())
		}
	})

	for _, failure := range []struct {
		name  string
		reply Reply
	}{
		{"unauthenticated", Unauthorized()},
		{"draining", Reply{Status: 503, Body: `{"error":{"code":"not_admitted_draining"}}`}},
		{"transport", Reply{Err: errors.New("connection reset")}},
	} {
		t.Run("dormant/"+failure.name, func(t *testing.T) {
			fixture := recoveryFixture(t, factory)
			fixture.wire.Set("old", "GET", "/v1/project", failure.reply)
			if err := fixture.Call(connectorchat.Passive(context.Background())); err == nil {
				t.Fatal("lost contact succeeded")
			}
			if fixture.Connected() || len(fixture.wire.Discoveries()) != 0 {
				t.Fatal("passive request reattached inline")
			}
			gate := fixture.wire.Gate()
			fixture.wire.SetDiscovery(Reply{Err: runtimecore.ErrNotRunning, Gate: gate})
			done := fixture.StartDormant()
			Await(t, gate.Entered, "dormant probe")
			// Same endpoint/client after a transient loss, or server return:
			// there is no descriptor change for the loop to rely on.
			fixture.wire.SetDiscovery(Reply{})
			gate.Release()
			awaitState(t, "passive session commit", func() bool { return fixture.Connected() && fixture.Generation() == 2 })
			assertIdentity(t, fixture)
			assertPassive(t, fixture)
			if len(fixture.wire.Discoveries()) < 2 || fixture.wire.Count("new", "POST", "/v1/sessions/agent") != 1 {
				t.Fatal("probe did not retry exactly one bootstrap")
			}
			if err := fixture.Close(context.Background()); err != nil {
				t.Fatal(err)
			}
			Await(t, done, "dormant exit")
		})
	}

	t.Run("use_after_failed_passive_probes", func(t *testing.T) {
		fixture := recoveryFixture(t, factory)
		fixture.wire.SetDiscovery(Reply{Err: runtimecore.ErrNotRunning})
		for range 4 {
			if err := fixture.Establish(connectorchat.Passive(context.Background())); !errors.Is(err, runtimecore.ErrNotRunning) {
				t.Fatalf("probe = %v", err)
			}
		}
		fixture.wire.SetDiscovery(Reply{})
		fixture.wire.Set("old", "GET", "/v1/project", Unauthorized())
		if err := fixture.Call(context.Background()); err != nil {
			t.Fatalf("failed passive probes paced a use: %v", err)
		}
		intents := fixture.wire.Discoveries()
		if len(intents) != 5 || intents[4] != connectorchat.IntentUse {
			t.Fatalf("use discovery = %v", intents)
		}
		assertIdentity(t, fixture)
		if fixture.Generation() != 2 || !fixture.Connected() {
			t.Fatal("use did not install a fresh session")
		}
	})

	t.Run("failed_use_is_paced_but_passive_recovery_is_not", func(t *testing.T) {
		fixture := recoveryFixture(t, factory)
		fixture.wire.Set("old", "GET", "/v1/project", Unauthorized())
		fixture.wire.SetDiscovery(Reply{Err: runtimecore.ErrNotRunning})
		if err := fixture.Call(context.Background()); err == nil {
			t.Fatal("failed use succeeded")
		}
		if !fixture.RetryScheduled() || len(fixture.wire.Discoveries()) != 1 {
			t.Fatal("failed use did not schedule bounded retry pacing")
		}
		fixture.wire.SetDiscovery(Reply{})
		if err := fixture.Establish(connectorchat.Passive(context.Background())); err != nil {
			t.Fatalf("passive recovery was paced by a failed use: %v", err)
		}
		if fixture.Generation() != 2 || !fixture.Connected() {
			t.Fatal("passive recovery did not commit")
		}
		if fixture.RetryScheduled() {
			t.Fatal("successful recovery retained failed-use pacing")
		}
		assertIdentity(t, fixture)
	})

	for _, mismatch := range []struct {
		name string
		pin  connectorchat.PinnedMember
	}{
		{"member", connectorchat.PinnedMember{MemberID: "mem_00000000000000000000000000", AuthorityEpoch: recoveryPin.AuthorityEpoch}},
		{"epoch", connectorchat.PinnedMember{MemberID: recoveryPin.MemberID, AuthorityEpoch: recoveryPin.AuthorityEpoch + 1}},
	} {
		t.Run("pin/"+mismatch.name, func(t *testing.T) {
			fixture := recoveryFixture(t, factory)
			fixture.wire.Set("new", "POST", "/v1/sessions/agent", bootstrapReply(mismatch.pin))
			if err := fixture.Establish(connectorchat.Passive(context.Background())); !errors.Is(err, connectorchat.ErrPinConflict) {
				t.Fatalf("replacement accepted: %v", err)
			}
			assertIdentity(t, fixture)
			if fixture.Generation() != 1 || fixture.Handle() != "ses_old" || fixture.wire.Count("new", "DELETE", "/v1/session") != 1 {
				t.Fatal("replacement installed or not cleaned")
			}
			if fixture.wire.Count("new", "PUT", "/v1/session/agent-status") != 0 || fixture.wire.Count("new", "GET", "/v1/snapshot") != 0 {
				t.Fatal("replacement used before pin validation")
			}
		})
	}

	t.Run("generation_serializes_replacements", func(t *testing.T) {
		fixture := recoveryFixture(t, factory)
		gate := fixture.wire.Gate()
		reply := bootstrapReply(recoveryPin)
		reply.Gate = gate
		fixture.wire.Set("new", "POST", "/v1/sessions/agent", reply)
		generation := fixture.Generation()
		operation := func() error {
			return fixture.EstablishObserved(connectorchat.Passive(context.Background()), generation)
		}
		first := fixture.async(operation)
		Await(t, gate.Entered, "first replacement")
		second := fixture.async(operation)
		gate.Release()
		for _, result := range []<-chan error{first, second} {
			if err := receive(t, result); err != nil {
				t.Fatal(err)
			}
		}
		// An already stale caller must also perform no discovery or bootstrap.
		if err := operation(); err != nil {
			t.Fatal(err)
		}
		if fixture.Generation() != generation+1 || len(fixture.wire.Discoveries()) != 1 || fixture.wire.Count("new", "POST", "/v1/sessions/agent") != 1 {
			t.Fatal("stale generation replaced the replacement")
		}
		assertIdentity(t, fixture)
	})

	for _, refusal := range []struct {
		code  string
		cause error
	}{
		{"not_enrolled", sentinels.NotEnrolled}, {"member_dismissed", sentinels.Dismissed}, {"managed_owned", sentinels.ManagedOwned},
	} {
		t.Run("dormant_refusal/"+refusal.code, func(t *testing.T) {
			fixture := recoveryFixture(t, factory)
			fixture.wire.Set("old", "GET", "/v1/project", Unauthorized())
			fixture.wire.Set("new", "POST", "/v1/sessions/agent", Refusal(refusal.code))
			_ = fixture.Call(connectorchat.Passive(context.Background()))
			done := fixture.StartDormant()
			Await(t, done, "refused dormant loop exit")
			if err := fixture.Close(context.Background()); err != nil {
				t.Fatal(err)
			}
			if !errors.Is(fixture.Cause(), refusal.cause) || fixture.Connected() {
				t.Fatal("refusal lost")
			}
			before := len(fixture.wire.Discoveries())
			if err := fixture.Establish(connectorchat.Passive(context.Background())); !fixture.Closed(err) {
				t.Fatalf("fenced establish = %v", err)
			}
			if before != 1 || len(fixture.wire.Discoveries()) != before || fixture.wire.Count("old", "DELETE", "/v1/session") != 1 {
				t.Fatal("refusal retried or cleanup not settled")
			}
			assertIdentity(t, fixture)
		})
	}

	t.Run("close_during_dormant_probe", func(t *testing.T) {
		fixture := recoveryFixture(t, factory)
		fixture.wire.Set("old", "GET", "/v1/project", Unauthorized())
		_ = fixture.Call(connectorchat.Passive(context.Background()))
		gate := fixture.wire.Gate()
		fixture.wire.SetDiscovery(Reply{Gate: gate})
		done := fixture.StartDormant()
		Await(t, gate.Entered, "blocked dormant probe")
		closed := fixture.async(func() error { return fixture.Close(context.Background()) })
		// Cancellation begins Close, but a bootstrap may still commit before
		// Close installs its fence and then be captured by Close for deletion.
		// Release only after the fence to test the late-commit prohibition.
		Await(t, fixture.Fenced(), "Close fence")
		gate.Release()
		if err := receive(t, closed); err != nil {
			t.Fatal(err)
		}
		Await(t, done, "late probe exit")
		assertIdentity(t, fixture)
		if fixture.Connected() || fixture.Handle() == "ses_new" || fixture.Generation() != 1 {
			t.Fatal("late probe resurrected room")
		}
		if fixture.wire.Count("new", "DELETE", "/v1/session") != 1 {
			t.Fatal("late session not cleaned once")
		}
	})
}
