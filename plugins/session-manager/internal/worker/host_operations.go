package worker

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claude"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

// advance runs a single journal step; its caller stays in the same actor until
// the operation finishes or must await a connector/connect event. Native calls
// are bracketed by durable pending/done writes, not speculative state.
func (a *Actor) advance(ctx context.Context) (bool, error) {
	if a.operation.Phase == "undo" {
		return false, a.undo(ctx)
	}
	op := cloneOperation(*a.operation)
	steps := operationSteps[op.Kind]
	limitedStart := op.Kind == "start" && a.worker.State == "limited"
	if limitedStart {
		steps = []string{"set_switch"}
	}
	index := -1
	for i, s := range op.Steps {
		if s.Status == "pending" {
			index = i
			break
		}
	}
	if index < 0 {
		if len(op.Steps) == len(steps) {
			var result json.RawMessage
			var text string
			if op.Kind == "clear" {
				for _, step := range op.Steps {
					if step.Step == "remove_old" {
						text = value(step.Detail)
						break
					}
				}
			}
			if op.Kind == "remove" {
				text = a.removeResultText()
				conversation := map[string]string{"keep": "kept", "archive": "archived", "delete": "deleted"}[a.removeOption()]
				result, _ = json.Marshal(struct {
					Type         string `json:"type"`
					Conversation string `json:"conversation"`
				}{"remove", conversation})
			}
			if err := a.complete(ctx, "done", text, result, op.Kind == "remove"); err != nil {
				return false, err
			}
			if limitedStart {
				_, err := a.post(ctx, ActorEvent{LimitResumeManual: true})
				return false, err
			}
			return false, nil
		}
		index = len(op.Steps)
		op.Steps = append(op.Steps, journalStep{Step: steps[index], Status: "pending"})
		if steps[index] == "rebind" || steps[index] == "report_running" {
			if err := a.prepareRemote(ctx, op, index); err != nil {
				return true, err
			}
			op = cloneOperation(*a.operation)
		} else if err := a.write(ctx, cloneWorker(a.worker), &op); err != nil {
			return true, err
		}
	}
	step := op.Steps[index].Step
	if step == "rebind" || step == "report_running" {
		return a.remoteStep(ctx, index)
	}
	if step == "await_join" && !a.joined {
		return true, nil
	}
	w := cloneWorker(a.worker)
	var effectErr error
	switch step {
	case "reserve", "snapshot":
		// reserve is inserted atomically with the first pending entry. The
		// following transaction confirms that local step; snapshot was saved then.
	case "set_switch":
		w.RunSwitch = "run"
		if op.Kind == "stop" {
			w.RunSwitch = "stopped"
		} else if w.State != "limited" {
			w.State = "starting"
			w.SubState = nil
			w.Reason = nil
			w.RecoveringSinceUS = nil
		}
	case "create_conversation":
		var template map[string]json.RawMessage
		if err := json.Unmarshal(w.TemplateJSON, &template); err != nil {
			return true, err
		}
		subject, err := a.app.Create(ctx, w.Folder, template, value(w.Model), w.Effort)
		effectErr = err
		if err == nil {
			w.SubjectNamespace = &subject.Namespace
			w.SubjectValue = &subject.Value
			if a.options.Log != nil {
				a.options.Log(fmt.Sprintf("worker %s: created conversation %s:%s in %s", w.MemberID, subject.Namespace, oneLine(subject.Value), oneLine(w.Folder)))
			}
		}
	case "adopt":
		var args struct {
			Conversation string `json:"conversation"`
		}
		if err := json.Unmarshal(op.Args, &args); err != nil {
			return true, err
		}
		subject, folder, err := a.app.Adopt(ctx, args.Conversation)
		effectErr = err
		if err == nil {
			w.SubjectNamespace = &subject.Namespace
			w.SubjectValue = &subject.Value
			w.Folder = folder
		}
	case "stop_old", "stop_app":
		effectErr = a.stopApp(ctx, a.subject())
		if effectErr == nil {
			a.appEvents = nil
			a.joinAlarm.clear()
			w.LaunchNonce = nil
			a.joined = false
			if op.Kind == "stop" {
				w.State = "stopped"
				w.SubState = nil
				w.Reason = nil
				w.RecoveringSinceUS = nil
			}
		}
	case "remove_old":
		warning, err := a.removeOldConversation(ctx, op, w.Folder)
		if err != nil {
			return true, err
		}
		op.Steps[index].Detail = warning
	case "start_app":
		nonce, err := a.startApp(ctx, w)
		effectErr = err
		if err == nil {
			w.LaunchNonce = &nonce
			w.State = "starting"
			w.SubState = nil
			w.Reason = nil
			w.RecoveringSinceUS = nil
			a.joined = false
		}
	case "await_join":
		a.recordSuccessfulStart(ctx, &w)
		w.State = "running"
		// Joining authenticates the connector; it does not replace a native
		// observation received while the launch was waiting for that join.
		if w.SubState == nil {
			w.SubState = stringPtr("idle")
		}
		w.Reason = nil
		w.RecoveringSinceUS = nil
	case "compact":
		effectErr = a.app.Compact(ctx, a.subject())
	case "abort":
		effectErr = a.app.AbortTurn(ctx, a.subject())
	case "set_model", "read_back":
		model, effort, err := a.modelStep(ctx, step, w, op.Args)
		effectErr = err
		if err == nil && step == "read_back" {
			w.Model = &model
			w.Effort = effort
		}
	case "apply_option":
		switch a.removeOption() {
		case "keep":
		case "archive":
			effectErr = a.app.ArchiveSession(ctx, a.subject())
		case "delete":
			effectErr = deleteSession(ctx, a.app, a.subject(), w.Folder)
		default:
			return true, errors.New("invalid removal option")
		}
	case "delete_record":
		// Deletion and cascade occur with the outcome in complete's transaction;
		// no crash can erase the journal without leaving a durable result.
	default:
		return true, fmt.Errorf("unknown operation step %q", step)
	}
	if effectErr != nil {
		if step == "start_app" && op.Commit.State != "committed" {
			if missing, ok := effectErr.(missingFolderError); ok {
				text := fmt.Sprintf("The folder %s doesn't exist on the machine that runs this agent.", missing)
				return false, a.beginUndo(ctx, text)
			}
			a.logNativeStartFailure(effectErr)
		}
		if step == "set_model" && a.applyingModel != nil && errors.Is(effectErr, claude.ErrNotIdle) {
			// Only snapshot ran. The definite no-effect refusal lets us drop
			// this journal without a result and await the app-started turn.
			if _, err := a.store.db.ExecContext(ctx, `DELETE FROM operation WHERE member_id=? AND command_id=?`, op.MemberID, op.CommandID); err != nil {
				return true, err
			}
			a.waitingModel = a.applyingModel
			a.applyingModel = nil
			a.operation = nil
			a.modelDeadline = time.Time{}
			return false, nil
		}
		if step == "set_model" && w.State == "limited" && errors.Is(effectErr, claude.ErrNotIdle) {
			return false, a.beginUndo(ctx, errModelConfirmation.Error())
		}
		if step == "set_model" && a.options.ModelStep == nil {
			op.Steps[index].Status = "done"
			if err := a.write(ctx, w, &op); err != nil {
				return true, err
			}
		}
		return a.effectFailed(ctx, effectErr)
	}
	op.Steps[index].Status = "done"
	if commitPoint(op.Kind, step) && op.Commit.State != "committed" {
		_, err := commitLocal(op.Commit, func(commit roomCommit) error { op.Commit = commit; return a.write(ctx, w, &op) })
		return false, err
	}
	return false, a.write(ctx, w, &op)
}

