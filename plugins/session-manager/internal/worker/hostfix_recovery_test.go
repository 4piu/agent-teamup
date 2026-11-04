package worker

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

type reviewRecoveryApp struct {
	restartModelApp
	startedSignal chan struct{}
}

func (a *reviewRecoveryApp) Start(ctx context.Context, l adapter.Launch) (<-chan adapter.Event, error) {
	events, err := a.restartModelApp.Start(ctx, l)
	select {
	case a.startedSignal <- struct{}{}:
	default:
	}
	return events, err
}

type reviewPendingRoom struct {
	hostRoom
	started <-chan struct{}
}

func (r *reviewPendingRoom) ListPendingHostCommands(ctx context.Context) ([]teamup.HostCommand, error) {
	select {
	case <-r.started:
		return nil, errors.New("review fixture stops Connect after autonomous recovery launch")
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Connect publishes capabilities before the pending-list HTTP request. A
// recovering worker's real one-second recovery timer may fire during that
// request, before Host.Startup. Its interrupted model operation must survive.
func TestReviewHostfixRecoveryDuringConnectKeepsJournal(t *testing.T) {
	for _, id := range []string{"codex-app-server", "opencode-service"} {
		t.Run(id, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			s, _ := openActorStore(t)
			w := sampleWorker()
			w.Adapter = id
			w.State = "recovering"
			w.RunSwitch = "run"
			w.SubState = nil
			w.Model = stringPtr("old")
			since := time.Now().UnixMicro()
			w.RecoveringSinceUS = &since
			op := operationRecord{MemberID: w.MemberID, CommandID: "change", Kind: "change_model", Args: json.RawMessage(`{"model":"new","effort":null}`), Phase: "forward", Steps: []journalStep{{Step: "snapshot", Status: "done"}, {Step: "set_model", Status: "done"}, {Step: "read_back", Status: "pending"}}, Snapshot: json.RawMessage(`{"model":"old","effort":null}`), Commit: roomCommit{State: "none"}, StartedAtUS: 1}
			if err := s.save(ctx, &w, &op); err != nil {
				t.Fatal(err)
			}
			app := &reviewRecoveryApp{restartModelApp: restartModelApp{id: id, applied: true}, startedSignal: make(chan struct{}, 1)}
			room := &reviewPendingRoom{started: app.startedSignal}
			h, err := NewHost(ctx, s, room, func(ctx context.Context, w WorkerRecord) (*Actor, error) {
				return newActor(ctx, s, w, app, room, ActorOptions{AppName: "App"})
			}, func(context.Context, teamup.HostCommand) (WorkerRecord, error) {
				t.Fatal("unexpected reserve")
				return WorkerRecord{}, nil
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer h.Close()
			h.EnableAsyncDispatch()
			err = h.Connect(ctx, teamup.HostCapabilityReport{Adapters: []teamup.AdapterCapabilities{{Adapter: id}}})
			if err == nil || errors.Is(err, context.DeadlineExceeded) {
				t.Fatal("fixture did not observe autonomous launch", err)
			}
			v, err := h.Link(ctx, w.MemberID, ActorEvent{}) // mailbox barrier after recovery
			if err != nil {
				t.Fatal(err)
			}
			_, journalErr := s.loadOperation(ctx, w.MemberID)
			_, outcomeErr := s.loadOutcome(ctx, "change")
			if v.OperationID != "change" || journalErr != nil {
				t.Fatalf("interrupted change lost before authenticated join: operation=%q durable_journal=%v outcome=%v state=%s nonce=%v", v.OperationID, journalErr, outcomeErr, v.Worker.State, v.Worker.LaunchNonce)
			}
			joined, err := h.Link(ctx, w.MemberID, ActorEvent{Connector: &ConnectorState{Nonce: *v.Worker.LaunchNonce, RoomJoined: true, Reachable: true}})
			if err != nil {
				t.Fatal(err)
			}
			result, err := s.loadOutcome(ctx, "change")
			if err != nil || result.Outcome != "done" || joined.OperationID != "" || value(joined.Worker.Model) != "new" {
				t.Fatal(result, joined, err)
			}
		})
	}
}
