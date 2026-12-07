package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

// roomCommit is the per-step replay projection used by the actor. In the
// normative store, request bytes live on the step and only the operation's
// commit point changes commit_state. The actor supplies that mapping and
// persistence/transport; this helper owns no writer, loop or goroutine.
type roomCommit struct {
	State   string
	Route   string
	Request json.RawMessage
}

type roomCommitDecision int

const (
	roomCommitPending roomCommitDecision = iota
	roomCommitFinish
	roomCommitUndo
)

func cloneRoomCommit(saved roomCommit) roomCommit {
	saved.Request = append(json.RawMessage(nil), saved.Request...)
	return saved
}

// commitLocal records a switch/native/read-back commit without fabricating an
// HTTP request. The actor supplies one transaction that marks the step done,
// applies its worker-row change, and stores this commit state together. A
// failed transaction is returned; no new durable state may be published.
func commitLocal(saved roomCommit, persist func(roomCommit) error) (roomCommit, error) {
	if saved.State != "none" && saved.State != "committed" {
		return roomCommit{}, fmt.Errorf("cannot commit locally from %q", saved.State)
	}
	if saved.Route != "" || saved.Request != nil {
		return roomCommit{}, errors.New("local commit has a room request")
	}
	if saved.State == "committed" {
		return saved, nil
	}
	next := roomCommit{State: "committed"}
	if err := persist(next); err != nil {
		return roomCommit{}, err
	}
	return next, nil
}

// prepareRoomCommit must finish before any send. It freezes the request bytes
// so a later change to a report or caller buffer cannot alter a replay.
func prepareRoomCommit(route string, request json.RawMessage, persist func(roomCommit) error) (roomCommit, error) {
	if route == "" || !json.Valid(request) {
		return roomCommit{}, errors.New("invalid room commit request")
	}
	saved := cloneRoomCommit(roomCommit{State: "in_flight", Route: route, Request: request})
	if err := persist(cloneRoomCommit(saved)); err != nil {
		return roomCommit{}, err
	}
	return saved, nil
}

// resolveRoomCommit resolves an uncertain commit exactly once per actor invocation/connect.
// On restart, none undoes, committed finishes, and in_flight replays the
// persisted request. No answer leaves it in_flight; it must never cause undo.
func resolveRoomCommit(ctx context.Context, saved roomCommit, persist func(roomCommit) error, send func(context.Context, string, json.RawMessage) error) (roomCommitDecision, error) {
	switch saved.State {
	case "none":
		return roomCommitUndo, nil
	case "committed":
		return roomCommitFinish, nil
	case "in_flight":
		if saved.Route == "" || !json.Valid(saved.Request) {
			return roomCommitPending, errors.New("in_flight room commit has no exact request")
		}
	default:
		return roomCommitPending, fmt.Errorf("invalid room commit state %q", saved.State)
	}
	if err := send(ctx, saved.Route, append(json.RawMessage(nil), saved.Request...)); err != nil {
		var refusal *teamup.ResponseError
		if errors.As(err, &refusal) && refusal.Status >= 400 && refusal.Status < 500 {
			return roomCommitUndo, err
		}
		return roomCommitPending, err
	}
	saved.State = "committed"
	if err := persist(cloneRoomCommit(saved)); err != nil {
		// The room may already have applied it. The durable in_flight request
		// remains the recovery authority; replay it rather than undoing.
		return roomCommitPending, err
	}
	return roomCommitFinish, nil
}