// The first pending mark of a remote step includes the exact request in the
// same transaction. There is no crash window with an un-replayable pending row.
func (a *Actor) prepareRemote(ctx context.Context, op operationRecord, index int) error {
	report := a.workerReport()
	// A durable command request must not retain transient turn failure text.
	report.ReasonDetail = nil
	if op.Steps[index].Step == "rebind" {
		report.Rebind = &teamup.WorkerRebind{CommandID: op.CommandID, Subject: teamup.WorkerSubject{Namespace: value(a.worker.SubjectNamespace), Value: value(a.worker.SubjectValue)}}
	}
	body, err := json.Marshal(report)
	if err != nil {
		return err
	}
	_, err = prepareRoomCommit("PUT /v1/hosts/self/workers/"+op.MemberID, body, func(saved roomCommit) error {
		op.Steps[index].Request = &stepRequest{Route: saved.Route, Body: string(saved.Request)}
		if commitPoint(op.Kind, op.Steps[index].Step) {
			op.Commit.State = "in_flight"
		}
		return a.write(ctx, cloneWorker(a.worker), &op)
	})
	return err
}
func (a *Actor) remoteStep(ctx context.Context, index int) (bool, error) {
	op := cloneOperation(*a.operation)
	step := op.Steps[index]
	isCommit := commitPoint(op.Kind, step.Step)
	persist := func(saved roomCommit) error {
		next := cloneOperation(*a.operation)
		next.Steps[index].Request = &stepRequest{Route: saved.Route, Body: string(saved.Request)}
		if saved.State == "committed" {
			next.Steps[index].Status = "done"
		}
		if isCommit {
			next.Commit.State = saved.State
		}
		return a.write(ctx, cloneWorker(a.worker), &next)
	}
	if step.Request == nil {
		return true, errors.New("pending remote step has no persisted request")
	}
	saved := roomCommit{State: "in_flight", Route: step.Request.Route, Request: json.RawMessage(step.Request.Body)}
	decision, err := resolveRoomCommit(ctx, saved, persist, func(ctx context.Context, route string, body json.RawMessage) error {
		expected := "PUT /v1/hosts/self/workers/" + op.MemberID
		if route != expected {
			return errors.New("journal report route does not match worker")
		}
		return a.room.PutWorkerReport(ctx, op.MemberID, body)
	})
	switch decision {
	case roomCommitPending:
		a.waitingConnect = true
		return true, err
	case roomCommitUndo:
		if err == nil {
			err = errHostRestarted
		}
		text, refused := roomRefusalText(a.options.Log, step.Step, err)
		if !refused {
			text = a.failureText(err)
		}
		return false, a.beginUndo(ctx, text)
	case roomCommitFinish:
		if step.Step == "report_running" {
			// The app may have finished a turn or changed its background
			// work while the exact commit report was pending.
			var submitted teamup.WorkerReport
			if json.Unmarshal(saved.Request, &submitted) == nil {
				current := a.workerReport()
				if submitted.BackgroundTasks != current.BackgroundTasks ||
					value(submitted.Reason) != value(current.Reason) ||
					value(submitted.ReasonDetail) != value(current.ReasonDetail) {
					a.report(ctx)
				}
			}
		}
		return false, nil
	default:
		return true, errors.New("invalid room commit decision")
	}
}
func (a *Actor) effectFailed(ctx context.Context, err error) (bool, error) {
	op := a.operation
	if a.dismissalPending() {
		a.waitingConnect = true
		return true, nil
	}
	if op.Kind == "remove" {
		text := a.failureText(err)
		raw, _ := json.Marshal(struct {
			Type         string `json:"type"`
			Conversation string `json:"conversation"`
			Reason       string `json:"reason"`
		}{"remove", "unchanged", text})
		o := outcomeRecord{CommandID: op.CommandID, MemberID: op.MemberID, Outcome: "failed", Text: text, Result: raw, RecordedAtUS: a.options.Now().UTC().UnixMicro()}
		if previous, e := a.store.loadOutcome(ctx, o.CommandID); e == nil {
			o = previous
		} else if !errors.Is(e, sql.ErrNoRows) {
			return true, e
		}
		if e := a.store.saveOutcome(ctx, o); e != nil {
			return true, e
		}
		a.reportOutcome(ctx, o)
		a.waitingConnect = true
		return true, nil
	}
	if op.Commit.State == "committed" {
		if op.Kind == "start" || op.Kind == "clear" {
			if _, missing := err.(missingFolderError); !missing {
				if e := a.stopApp(ctx, a.subject()); e != nil {
					return true, e
				}
			}
			if e := a.failAppStart(ctx, err); e != nil {
				return true, e
			}
			return false, a.complete(ctx, "done", "", nil, false)
		}
		// Stop has taken effect through its switch, but a failed process closure
		// must be retried at reconnect before reporting completion.
		a.waitingConnect = true
		return true, err
	}
	return false, a.beginUndo(ctx, a.failureText(err))
}

