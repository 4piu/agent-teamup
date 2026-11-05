package worker

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/google/jsonschema-go/jsonschema"
	"os"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

type hostRoom struct {
	actorRoom
	commands     []teamup.HostCommand
	capabilities int
	lists        int
}

func (r *hostRoom) ListPendingHostCommands(context.Context) ([]teamup.HostCommand, error) {
	r.lists++
	return append([]teamup.HostCommand(nil), r.commands...), nil
}
func (r *hostRoom) PutHostReport(context.Context, teamup.HostCapabilityReport) error {
	r.capabilities++
	return nil
}

func TestHostOneActorPerWorkerAndRetiresAfterACKReconciliation(t *testing.T) {
	ctx := context.Background()
	s, _ := openActorStore(t)
	w := sampleWorker()
	if err := s.save(ctx, &w, nil); err != nil {
		t.Fatal(err)
	}
	room := &hostRoom{}
	made := 0
	clock := int64(100)
	factory := func(ctx context.Context, w WorkerRecord) (*Actor, error) {
		made++
		return newActor(ctx, s, w, &actorApp{}, room, ActorOptions{AppName: "Claude Code", Now: func() time.Time { return time.Unix(clock, 0) }})
	}
	h, err := NewHost(ctx, s, room, factory, func(context.Context, teamup.HostCommand) (WorkerRecord, error) {
		t.Fatal("unexpected reserve")
		return WorkerRecord{}, nil
	}, func() time.Time { return time.Unix(clock, 0) })
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	c := cmd("remove", "remove")
	c.Args = []byte(`{"conversation":"keep"}`)
	room.commands = []teamup.HostCommand{c, c}
	if err := h.Connect(ctx, teamup.HostCapabilityReport{}); err != nil {
		t.Fatal(err)
	}
	if made != 1 || len(h.actors) != 1 {
		t.Fatal("actor replaced or retired before later list", made, len(h.actors))
	}
	if _, err := s.loadOutcome(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	clock++
	room.commands = nil
	if err := h.Connect(ctx, teamup.HostCapabilityReport{}); err != nil {
		t.Fatal(err)
	}
	if len(h.actors) != 0 {
		t.Fatal("terminal actor leaked after last outcome was pruned")
	}
	if _, err := s.loadOutcome(ctx, c.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("ACK not pruned", err)
	}
	if room.capabilities != 2 || room.lists != 2 {
		t.Fatal(room.capabilities, room.lists)
	}
}
func TestHostReportsOutcomeWithoutWorkerAfterRestart(t *testing.T) {
	ctx := context.Background()
	s, _ := openActorStore(t)
	outcome := outcomeRecord{CommandID: "removed", MemberID: "member", Outcome: "done", RecordedAtUS: 1, Result: []byte(`{"type":"remove","conversation":"kept"}`)}
	if err := s.saveOutcome(ctx, outcome); err != nil {
		t.Fatal(err)
	}
	room := &hostRoom{}
	clock := int64(100)
	h, err := NewHost(ctx, s, room, func(context.Context, WorkerRecord) (*Actor, error) { t.Fatal("no worker to load"); return nil, nil }, func(context.Context, teamup.HostCommand) (WorkerRecord, error) {
		t.Fatal("no worker to create")
		return WorkerRecord{}, nil
	}, func() time.Time { return time.Unix(clock, 0) })
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	if err := h.Connect(ctx, teamup.HostCapabilityReport{}); err != nil {
		t.Fatal(err)
	}
	saved, err := s.loadOutcome(ctx, outcome.CommandID)
	if err != nil || saved.AckedAtUS == nil {
		t.Fatal(saved, err)
	}
	room.mu.Lock()
	got := room.results[outcome.CommandID]
	room.mu.Unlock()
	if got.Outcome != "done" || string(got.Result) != string(outcome.Result) {
		t.Fatal(got)
	}
	clock++
	if err := h.Connect(ctx, teamup.HostCapabilityReport{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.loadOutcome(ctx, outcome.CommandID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("orphan outcome leaked", err)
	}
}
func TestReporterRefusalAndFailedACKNeverLoseOutcome(t *testing.T) {
	ctx := context.Background()
	s, _ := openActorStore(t)
	room := &actorRoom{}
	o := outcomeRecord{CommandID: "command", MemberID: "member", Outcome: "done", RecordedAtUS: 1}
	if err := s.saveOutcome(ctx, o); err != nil {
		t.Fatal(err)
	}
	room.resultErr = &teamup.ResponseError{Status: 409, Code: "result_conflict"}
	if err := reportStoredOutcome(ctx, s, room, o, time.Now); err == nil {
		t.Fatal("bare conflict ACKed")
	}
	saved, err := s.loadOutcome(ctx, o.CommandID)
	if err != nil || saved.AckedAtUS != nil {
		t.Fatal(saved, err)
	}
	room.resultErr = nil
	if _, err := s.db.Exec(`CREATE TRIGGER fail_ack BEFORE UPDATE ON outcomes BEGIN SELECT RAISE(ABORT,'ACK write failed'); END`); err != nil {
		t.Fatal(err)
	}
	if err := reportStoredOutcome(ctx, s, room, o, time.Now); err == nil {
		t.Fatal("wanted failed ACK write")
	}
	saved, err = s.loadOutcome(ctx, o.CommandID)
	if err != nil || saved.AckedAtUS != nil {
		t.Fatal(saved, err)
	}
	if _, err := s.db.Exec(`DROP TRIGGER fail_ack`); err != nil {
		t.Fatal(err)
	}
	if err := reportStoredOutcome(ctx, s, room, o, time.Now); err != nil {
		t.Fatal(err)
	}
	saved, err = s.loadOutcome(ctx, o.CommandID)
	if err != nil || saved.AckedAtUS == nil {
		t.Fatal(saved, err)
	}
}

func TestActorReporterConformsToPinnedWireSchema(t *testing.T) {
	encoded, err := os.ReadFile("../teamup/testdata/worker_report.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var schema jsonschema.Schema
	if err := json.Unmarshal(encoded, &schema); err != nil {
		t.Fatal(err)
	}
	schema.Ref = "#/$defs/WorkerReport"
	resolved, err := schema.Resolve(nil)
	if err != nil {
		t.Fatal(err)
	}
	w := sampleWorker()
	w.MemberID = "mem_0123456789abcdefghjkmnpqrs"
	a, _, app, room := actorFixture(t, w)
	mustEvent(t, a, ActorEvent{Connected: true})
	c := cmd("cmd_0123456789abcdefghjkmnpqrs", "start")
	c.MemberID = w.MemberID
	mustEvent(t, a, ActorEvent{Command: &c})
	mustEvent(t, a, ActorEvent{Connector: &ConnectorState{Nonce: "nonce", RoomJoined: true, Reachable: true}})
	mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Busy}})
	app.class = adapter.Recoverable
	mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Error, Err: errors.New("unknown")}})
	app.class = adapter.AuthRequired
	mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Error, Err: errors.New("native auth")}})
	room.mu.Lock()
	defer room.mu.Unlock()
	for _, body := range room.rawBodies {
		var value any
		if err := json.Unmarshal([]byte(body), &value); err != nil {
			t.Fatal(err)
		}
		if err := resolved.Validate(value); err != nil {
			t.Fatalf("%s: %v", body, err)
		}
	}
}

