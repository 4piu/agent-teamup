package worker

import (
	"context"
	"encoding/json"
	"errors"
)

func (a *Actor) startPending(ctx context.Context, start Startup) error {
	if a.worker.State == "limited" {
		return nil
	}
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
		if e := a.handleAppLoss(ctx, w, err, true); e != nil {
			return e
		}
		if a.resumeAfterJoin {
			return a.failLostModelChange(ctx)
		}
		if _, missing := err.(missingFolderError); missing {
			return a.complete(ctx, "done", "", nil, false)
		}
		return nil
	}
	markStartupLaunch(&w, nonce)
	a.joined = false
	return a.write(ctx, w, op)
}

func markStartupLaunch(w *WorkerRecord, nonce string) {
	w.LaunchNonce = &nonce
	// A reopened recovery keeps its timestamp and warning until the app joins.
	if w.State != "recovering" {
		w.State = "starting"
		w.SubState = nil
		w.Reason = nil
		w.RecoveringSinceUS = nil
	}
}

func (a *Actor) readJoinedModel(ctx context.Context) error {
	read, cancel := context.WithTimeout(ctx, appStartTimeout)
	defer cancel()
	model, effort, err := a.app.ReadModel(read, a.subject())
	if err != nil {
		return err
	}
	w := cloneWorker(a.worker)
	if a.resumeAfterJoin {
		a.recordSuccessfulStart(ctx, &w)
		w.State = "running"
		if w.SubState == nil {
			w.SubState = stringPtr("idle")
		}
		w.Reason = nil
		w.RecoveringSinceUS = nil
		op := cloneOperation(*a.operation)
		if op.Phase == "forward" {
			var request struct {
				Model  string
				Effort *string
			}
			if err := json.Unmarshal(op.Args, &request); err != nil {
				return err
			}
			if model == request.Model && equalEffort(effort, request.Effort) {
				w.Model, w.Effort = &model, effort
				// Persist the entire confirmed operation before deleting it, so a
				// second crash cannot leave a native read pending before startup.
				op.Steps = nil
				for _, step := range operationSteps["change_model"] {
					op.Steps = append(op.Steps, journalStep{Step: step, Status: "done"})
				}
				op.Commit.State = "committed"
				if err := a.write(ctx, w, &op); err != nil {
					return err
				}
				a.resumeAfterJoin, a.resuming = false, false
				return a.complete(ctx, "done", "", nil, false)
			}
		}
		if err := a.write(ctx, w, &op); err != nil {
			return err
		}
		// Claude's uncommitted setting died with its process. Other apps
		// retain settings, so an interrupted native write must be undone.
		if a.app.ID() == "claude-stream-json" {
			return a.failLostModelChange(ctx)
		}
		for i := range op.Steps {
			if op.Steps[i].Step == "set_model" && op.Steps[i].Status == "pending" {
				op.Steps[i].Status = "done"
			}
		}
		if err := a.write(ctx, w, &op); err != nil {
			return err
		}
		a.resumeAfterJoin, a.resuming = false, false
		if op.Phase == "undo" {
			return nil
		}
		return a.beginUndo(ctx, errHostRestarted.Error())
	}
	w.Model = &model
	w.Effort = effort
	if err = a.write(ctx, w, a.operation); err != nil {
		return err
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
	return a.beginUndo(ctx, errHostRestarted.Error())
}