// failureText is the text an error gives a result; a replaced error
// is logged once per call.
func (a *Actor) failureText(err error) string {
	if op := a.operation; op != nil && op.Commit.State != "committed" && (op.Kind == "create" || op.Kind == "add_existing") {
		if text, ok := a.appQuitText(err); ok {
			// The text sends the person to the host's log, so the log has the
			// app's words whichever step the app quit in; an identical line
			// written for the same failure is not repeated.
			a.logNativeStartFailure(err)
			return text
		}
	}
	if errors.Is(err, adapter.ErrUnsupported) {
		var userActionErr *adapter.UserActionError
		if !errors.As(err, &userActionErr) {
			return a.capabilityText(a.operation.Kind)
		}
	}
	return peopleText(a.options.Log, a.operation.CommandID, a.operation.Kind, a.operation.MemberID, err)
}
func (a *Actor) capabilityText(kind string) string {
	if a.options.CapabilityRefusal != nil {
		if text := a.options.CapabilityRefusal(kind); text != "" {
			return text
		}
	}
	verb := map[string]string{"compact": "compact", "remove": "delete", "clear": "delete"}[kind]
	if kind == "stop_task" {
		return a.options.AppName + " can't stop a running task from Teamup."
	}
	return a.options.AppName + " can't " + verb + " a conversation from Teamup."
}

