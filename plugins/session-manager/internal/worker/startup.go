package worker

import (
	"context"
	"errors"
)

func (a *Actor) startPending(ctx context.Context, start Startup) error {
	op := a.operation
	// An operation the room admitted after this server start is live, not
	// interrupted. One loaded at open, or admitted before it, is covered.
	if at, ok := a.admittedAtUS[op.CommandID]; ok && at >= start.ServerStartedAtUS {
		return nil
	}
	relaunch := a.resumeAfterJoin
	if !relaunch && op.Commit.State == "committed" && (op.Kind == "start" || op.Kind == "clear") {
		for _, s := range op.Steps {
			if s.Step == "start_app" && s.Status == "done" {
				relaunch = true
			}
		}
	}
	if !relaunch {
		return nil
	}
	w := cloneWorker(a.worker)
	w.LaunchNonce = nil
	if start.Purpose == "server_start" {
		switch start.RestartPolicy {
		case "off":
			w.RunSwitch = "stopped"
		case "on":
			w.RunSwitch = "run"
		case "last_state":
		default:
			return errors.New("invalid restart policy")
		}
	}
	if w.RunSwitch == "stopped" {
		// An app this actor launched for the command is stopped with it.
		if err := a.stopCoveredLaunch(ctx); err != nil {
			return err
		}
		if err := a.writeStopped(ctx, w, op); err != nil {
			return err
		}
		if a.resumeAfterJoin {
			return a.failLostModelChange(ctx)
		}
		return a.complete(ctx, "done", "", nil, false)
	}
	nonce, err := a.startApp(ctx, w)
	if err != nil {
		return a.loseApp(ctx, err)
	}
	w.LaunchNonce = &nonce
	w.State = "starting"
	w.SubState = nil
	w.Reason = nil
	w.RecoveringSinceUS = nil
	a.joined = false
	return a.write(ctx, w, op)
}

func (a *Actor) readJoinedModel(ctx context.Context) error {
	read, cancel := context.WithTimeout(ctx, appStartTimeout)
	defer cancel()
	model, effort, err := a.app.ReadModel(read, a.subject())
	if err != nil {
		return err
	}
	w := cloneWorker(a.worker)
	w.Model = &model
	w.Effort = effort
	if a.resumeAfterJoin {
		w.State = "running"
		w.SubState = stringPtr("idle")
		w.Reason = nil
		w.RecoveringSinceUS = nil
	}
	if err = a.write(ctx, w, a.operation); err != nil {
		return err
	}
	if a.resumeAfterJoin {
		return a.failLostModelChange(ctx)
	}
	return nil
}

// The §9 Claude ruling: an uncommitted setting lived only in the dead
// process. Restart has restored the stored pair; neither native model step
// has an effect left to undo. Retain the local snapshot step for the journal.
func (a *Actor) failLostModelChange(ctx context.Context) error {
	op := cloneOperation(*a.operation)
	kept := op.Steps[:0]
	for _, s := range op.Steps {
		if s.Step != "set_model" && s.Step != "read_back" {
			kept = append(kept, s)
		}
	}
	op.Steps = kept
	if err := a.write(ctx, cloneWorker(a.worker), &op); err != nil {
		return err
	}
	a.resumeAfterJoin = false
	a.resuming = false
	return a.beginUndo(ctx, "The host restarted during this command.")
}
