package worker

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

// system/host.md §10: restart_policy covers only what the restart interrupted.
// A `start` admitted after the server started is honoured even when the host
// dispatches it (during Connect) before its startup pass.
func TestUserStartDuringConnectSurvivesServerStartPolicy(t *testing.T) {
	for _, row := range []struct {
		name       string
		policy     string
		joinFirst  bool
		wantSwitch string
	}{
		{"off, startup while start awaits join", "off", false, "run"},
		{"off, startup after start finished", "off", true, "run"},
		{"on, startup while start awaits join", "on", false, "run"},
		{"last_state, startup after start finished", "last_state", true, "run"},
	} {
		t.Run(row.name, func(t *testing.T) {
			s, _ := openActorStore(t)
			room := &actorRoom{}
			app := &actorApp{}
			launches := 0
			a, err := NewReservedActor(t.Context(), s, sampleWorker(), app, room, ActorOptions{AppName: "Claude Code", StartApp: func(context.Context, WorkerRecord) (string, error) { launches++; return "nonce", nil }})
			if err != nil {
				t.Fatal(err)
			}
			defer a.Close()
			mustEvent(t, a, ActorEvent{Connected: true})
			c := cmd("user-start", "start")
			mustEvent(t, a, ActorEvent{Command: &c}) // dispatched during Connect
			if row.joinFirst {
				mustEvent(t, a, ActorEvent{Connector: &ConnectorState{Nonce: "nonce", RoomJoined: true, Reachable: true}})
			}
			v := mustEvent(t, a, ActorEvent{Startup: &Startup{Purpose: "server_start", RestartPolicy: row.policy}})
			if v.Worker.RunSwitch != row.wantSwitch || v.Worker.State == "stopped" {
				t.Fatalf("user start lost to policy %q: %+v", row.policy, v.Worker)
			}
			if !row.joinFirst && v.Worker.State != "starting" {
				t.Fatalf("worker is %s, want starting", v.Worker.State)
			}
			mustEvent(t, a, ActorEvent{Connector: &ConnectorState{Nonce: "nonce", RoomJoined: true, Reachable: true}})
			v = mustEvent(t, a, ActorEvent{})
			room.mu.Lock()
			outcome := room.results[c.ID].Outcome
			room.mu.Unlock()
			if outcome != "done" || v.Worker.State != "running" || v.Worker.RunSwitch != "run" {
				t.Fatalf("outcome=%q worker=%+v", outcome, v.Worker)
			}
			if launches != 1 {
				t.Fatalf("app launched %d times for one user start", launches)
			}
		})
	}
}

// The policy still applies to a start admitted before the server start.
func TestServerStartPolicyStillAppliesToPriorStart(t *testing.T) {
	w := sampleWorker()
	w.RunSwitch, w.State, w.SubState = "run", "running", stringPtr("idle")
	s, _ := openActorStore(t)
	if err := s.save(t.Context(), &w, nil); err != nil {
		t.Fatal(err)
	}
	a, err := NewActor(t.Context(), s, w.MemberID, &actorApp{}, &actorRoom{}, ActorOptions{AppName: "Claude Code", StartApp: func(context.Context, WorkerRecord) (string, error) { return "nonce", nil }})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	mustEvent(t, a, ActorEvent{Connected: true})
	v := mustEvent(t, a, ActorEvent{Startup: &Startup{Purpose: "server_start", RestartPolicy: "off"}})
	if v.Worker.RunSwitch != "stopped" || v.Worker.State != "stopped" {
		t.Fatalf("policy off ignored for a prior worker: %+v", v.Worker)
	}
}