// resume resolves every pending effect before selecting the frozen commit
// decision. In particular a precommit Create rebind replays its stored bytes
// without advancing the operation's commit_state.
func (a *Actor) resume(ctx context.Context) error {
	if a.operation == nil {
		return nil
	}
	if a.worker.State == "limited" && a.operation.Kind == "change_model" && a.operation.Commit.State != "committed" {
		// A failed launch leaves the process down, and the next startup will apply the old pair
		// at its next start. There's no live app to read back or restore.
		return a.failLostModelChange(ctx)
	}
	for i := 0; i < len(a.operation.Steps); i++ {
		step := a.operation.Steps[i]
		if step.Status != "pending" {
			continue
		}
		if step.Request != nil {
			wait, err := a.remoteStep(ctx, i)
			if err != nil {
				return err
			}
			if wait {
				return errors.New("remote step is awaiting reconnect")
			}
			continue
		}
		var args struct {
			Model  string  `json:"model"`
			Effort *string `json:"effort"`
		}
		if err := json.Unmarshal(a.operation.Args, &args); err != nil {
			return err
		}
		r, err := resolvePendingEffect(ctx, pendingEffectInput{Step: step, Subject: a.subject(), Folder: a.worker.Folder, AppName: a.options.AppName, Model: args.Model, Effort: args.Effort, RemoveOption: a.removeOption()}, a.app)
		if err != nil {
			return err
		}
		op := cloneOperation(*a.operation)
		switch r.Action {
		case pendingDone:
			op.Steps[i].Status = "done"
		case pendingNotUndone:
			op.Steps[i].Status = "not_undone"
			op.Steps[i].Reason = r.NotUndone.Reason
			op.Steps[i].Detail = &r.NotUndone.Detail
		case pendingNotDone:
			// A not-done effect is omitted from reverse undo. If committed, its
			// exact forward step is left pending to run/attach again.
			if op.Commit.State != "committed" {
				op.Steps = append(op.Steps[:i], op.Steps[i+1:]...)
				i--
			}
		case pendingReplayReport:
			return errors.New("pending remote step has no persisted request")
		}
		w := cloneWorker(a.worker)
		if r.ModelConfirmed && op.Kind == "change_model" {
			op.Commit.State = "committed"
			w.Model = &args.Model
			w.Effort = args.Effort
		}
		if r.FailureText != "" && op.Commit.State != "committed" {
			text := r.FailureText // finishUndo adds the not-undone sentence.
			op.Phase = "undo"
			op.FailureText = &text
		}
		if err := a.write(ctx, w, &op); err != nil {
			return err
		}
	}
	if a.operation.Commit.State != "committed" && a.operation.Phase == "forward" {
		return a.beginUndo(ctx, errHostRestarted.Error())
	}
	return nil
}
func (a *Actor) undo(ctx context.Context) error {
	op := cloneOperation(*a.operation)
	for i := len(op.Steps) - 1; i >= 0; i-- {
		step := op.Steps[i]
		if step.Status != "done" {
			continue
		}
		// attempts is written before the call: crashes cannot reset the bound.
		var last error
		attempted := false
		for step.Attempts < 3 {
			delay := time.Second << step.Attempts
			if err := a.options.Wait(ctx, delay); err != nil {
				return err
			}
			step.Attempts++
			op.Steps[i] = step
			if err := a.write(ctx, cloneWorker(a.worker), &op); err != nil {
				return err
			}
			attempted = true
			last = a.undoEffect(ctx, step.Step)
			_, missing := last.(missingFolderError)
			if last == nil || missing || errors.Is(last, adapter.ErrUnsupported) {
				break
			}
		}
		op = cloneOperation(*a.operation)
		step = op.Steps[i]
		w := cloneWorker(a.worker)
		if missing, ok := last.(missingFolderError); ok {
			step.Status = "not_undone"
			step.Reason = string(folderMissing)
			step.Detail = stringPtr(missing.Error())
			a.markFolderMissing(&w, missing)
		} else if attempted && last == nil {
			step.Status = "undone"
			step.Reason = ""
			step.Detail = nil
		} else {
			step.Status = "not_undone"
			step.Reason = "app_error"
			detail := "The host restarted during this command."
			if last != nil {
				detail = last.Error()
			}
			if errors.Is(last, adapter.ErrUnsupported) {
				step.Reason = "unsupported"
			}
			step.Detail = &detail
		}
		op.Steps[i] = step
		if err := a.write(ctx, w, &op); err != nil {
			return err
		}
	}
	// Clear's snapshot remains the worker's identity until the rebind commits.
	// Undo restores its confirmed pair even if native cleanup could not finish.
	if op.Kind == "clear" || op.Kind == "change_model" {
		var snapshot struct {
			Subject       teamup.WorkerSubject `json:"subject"`
			Model, Effort *string
		}
		if err := json.Unmarshal(op.Snapshot, &snapshot); err != nil {
			return err
		}
		w := cloneWorker(a.worker)
		w.Model = snapshot.Model
		w.Effort = snapshot.Effort
		if op.Kind == "clear" {
			w.SubjectNamespace = &snapshot.Subject.Namespace
			w.SubjectValue = &snapshot.Subject.Value
		}
		if err := a.write(ctx, w, &op); err != nil {
			return err
		}
	}
	return a.finishUndo(ctx)
}
func (a *Actor) undoEffect(ctx context.Context, step string) error {
	op := a.operation
	switch step {
	case "reserve", "rebind", "adopt", "await_join", "report_running", "snapshot", "read_back", "remove_old":
		return nil
	case "create_conversation":
		err := deleteSession(ctx, a.app, a.subject(), a.worker.Folder)
		if op.Kind == "create" && errors.Is(err, adapter.ErrUnsupported) {
			return a.app.ArchiveSession(ctx, a.subject())
		}
		return err
	case "start_app":
		return a.stopApp(ctx, a.subject())
	case "stop_old":
		if a.worker.RunSwitch != "run" {
			return nil
		}
		var snapshot struct {
			Subject       teamup.WorkerSubject `json:"subject"`
			Model, Effort *string
		}
		if err := json.Unmarshal(op.Snapshot, &snapshot); err != nil {
			return err
		}
		w := cloneWorker(a.worker)
		w.SubjectNamespace = &snapshot.Subject.Namespace
		w.SubjectValue = &snapshot.Subject.Value
		w.Model = snapshot.Model
		w.Effort = snapshot.Effort
		nonce, err := a.startApp(ctx, w)
		if err != nil {
			return err
		}
		w.LaunchNonce = &nonce
		w.State = "starting"
		w.SubState = nil
		w.Reason = nil
		w.RecoveringSinceUS = nil
		return a.write(ctx, w, a.operation)
	case "set_model":
		var snapshot struct {
			Model  string  `json:"model"`
			Effort *string `json:"effort"`
		}
		if err := json.Unmarshal(op.Snapshot, &snapshot); err != nil {
			return err
		}
		bounded, cancel := context.WithTimeout(ctx, appStartTimeout)
		defer cancel()
		return a.app.SetModel(bounded, a.subject(), snapshot.Model, snapshot.Effort)
	default:
		return fmt.Errorf("step %s has no undo", strings.TrimSpace(step))
	}
}

