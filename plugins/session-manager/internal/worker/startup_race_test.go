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
	start.CreatedAt = time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano) // admitted after this server start (the server start below is zero)
	room.commands = []teamup.HostCommand{start}
	if err := h.Connect(ctx, teamup.HostCapabilityReport{}); err != nil {
		t.Fatal(err)
	}
	if err := h.Startup(ctx, "server_start", "off", 0); err != nil {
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
// one pending start created at createdAt. serverStart is the room's
// server_started_at_us; hostStart is when the host is created, which is never
// the boundary.
func hostWithPendingStart(t *testing.T, w WorkerRecord, createdAt, serverStart, hostStart time.Time, policy string) ActorView {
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
	}, func() time.Time { return hostStart })
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	c := cmd("pending-start", "start")
	c.CreatedAt = createdAt.UTC().Format(time.RFC3339Nano)
	room.commands = []teamup.HostCommand{c}
	if err = h.Connect(ctx, teamup.HostCapabilityReport{}); err != nil {
		t.Fatal(err)
	}
	if err = h.Startup(ctx, "server_start", policy, serverStart.UnixMicro()); err != nil {
		t.Fatal(err)
	}
	v, err := h.Link(ctx, "member", ActorEvent{})
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// host.md §10: the policy covers a start created before the room process
// started (server_started_at_us); one created at or after it is honoured,
// whether the host is created before or after it and whenever it dispatches
// it. The host's own start is never the boundary.
func TestPendingStartIsJudgedAgainstTheRoomsServerStart(t *testing.T) {
	serverStart := time.Date(2026, 11, 3, 23, 0, 0, 0, time.UTC)
	hostStart := serverStart.Add(2 * time.Second)
	for _, tc := range []struct {
		name      string
		createdAt time.Time
		honoured  bool
	}{
		{"before the core started", serverStart.Add(-time.Hour), false},
		{"one microsecond before the core started", serverStart.Add(-time.Microsecond), false},
		{"exactly when the core started", serverStart, true},
		{"after the core started, before the host was created", serverStart.Add(time.Second), true},
		{"after the host was created", hostStart.Add(time.Second), true},
	} {
		for _, policy := range []string{"off", "on", "last_state"} {
			if !tc.honoured && policy != "off" {
				continue // the covered start follows the policy; "off" is the one that can lose a start
			}
			t.Run(tc.name+"/"+policy, func(t *testing.T) {
				v := hostWithPendingStart(t, sampleWorker(), tc.createdAt, serverStart, hostStart, policy)
				if tc.honoured && (v.Worker.RunSwitch != "run" || v.Worker.State != "starting") {
					t.Fatalf("Start lost to policy %s: switch=%s state=%s", policy, v.Worker.RunSwitch, v.Worker.State)
				}
				if !tc.honoured && (v.Worker.RunSwitch != "stopped" || v.Worker.State != "stopped") {
					t.Fatalf("pre-server Start bypassed off: switch=%s state=%s operation=%s", v.Worker.RunSwitch, v.Worker.State, v.OperationID)
				}
			})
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

// The boundary is exact: a start created at server_started_at_us is honoured,
// one microsecond earlier is covered. This worker is carried as running, so the
// policy pass either launches it (honoured) or stops it (covered).
func TestStartCreatedExactlyAtServerStartIsHonoured(t *testing.T) {
	created := time.Date(2026, 11, 3, 23, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name        string
		serverStart int64
		wantState   string
	}{
		{"created at the server start", created.UnixMicro(), "starting"},
		{"created one microsecond before it", created.UnixMicro() + 1, "stopped"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := sampleWorker()
			w.RunSwitch, w.State, w.SubState = "run", "running", stringPtr("idle")
			a, _, _, _ := actorFixture(t, w)
			mustEvent(t, a, ActorEvent{Connected: true})
			c := cmd("start", "start")
			c.CreatedAt = created.Format(time.RFC3339Nano)
			mustEvent(t, a, ActorEvent{Command: &c})
			v := mustEvent(t, a, ActorEvent{Startup: &Startup{Purpose: "server_start", RestartPolicy: "off", ServerStartedAtUS: tc.serverStart}})
			if v.Worker.State != tc.wantState {
				t.Fatalf("state=%s, want %s", v.Worker.State, tc.wantState)
			}
		})
	}
}

// host.md §10: a start the room admitted before this server start is covered
// by restart_policy even when the host launched it during Connect. Under
// policy off the app it launched is stopped, whether the connector joined
// before the startup pass or after it; later starts keep running.
func TestCoveredStartLaunchedDuringConnectObeysPolicyOff(t *testing.T) {
	serverStart := time.Date(2026, 11, 3, 23, 0, 0, 0, time.UTC)
	for _, joinFirst := range []bool{true, false} {
		for _, tc := range []struct {
			name      string
			created   time.Time
			wantState string
			wantStops int
		}{
			{"before the server start", serverStart.Add(-time.Microsecond), "stopped", 1},
			{"at the server start", serverStart, "running", 0},
			{"after the host", serverStart.Add(3 * time.Second), "running", 0},
		} {
			name := tc.name + ", startup before join"
			if joinFirst {
				name = tc.name + ", join before startup"
			}
			t.Run(name, func(t *testing.T) {
				ctx := context.Background()
				s, _ := openActorStore(t)
				w := sampleWorker()
				if err := s.save(ctx, &w, nil); err != nil {
					t.Fatal(err)
				}
				room := &hostRoom{}
				app := &actorApp{}
				launches := 0
				now := func() time.Time { return serverStart.Add(2 * time.Second) }
				h, err := NewHost(ctx, s, room, func(ctx context.Context, w WorkerRecord) (*Actor, error) {
					return newActor(ctx, s, w, app, room, ActorOptions{AppName: "Claude Code", StartApp: func(context.Context, WorkerRecord) (string, error) {
						launches++
						return "nonce", nil
					}})
				}, func(context.Context, teamup.HostCommand) (WorkerRecord, error) {
					t.Fatal("unexpected reserve")
					return WorkerRecord{}, nil
				}, now)
				if err != nil {
					t.Fatal(err)
				}
				defer h.Close()
				c := cmd("pending-start", "start")
				c.CreatedAt = tc.created.Format(time.RFC3339Nano)
				room.commands = []teamup.HostCommand{c}
				if err = h.Connect(ctx, teamup.HostCapabilityReport{}); err != nil {
					t.Fatal(err)
				}
				join := func() {
					v, err := h.Link(ctx, w.MemberID, ActorEvent{Connector: &ConnectorState{Nonce: "nonce", RoomJoined: true, Reachable: true}})
					if err != nil || v.Worker.State != "running" {
						t.Fatalf("join: %+v %v", v, err)
					}
				}
				if joinFirst {
					join()
				}
				if err = h.Startup(ctx, "server_start", "off", serverStart.UnixMicro()); err != nil {
					t.Fatal(err)
				}
				if !joinFirst && tc.wantState == "running" {
					join()
				}
				v, err := h.Link(ctx, w.MemberID, ActorEvent{})
				if err != nil {
					t.Fatal(err)
				}
				app.mu.Lock()
				stops := app.stops
				app.mu.Unlock()
				if launches != 1 || stops != tc.wantStops || v.Worker.State != tc.wantState {
					t.Fatalf("state=%s nonce=%v launches=%d stops=%d, want %s with %d stop", v.Worker.State, v.Worker.LaunchNonce, launches, stops, tc.wantState, tc.wantStops)
				}
				if tc.wantState == "stopped" && v.Worker.LaunchNonce != nil {
					t.Fatalf("stopped worker keeps nonce %v", v.Worker.LaunchNonce)
				}
			})
		}
	}
}