// The host-level path of the same rule (host s10): a user start the room lists
// at connect is dispatched during Connect, before the startup pass, and the
// startup pass with policy off leaves that worker starting.
func TestHostUserStartDuringConnectWinsOverPolicyOff(t *testing.T) {
	ctx := context.Background()
	s, _ := openActorStore(t)
	w := sampleWorker()
	if err := s.save(ctx, &w, nil); err != nil {
		t.Fatal(err)
	}
	room := &hostRoom{}
	factory := func(ctx context.Context, w WorkerRecord) (*Actor, error) {
		return newActor(ctx, s, w, &actorApp{}, room, ActorOptions{AppName: "Claude Code", StartApp: func(context.Context, WorkerRecord) (string, error) { return "nonce", nil }})
	}
	h, err := NewHost(ctx, s, room, factory, func(context.Context, teamup.HostCommand) (WorkerRecord, error) {
		t.Fatal("unexpected reserve")
		return WorkerRecord{}, nil
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	start := cmd("user-start", "start")
	start.CreatedAt = time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano) // admitted after this server start
	room.commands = []teamup.HostCommand{start}
	if err := h.Connect(ctx, teamup.HostCapabilityReport{}); err != nil {
		t.Fatal(err)
	}
	if err := h.Startup(ctx, "server_start", "off"); err != nil {
		t.Fatal(err)
	}
	view, err := h.Link(ctx, "member", ActorEvent{})
	if err != nil {
		t.Fatal(err)
	}
	if view.Worker.State != "starting" || view.Worker.RunSwitch != "run" {
		t.Fatalf("user start lost to policy off: %+v", view.Worker)
	}
	view, err = h.Link(ctx, "member", ActorEvent{Connector: &ConnectorState{Nonce: "nonce", RoomJoined: true, Reachable: true}})
	if err != nil {
		t.Fatal(err)
	}
	room.mu.Lock()
	outcome := room.results["user-start"].Outcome
	room.mu.Unlock()
	if outcome != "done" || view.Worker.State != "running" {
		t.Fatalf("outcome=%q worker=%+v", outcome, view.Worker)
	}
}

// hostWithPendingStart runs the connect-then-startup order of a real host with
// one pending start created at the given time, and returns the worker after
// the startup pass.
func hostWithPendingStart(t *testing.T, w WorkerRecord, createdAt, policy string) ActorView {
	t.Helper()
	ctx := context.Background()
	s, _ := openActorStore(t)
	if err := s.save(ctx, &w, nil); err != nil {
		t.Fatal(err)
	}
	room := &hostRoom{}
	factory := func(ctx context.Context, w WorkerRecord) (*Actor, error) {
		return newActor(ctx, s, w, &actorApp{}, room, ActorOptions{AppName: "Claude Code", StartApp: func(context.Context, WorkerRecord) (string, error) { return "nonce", nil }})
	}
	h, err := NewHost(ctx, s, room, factory, func(context.Context, teamup.HostCommand) (WorkerRecord, error) {
		t.Fatal("unexpected reserve")
		return WorkerRecord{}, nil
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	c := cmd("pending-start", "start")
	c.CreatedAt = createdAt
	room.commands = []teamup.HostCommand{c}
	if err = h.Connect(ctx, teamup.HostCapabilityReport{}); err != nil {
		t.Fatal(err)
	}
	if err = h.Startup(ctx, "server_start", policy); err != nil {
		t.Fatal(err)
	}
	v, err := h.Link(ctx, "member", ActorEvent{})
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// A start the room admitted before this server started is covered by the
// policy even though the host first dispatches it during Connect (Rex, P2-1).
func TestHostPendingStartFromBeforeServerStartObeysPolicyOff(t *testing.T) {
	v := hostWithPendingStart(t, sampleWorker(), "2000-01-01T00:00:00Z", "off")
	if v.Worker.RunSwitch != "stopped" || v.Worker.State != "stopped" {
		t.Fatalf("pre-server pending Start bypassed off: switch=%s state=%s operation=%s", v.Worker.RunSwitch, v.Worker.State, v.OperationID)
	}
}

// ...and one admitted after it is honoured (host.md §10), whatever the policy.
func TestHostPendingStartFromAfterServerStartIgnoresPolicy(t *testing.T) {
	after := time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)
	for _, policy := range []string{"off", "on", "last_state"} {
		v := hostWithPendingStart(t, sampleWorker(), after, policy)
		if v.Worker.RunSwitch != "run" || v.Worker.State != "starting" {
			t.Fatalf("policy %s: post-server Start lost: switch=%s state=%s", policy, v.Worker.RunSwitch, v.Worker.State)
		}
	}
}

// Only a start or clear supersedes the policy; another command admitted
// before the startup pass doesn't (Rex, P2-2). The worker is a carried
// running/run one.
func TestUnrelatedCommandDoesNotCancelPolicyOff(t *testing.T) {
	for _, c := range []struct {
		name string
		cmd  func() ActorEvent
	}{
		{"same-model change_model", func() ActorEvent {
			c := cmd("same-model", "change_model")
			c.Args = json.RawMessage(`{"model":"model"}`)
			return ActorEvent{Command: &c}
		}},
		{"compact", func() ActorEvent { c := cmd("compact", "compact"); return ActorEvent{Command: &c} }},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := sampleWorker()
			w.RunSwitch, w.State, w.SubState, w.Model = "run", "running", stringPtr("idle"), stringPtr("model")
			a, _, _, _ := actorFixture(t, w)
			mustEvent(t, a, ActorEvent{Connected: true})
			mustEvent(t, a, c.cmd())
			v := mustEvent(t, a, ActorEvent{Startup: &Startup{Purpose: "server_start", RestartPolicy: "off"}})
			if v.Worker.RunSwitch != "stopped" || v.Worker.State != "stopped" {
				t.Fatalf("%s bypassed off: switch=%s state=%s", c.name, v.Worker.RunSwitch, v.Worker.State)
			}
		})
	}
}