// removeOldConversation runs after the rebind. A native failure is recorded
// with the completed step so it can be reported even if the host restarts.
func (a *Actor) removeOldConversation(ctx context.Context, op operationRecord, folder string) (*string, error) {
	options := a.app.Static().RemoveOptions
	archive := slices.Contains(options, "archive")
	if !archive && !slices.Contains(options, "delete") {
		return nil, nil
	}
	var snapshot struct {
		Subject teamup.WorkerSubject `json:"subject"`
	}
	if err := json.Unmarshal(op.Snapshot, &snapshot); err != nil {
		return nil, err
	}
	subject := adapter.Subject{Namespace: snapshot.Subject.Namespace, Value: snapshot.Subject.Value}
	bounded, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var err error
	if archive {
		err = a.app.ArchiveSession(bounded, subject)
	} else {
		err = deleteSession(bounded, a.app, subject, folder)
	}
	if parent := ctx.Err(); parent != nil {
		return nil, parent
	}
	if err == nil {
		return nil, nil
	}
	if a.options.Log != nil {
		a.options.Log(oneLine(fmt.Sprintf("Couldn't remove %s's old conversation %s: %v.", a.options.AppName, subject.Value, err)))
	}
	return stringPtr(fmt.Sprintf("%s couldn't remove the old conversation; it was kept.", a.options.AppName)), nil
}

// oneLine keeps a logged name on its line: a folder name may hold line breaks.
func oneLine(text string) string {
	return strings.NewReplacer("\r", `\r`, "\n", `\n`).Replace(text)
}
