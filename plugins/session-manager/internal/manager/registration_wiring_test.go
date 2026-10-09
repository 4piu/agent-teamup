package manager

import (
	"context"
	"errors"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

type registrationTrace struct {
	BindingRegistrationClient
	confirmed int
	requests  int
	reject    bool
}

func (c *registrationTrace) RegisterBinding(ctx context.Context, r teamup.BindingRegistration) (teamup.BindingRegistrationResult, error) {
	c.requests++
	if c.reject {
		return teamup.BindingRegistrationResult{}, errors.New("registration unavailable")
	}
	result, err := c.BindingRegistrationClient.RegisterBinding(ctx, r)
	if err == nil && r.Mode == "confirm" {
		c.confirmed++
	}
	return result, err
}

func registrationRouteFixture(t *testing.T, route string) (*NativeManager, string, string, func(func(any))) {
	t.Helper()
	switch route {
	case "codex":
		m, _, r := nativeManagerFixture(t)
		return m, "default", nativeThread, func(f func(any)) { old := r.onLaunch; r.onLaunch = func(c any) { f(c); old(c) } }
	case "claude":
		m, _, r := claudeManagerFixture(t)
		return m, "claude", "", func(f func(any)) { old := r.onLaunch; r.onLaunch = func(c any) { f(c); old(c) } }
	case "copilot":
		m, _, r := copilotManagerFixture(t)
		return m, "copilot", copilotFixtureSession, func(f func(any)) { old := r.onLaunch; r.onLaunch = func(c any) { f(c); old(c) } }
	case "cursor":
		m, _, r := cursorManagerFixture(t)
		return m, "cursor", cursorFixtureSession, func(f func(any)) { old := r.onLaunch; r.onLaunch = func(c any) { f(c); old(c) } }
	case "opencode":
		m, _, r := openCodeManagerFixture(t)
		return m, "opencode", openCodeFixtureSession, func(f func(any)) { old := r.onLaunch; r.onLaunch = func(c any) { f(c); old(c) } }
	default:
		m, _, r := candidateACPManagerFixture(t, route, true)
		return m, "candidate", copilotFixtureSession, func(f func(any)) { old := r.onLaunch; r.onLaunch = func(c any) { f(c); old(c) } }
	}
}

func TestEveryWorkerRouteConfirmsAndWritesAheadBeforeLaunch(t *testing.T) {
	routes := []string{"codex", "claude", "copilot", "cursor", "opencode", config.GrokAdapterID, config.KimiAdapterID, config.QwenAdapterID}
	for _, route := range routes {
		for _, kind := range []string{"spawn", "enroll"} {
			if route == "claude" && kind == "enroll" {
				continue
			} // no Claude enroll route
			t.Run(route+"/"+kind, func(t *testing.T) {
				ctx := context.Background()
				m, profile, subject, hook := registrationRouteFixture(t, route)
				harness := profile
				if route == "codex" {
					harness = "codex"
				}
				defer m.CloseOwned(ctx)
				trace := &registrationTrace{BindingRegistrationClient: m.registrationClient}
				m.SetBindingRegistrationClient(trace)
				launches, priorConfirm := 0, 0
				command := testCommand
				hook(func(any) {
					launches++
					if trace.confirmed <= priorConfirm {
						t.Fatal("launch without fresh confirmation")
					}
					priorConfirm = trace.confirmed
					reservation, found, err := m.store.BindingReservation(ctx, command)
					if err != nil {
						t.Fatal(err)
					}
					if found {
						if reservation.State != "launch_attempted" || reservation.AttemptStartedAt == nil {
							t.Fatalf("launch before reservation attempt: %+v", reservation)
						}
					} else {
						attempts, err := m.store.ListWorkerLaunchAttempts(ctx)
						if err != nil || len(attempts) != 1 || attempts[0].CommandID != command || attempts[0].State != "attempted" {
							t.Fatalf("launch before journal attempt: %+v %v", attempts, err)
						}
					}
				})
				var created store.PublicBinding
				if kind == "spawn" {
					created = successfulProjection(t, m.Spawn(ctx, SpawnRequest{CommandID: command, InputDigest: testDigest("ordered-spawn"), Input: operations.SpawnInput{HarnessID: harness, ProfileID: profile}}))
				} else {
					created = successfulProjection(t, m.Enroll(ctx, EnrollRequest{CommandID: command, InputDigest: testDigest("ordered-enroll"), Input: operations.EnrollInput{HarnessID: harness, ProfileID: profile, NativeConversationID: subject}}))
				}
				released := successfulProjection(t, m.Mutate(ctx, MutationRequest{CommandID: "cmd_ordered_release", InputDigest: testDigest("ordered-release"), Operation: "controller.release", Input: operations.MutationInput{BindingID: created.BindingID, ExpectedRevision: created.Revision}}))
				command = "cmd_ordered_acquire"
				successfulProjection(t, m.Mutate(ctx, MutationRequest{CommandID: command, InputDigest: testDigest("ordered-acquire"), Operation: "controller.acquire", Input: operations.MutationInput{BindingID: created.BindingID, ExpectedRevision: released.Revision}}))
				if launches != 2 {
					t.Fatalf("launches=%d", launches)
				}
			})
		}
	}
}

func TestRegistrationFailurePreventsEveryWorkerLaunch(t *testing.T) {
	for _, route := range []string{"codex", "claude", "copilot", "cursor", "opencode", config.GrokAdapterID, config.KimiAdapterID, config.QwenAdapterID} {
		for _, kind := range []string{"spawn", "enroll"} {
			if route == "claude" && kind == "enroll" {
				continue
			}
			t.Run(route+"/"+kind, func(t *testing.T) {
				m, profile, subject, hook := registrationRouteFixture(t, route)
				harness := profile
				if route == "codex" {
					harness = "codex"
				}
				hook(func(any) { t.Fatal("registration failure reached launch") })
				trace := &registrationTrace{BindingRegistrationClient: m.registrationClient, reject: true}
				m.SetBindingRegistrationClient(trace)
				if kind == "spawn" {
					m.Spawn(context.Background(), SpawnRequest{CommandID: testCommand, InputDigest: testDigest("refused"), Input: operations.SpawnInput{HarnessID: harness, ProfileID: profile}})
				} else {
					m.Enroll(context.Background(), EnrollRequest{CommandID: testCommand, InputDigest: testDigest("refused"), Input: operations.EnrollInput{HarnessID: harness, ProfileID: profile, NativeConversationID: subject}})
				}
				if trace.requests != 1 {
					t.Fatalf("registration path not exercised: %d", trace.requests)
				}
			})
		}
	}
}

type replayDismissedRegistration struct {
	t                  *testing.T
	binding, member    string
	newCalls, confirms int
}

func (c *replayDismissedRegistration) RegisterBinding(_ context.Context, r teamup.BindingRegistration) (teamup.BindingRegistrationResult, error) {
	if r.BindingID != c.binding {
		c.t.Fatal("registration identity changed")
	}
	if r.Mode == "new" {
		c.newCalls++
		epoch := int64(7)
		return teamup.BindingRegistrationResult{BindingID: c.binding, Origin: "enroll", Linked: true, MemberID: &c.member, MemberEpoch: &epoch, Replayed: true}, nil
	}
	c.confirms++
	if r.MemberID == nil || *r.MemberID != c.member || r.ExpectedMemberEpoch == nil || *r.ExpectedMemberEpoch != 7 || r.AllowLegacyAdoption {
		c.t.Fatalf("confirmation rebound M1 to M2: %+v", r)
	}
	return teamup.BindingRegistrationResult{}, &teamup.ResponseError{Status: 409, Code: "member_dismissed"}
}

func TestLostNewResponseThenDismissAndRejoinNeverLaunches(t *testing.T) {
	ctx := context.Background()
	m, state, runtime := nativeManagerFixture(t)
	r, _, err := state.ReserveBinding(ctx, store.BindingReservationRequest{CommandID: testCommand, InputDigest: testDigest("lost-new"), Operation: "worker.enroll", ProfileID: "default", AdapterID: config.CodexAdapterID, SubjectNamespace: "codex", NativeLocator: nativeThread})
	if err != nil {
		t.Fatal(err)
	}
	c := &replayDismissedRegistration{t: t, binding: r.BindingID, member: nativeMember}
	// Core committed the original link, but the response never reached the
	// manager. M1 is then dismissed and M2 joins before the same new replay.
	if _, err := c.RegisterBinding(ctx, teamup.BindingRegistration{Mode: "new", BindingID: r.BindingID}); err != nil {
		t.Fatal(err)
	}
	m.SetBindingRegistrationClient(c)
	runtime.onLaunch = func(any) { t.Fatal("dismissed incarnation reached launch") }
	outcome := m.Enroll(ctx, EnrollRequest{CommandID: testCommand, InputDigest: testDigest("lost-new"), Input: operations.EnrollInput{HarnessID: "codex", ProfileID: "default", NativeConversationID: nativeThread}})
	if outcome.Terminal == "succeeded" || runtime.launched != 0 || c.newCalls != 2 || c.confirms != 1 {
		t.Fatalf("outcome=%+v launches=%d new=%d confirm=%d", outcome, runtime.launched, c.newCalls, c.confirms)
	}
	got, _, err := state.BindingReservation(ctx, testCommand)
	if err != nil || got.RegisteredMemberID != nativeMember || got.RegisteredMemberEpoch != 7 || got.AttemptStartedAt != nil {
		t.Fatalf("saved incarnation=%+v %v", got, err)
	}
}

func TestRegisteredBindingRejectsZeroWrongScopeAndPriorLifetime(t *testing.T) {
	m, _, runtime := nativeManagerFixture(t)
	if err := (RegisteredBinding{}).validate(runtime); err == nil {
		t.Fatal("zero authority accepted")
	}
	a := m.launchAuthority("bnd_exact", config.CodexAdapterID)
	if err := a.validate(runtime); err != nil {
		t.Fatal(err)
	}
	if err := a.validate(&fakeRuntime{}); err == nil {
		t.Fatal("another runtime accepted authority")
	}
	wrong := a
	wrong.bindingID = "bnd_other"
	if err := wrong.validate(runtime); err == nil {
		t.Fatal("another binding accepted authority")
	}
	if err := m.ReconcileRestart(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := a.validate(runtime); err == nil {
		t.Fatal("prior lifetime accepted authority")
	}
}
