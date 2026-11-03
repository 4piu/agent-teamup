package worker

import (
	"context"
	"testing"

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
	room.commands = []teamup.HostCommand{cmd("user-start", "start")}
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
