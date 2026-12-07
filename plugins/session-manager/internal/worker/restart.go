package worker

import (
	"context"
	"fmt"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
)

// journalStep is the exact steps_json entry in the normative host store.
// A resolution of "not done" is not another stored status: the actor removes
// or retries the pending entry as part of its undo/forward decision.
type journalStep struct {
	Step     string       `json:"step"`
	Status   string       `json:"status"`
	Attempts int          `json:"attempts"`
	Detail   *string      `json:"detail,omitempty"`
	Reason   string       `json:"reason,omitempty"`
	Request  *stepRequest `json:"request,omitempty"`
}

type stepRequest struct {
	Route string `json:"route"`
	Body  string `json:"body"`
}

type notUndoneStep struct {
	Step   string `json:"step"`
	Reason string `json:"reason"`
	Detail string `json:"detail"`
}

type pendingAction int

const (
	pendingNotDone pendingAction = iota
	pendingDone
	pendingNotUndone
	pendingReplayReport
)

type pendingEffectInput struct {
	Step         journalStep
	Subject      adapter.Subject
	Folder       string
	AppName      string
	Model        string
	Effort       adapter.Effort
	RemoveOption string
}

type pendingEffectResolution struct {
	Action         pendingAction
	ModelConfirmed bool
	FailureText    string
	NotUndone      *notUndoneStep
}

// resolvePendingEffect is the resolver for pending effects, called by the actor
// before choosing undo or finish. It never repeats Create, SetModel, Compact or
// AbortTurn. An error leaves the durable pending entry unresolved. The caller
// persists the resolution before advancing; remote reports use the persisted
// request through resolveRoomCommit rather than constructing another report.
// This owns no state, writer, process map, retry loop or goroutine.
func resolvePendingEffect(ctx context.Context, in pendingEffectInput, app adapter.Adapter) (pendingEffectResolution, error) {
	if in.Step.Status != "pending" {
		return pendingEffectResolution{}, fmt.Errorf("step %q is not pending", in.Step.Step)
	}
	if err := ctx.Err(); err != nil {
		return pendingEffectResolution{}, err
	}
	switch in.Step.Step {
	case "reserve", "set_switch", "snapshot", "delete_record", "adopt", "await_join", "archive_old":
		return pendingEffectResolution{Action: pendingNotDone}, nil
	case "create_conversation":
		if app != nil && app.ID() == "claude-stream-json" {
			return pendingEffectResolution{Action: pendingNotDone}, nil
		}
		detail := fmt.Sprintf("The host restarted while creating a conversation in %s; one may have been left in %s.", in.Folder, in.AppName)
		return pendingEffectResolution{
			Action:      pendingNotUndone,
			FailureText: errHostRestarted.Error(),
			NotUndone:   &notUndoneStep{Step: "create_conversation", Reason: "unknown_effect", Detail: detail},
		}, nil
	case "rebind", "report_running":
		return pendingEffectResolution{Action: pendingReplayReport}, nil
	case "compact", "abort":
		return pendingEffectResolution{Action: pendingNotDone, FailureText: errHostRestarted.Error()}, nil
	case "start_app", "stop_old", "stop_app":
		if app == nil {
			return pendingEffectResolution{}, fmt.Errorf("pending %s has no adapter", in.Step.Step)
		}
		if err := app.Stop(ctx, in.Subject); err != nil {
			return pendingEffectResolution{}, err
		}
		return pendingEffectResolution{Action: pendingNotDone}, nil
	case "set_model", "read_back":
		if app == nil {
			return pendingEffectResolution{}, fmt.Errorf("pending %s has no adapter", in.Step.Step)
		}
		model, effort, err := app.ReadModel(ctx, in.Subject)
		if err != nil {
			return pendingEffectResolution{}, err
		}
		if model == in.Model && equalEffort(effort, in.Effort) {
			return pendingEffectResolution{Action: pendingDone, ModelConfirmed: true}, nil
		}
		return pendingEffectResolution{Action: pendingNotDone}, nil
	case "apply_option":
		// Adapter disposition methods implement already-gone as success. No
		// error prose is interpreted here as proof of native deletion.
		if in.RemoveOption == "keep" {
			return pendingEffectResolution{Action: pendingDone}, nil
		}
		if in.RemoveOption != "archive" && in.RemoveOption != "delete" {
			return pendingEffectResolution{}, fmt.Errorf("invalid remove option %q", in.RemoveOption)
		}
		if app == nil {
			return pendingEffectResolution{}, fmt.Errorf("pending apply_option has no adapter")
		}
		var err error
		if in.RemoveOption == "archive" {
			err = app.ArchiveSession(ctx, in.Subject)
		} else {
			err = deleteSession(ctx, app, in.Subject, in.Folder)
		}
		if err != nil {
			return pendingEffectResolution{}, err
		}
		return pendingEffectResolution{Action: pendingDone}, nil
	default:
		return pendingEffectResolution{}, fmt.Errorf("unknown pending step %q", in.Step.Step)
	}
}

func equalEffort(a, b adapter.Effort) bool {
	return (a == nil && b == nil) || (a != nil && b != nil && *a == *b)
}

// File-backed adapters can use the stored worker folder to resolve a session.
func deleteSession(ctx context.Context, app adapter.Adapter, subject adapter.Subject, folder string) error {
	if app, ok := app.(interface {
		DeleteSessionInFolder(context.Context, adapter.Subject, string) error
	}); ok {
		return app.DeleteSessionInFolder(ctx, subject, folder)
	}
	return app.DeleteSession(ctx, subject)
}