// A second fetch can queue several commands behind a blocked native call on
// one worker while another worker completes. The host must not wait for the
// first worker's actor mailbox or receipt before dispatching the second one.
func TestAsyncHostFetchKeepsIndependentWorkerMoving(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	s, _ := openActorStore(t)
	for _, member := range []string{"first", "second"} {
		w := sampleWorker()
		w.MemberID, w.RunSwitch, w.State = member, "run", "running"
		w.SubState, w.Model = stringPtr("idle"), stringPtr("old")
		if err := s.save(ctx, &w, nil); err != nil {
			t.Fatal(err)
		}
	}
	entered, release := make(chan struct{}), make(chan struct{})
	room := &hostRoom{}
	factory := func(ctx context.Context, w WorkerRecord) (*Actor, error) {
		return newActor(ctx, s, w, &actorApp{}, room, ActorOptions{AppName: "Claude Code", ModelStep: func(ctx context.Context, step string, _ WorkerRecord, _ json.RawMessage) (string, *string, error) {
			if step == "set_model" {
				close(entered)
				select {
				case <-release:
				case <-ctx.Done():
					return "", nil, ctx.Err()
				}
			}
			return "new", nil, nil
		}})
	}
	h, err := NewHost(ctx, s, room, factory, func(context.Context, teamup.HostCommand) (WorkerRecord, error) {
		t.Fatal("unexpected reserve")
		return WorkerRecord{}, nil
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	defer close(release)
	h.EnableAsyncDispatch()
	change := teamup.HostCommand{ID: "change", MemberID: "first", Kind: "change_model", Args: json.RawMessage(`{"model":"new","effort":null}`)}
	room.commands = []teamup.HostCommand{change}
	if err := h.Connect(ctx, teamup.HostCapabilityReport{}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	room.commands = []teamup.HostCommand{change, {ID: "stop-first", MemberID: "first", Kind: "stop", Args: json.RawMessage(`{}`)}, {ID: "stop-second", MemberID: "second", Kind: "stop", Args: json.RawMessage(`{}`)}}
	if err := h.Fetch(ctx); err != nil {
		t.Fatal(err)
	}
	// This barrier is on the other actor only, with the first still blocked.
	v, err := h.Link(ctx, "second", ActorEvent{})
	if err != nil || v.Worker.State != "stopped" {
		t.Fatal(v, err)
	}
	room.mu.Lock()
	defer room.mu.Unlock()
	if room.results["stop-second"].Outcome != "done" || room.results["stop-first"].Outcome != "" {
		t.Fatal(room.results)
	}
}

func TestCreateFailureBeforeReserveIsDurableWithoutActor(t *testing.T) {
	ctx := context.Background()
	s, _ := openActorStore(t)
	room := &hostRoom{}
	h, err := NewHost(ctx, s, room, func(context.Context, WorkerRecord) (*Actor, error) {
		t.Fatal("reserved actor for failed model")
		return nil, nil
	}, func(context.Context, teamup.HostCommand) (WorkerRecord, error) {
		return WorkerRecord{}, Fail("native model-list refusal")
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	c := cmd("create", "create")
	if err = h.Dispatch(ctx, c); err != nil {
		t.Fatal(err)
	}
	o, err := s.loadOutcome(ctx, c.ID)
	if err != nil || o.Outcome != "refused" || o.AckedAtUS == nil {
		t.Fatal(o, err)
	}
	if _, err = s.loadWorker(ctx, c.MemberID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("worker reserved", err)
	}
}

func TestWorkerReportFailureRetriesOnlyAtItsFrozenTrigger(t *testing.T) {
	for _, row := range []struct {
		name              string
		failure           error
		heartbeat, change int
		log               string
	}{
		{"transport", errors.New("offline"), 2, 3, ""},
		{"server", &teamup.ResponseError{Status: 503, Code: "unavailable", Message: "later"}, 2, 3, ""},
		{"input", &teamup.ResponseError{Status: 422, Code: "invalid_report", Message: "bad state"}, 1, 2, "Worker report refused: invalid_report bad state."},
		{"removed", &teamup.ResponseError{Status: 409, Code: "member_removed", Message: "removed"}, 1, 1, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			s, _ := openActorStore(t)
			w := sampleWorker()
			w.RunSwitch, w.State = "run", "running"
			w.SubState = stringPtr("idle")
			if err := s.save(context.Background(), &w, nil); err != nil {
				t.Fatal(err)
			}
			room := &actorRoom{reportErr: row.failure}
			var logs []string
			a, err := NewActor(context.Background(), s, w.MemberID, &actorApp{}, room, ActorOptions{AppName: "Claude Code", Log: func(s string) { logs = append(logs, s) }})
			if err != nil {
				t.Fatal(err)
			}
			defer a.Close()
			mustEvent(t, a, ActorEvent{Connected: true})
			mustEvent(t, a, ActorEvent{Heartbeat: true})
			room.mu.Lock()
			n := len(room.reports)
			room.reportErr = nil
			room.mu.Unlock()
			if n != row.heartbeat {
				t.Fatal("heartbeat attempts", n, row.heartbeat)
			}
			mustEvent(t, a, ActorEvent{App: &adapter.Event{Kind: adapter.Busy}})
			room.mu.Lock()
			n = len(room.reports)
			room.mu.Unlock()
			if n != row.change {
				t.Fatal("changed report attempts", n, row.change)
			}
			if row.log != "" && (len(logs) != 1 || logs[0] != row.log) {
				t.Fatal(logs)
			}
		})
	}
}

func TestHostBadCommandNeverStopsPendingList(t *testing.T) {
	for _, kind := range []string{"stop", "remove", "create"} {
		t.Run(kind, func(t *testing.T) {
			ctx := context.Background()
			s, _ := openActorStore(t)
			for _, member := range []string{"first", "last"} {
				w := sampleWorker()
				w.MemberID = member
				w.State = "running"
				w.RunSwitch = "run"
				w.SubState = stringPtr("idle")
				if err := s.save(ctx, &w, nil); err != nil {
					t.Fatal(err)
				}
			}
			room := &hostRoom{}
			h, err := NewHost(ctx, s, room, func(ctx context.Context, w WorkerRecord) (*Actor, error) {
				return newActor(ctx, s, w, &actorApp{}, room, ActorOptions{AppName: "Claude Code"})
			}, func(context.Context, teamup.HostCommand) (WorkerRecord, error) {
				return WorkerRecord{}, errors.New("probe unavailable")
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer h.Close()
			room.commands = []teamup.HostCommand{
				{ID: "first", MemberID: "first", Kind: "stop", Args: json.RawMessage(`{}`)},
				{ID: "orphan", MemberID: "missing", Kind: kind, Args: json.RawMessage(`{}`)},
				{ID: "last", MemberID: "last", Kind: "stop", Args: json.RawMessage(`{}`)},
			}
			if err := h.Connect(ctx, teamup.HostCapabilityReport{}); err != nil {
				t.Errorf("one bad command stopped connect: %v", err)
			}
			for _, id := range []string{"first", "last"} {
				o, err := s.loadOutcome(ctx, id)
				if err != nil || o.Outcome != "done" {
					t.Errorf("valid command %s was lost: %+v %v", id, o, err)
				}
			}
			o, err := s.loadOutcome(ctx, "orphan")
			switch kind {
			case "stop":
				if err != nil || o.Outcome != "failed" || o.Text != "This machine has no record of this worker. Remove it and add it again." || o.AckedAtUS == nil {
					t.Fatal(o, err)
				}
			case "remove":
				if err != nil || o.Outcome != "done" || string(o.Result) != `{"type":"remove","conversation":"unchanged"}` || o.AckedAtUS == nil {
					t.Fatal(o, err)
				}
			case "create":
				if err != nil || o.Outcome != "refused" || o.Text != "Couldn't create the agent because of an unexpected error. The details are in the host's log." || o.AckedAtUS == nil {
					t.Fatal("reservation error was not durably refused", o, err)
				}
			}
		})
	}
}

func TestReservationErrorsAreDurableRefusals(t *testing.T) {
	for _, err := range []error{errors.New("native read broke"), Fail("conversation unavailable"), Refuse("invalid choice")} {
		t.Run(err.Error(), func(t *testing.T) {
			ctx := context.Background()
			s, _ := openActorStore(t)
			room := &hostRoom{}
			calls := 0
			h, e := NewHost(ctx, s, room, func(context.Context, WorkerRecord) (*Actor, error) { t.Fatal("unexpected actor"); return nil, nil }, func(context.Context, teamup.HostCommand) (WorkerRecord, error) { calls++; return WorkerRecord{}, err }, time.Now)
			if e != nil {
				t.Fatal(e)
			}
			defer h.Close()
			c := cmd("reservation", "create")
			if e = h.Dispatch(ctx, c); e != nil {
				t.Fatal(e)
			}
			o, e := s.loadOutcome(ctx, c.ID)
			want := err.Error()
			if err.Error() == "native read broke" {
				want = "Couldn't create the agent because of an unexpected error. The details are in the host's log."
			}
			if e != nil || o.Outcome != "refused" || o.Text != want {
				t.Fatal(o, e)
			}
			if e = h.Dispatch(ctx, c); e != nil || calls != 1 {
				t.Fatal(e, calls)
			}
		})
	}
}
