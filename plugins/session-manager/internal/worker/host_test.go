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
