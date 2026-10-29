package worker

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

// ActorOptions supplies host-local dependencies. StartApp and ModelStep are
// the concrete lifecycle/model implementations assigned to step 1c; the actor
// owns every mutation they return. They must not write the host store.
type ActorOptions struct {
	Now               func() time.Time
	Wait              func(context.Context, time.Duration) error
	AppName           string
	CapabilityRefusal func(string) string
	StartApp          func(context.Context, WorkerRecord) (string, error)
	ModelStep         func(context.Context, string, WorkerRecord, json.RawMessage) (string, *string, error)
}

// ActorEvent is the single input channel's vocabulary. A command waits behind
// an operation; app/connector events can complete its await_join step. Host
// pending-list fetch/dispatch is serialized before another list is fetched.
type ActorEvent struct {
	Command                            *teamup.HostCommand
	App                                *adapter.Event
	Connected, Heartbeat, RecoveryTick bool
	Connector                          *ConnectorState
	PendingList                        *PendingList
	Context                            *teamup.WorkerContext
	Quota                              []teamup.WorkerQuota
}
type ConnectorState struct {
	Nonce                 string
	RoomJoined, Reachable bool
	SubState              string
}
type PendingList struct {
	FetchedAtUS int64
	IDs         map[string]bool
}
type ActorView struct {
	Worker      WorkerRecord
	OperationID string
}
type actorReply struct {
	view ActorView
	err  error
}
type actorInput struct {
	event ActorEvent
	reply chan actorReply
}

type Actor struct {
	input           chan actorInput
	done            chan struct{}
	cancel          context.CancelFunc
	store           *HostStore
	app             adapter.Adapter
	room            HostRoom
	options         ActorOptions
	worker          WorkerRecord
	operation       *operationRecord
	queue           []teamup.HostCommand
	joined          bool
	reportPending   bool
	observedContext *teamup.WorkerContext
	quota           []teamup.WorkerQuota
	// resuming is consumed before any new command at load; an I/O failure
	// leaves it set so reconnect can finish resolution without a second writer.
	resuming       bool
	waitingConnect bool
}

func NewActor(ctx context.Context, s *HostStore, member string, app adapter.Adapter, room HostRoom, options ActorOptions) (*Actor, error) {
	w, err := s.loadWorker(ctx, member)
	if err != nil {
		return nil, err
	}
	return newActor(ctx, s, w, app, room, options)
}

// NewReservedActor creates the actor before reserve inserts its row. The
// caller resolves the immutable template entry and adapter for this command.
func NewReservedActor(ctx context.Context, s *HostStore, w WorkerRecord, app adapter.Adapter, room HostRoom, options ActorOptions) (*Actor, error) {
	if _, err := s.loadWorker(ctx, w.MemberID); err == nil {
		return nil, errors.New("worker already has an actor record")
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	return newActor(ctx, s, w, app, room, options)
}
func newActor(ctx context.Context, s *HostStore, w WorkerRecord, app adapter.Adapter, room HostRoom, options ActorOptions) (*Actor, error) {
	if app == nil || room == nil || app.ID() != w.Adapter {
		return nil, errors.New("worker adapter and room are required")
	}
	if options.Now == nil {
		options.Now = time.Now
	}
	if options.Wait == nil {
		options.Wait = func(ctx context.Context, d time.Duration) error {
			timer := time.NewTimer(d)
			defer timer.Stop()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-timer.C:
				return nil
			}
		}
	}
	if options.AppName == "" {
		return nil, errors.New("adapter display name is required")
	}
	if options.CapabilityRefusal == nil && app.ID() == "claude-stream-json" {
		options.CapabilityRefusal = claudeCapabilityRefusal
	}
	op, err := s.loadOperation(ctx, w.MemberID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	actorCtx, cancel := context.WithCancel(ctx)
	a := &Actor{input: make(chan actorInput), done: make(chan struct{}), cancel: cancel, store: s, app: app, room: room, options: options, worker: cloneWorker(w), quota: []teamup.WorkerQuota{}}
	if err == nil {
		a.operation = &op
		a.resuming = true
	}
	go a.run(actorCtx)
	return a, nil
}
func cloneActorEvent(event ActorEvent) ActorEvent {
	if event.Command != nil {
		c := *event.Command
		c.Args = append(json.RawMessage(nil), c.Args...)
		event.Command = &c
	}
	if event.PendingList != nil {
		p := PendingList{FetchedAtUS: event.PendingList.FetchedAtUS, IDs: map[string]bool{}}
		for k, v := range event.PendingList.IDs {
			p.IDs[k] = v
		}
		event.PendingList = &p
	}
	if event.Connector != nil {
		c := *event.Connector
		event.Connector = &c
	}
	if event.App != nil {
		e := *event.App
		event.App = &e
	}
	if event.Context != nil {
		c := *event.Context
		if c.WindowTokens != nil {
			x := *c.WindowTokens
			c.WindowTokens = &x
		}
		event.Context = &c
	}
	event.Quota = append([]teamup.WorkerQuota(nil), event.Quota...)
	return event
}
func (a *Actor) Handle(ctx context.Context, event ActorEvent) (ActorView, error) {
	event = cloneActorEvent(event)
	reply := make(chan actorReply, 1)
	select {
	case <-ctx.Done():
		return ActorView{}, ctx.Err()
	case <-a.done:
		return ActorView{}, errors.New("worker actor is closed")
	case a.input <- actorInput{event: event, reply: reply}:
	}
	select {
	case <-ctx.Done():
		return ActorView{}, ctx.Err()
	case <-a.done:
		return ActorView{}, errors.New("worker actor is closed")
	case r := <-reply:
		return r.view, r.err
	}
}
func (a *Actor) Close() { a.cancel(); <-a.done }
func (a *Actor) run(ctx context.Context) {
	defer close(a.done)
	for {
		select {
		case <-ctx.Done():
			return
		case input := <-a.input:
			err := a.handle(ctx, input.event)
			if err != nil { // Never keep a speculative in-memory write after failed SQL.
				if w, e := a.store.loadWorker(ctx, a.worker.MemberID); e == nil {
					a.worker = w
				}
				if op, e := a.store.loadOperation(ctx, a.worker.MemberID); e == nil {
					a.operation = &op
				} else if errors.Is(e, sql.ErrNoRows) {
					a.operation = nil
				}
			}
			view := ActorView{Worker: cloneWorker(a.worker)}
			if a.operation != nil {
				view.OperationID = a.operation.CommandID
			}
			input.reply <- actorReply{view: view, err: err}
		}
	}
}
func (a *Actor) handle(ctx context.Context, e ActorEvent) error {
	if a.resuming {
		if err := a.resume(ctx); err != nil {
			return err
		}
		a.resuming = false
	}
	if e.PendingList != nil {
		if err := a.store.pruneOutcomes(ctx, a.worker.MemberID, e.PendingList.FetchedAtUS, e.PendingList.IDs); err != nil {
			return err
		}
	}
	if e.Context != nil || e.Quota != nil {
		a.observedContext = e.Context
		a.quota = e.Quota
		if a.quota == nil {
			a.quota = []teamup.WorkerQuota{}
		}
		a.report(ctx)
	}
	if e.App != nil {
		if err := a.appEvent(ctx, *e.App); err != nil {
			return err
		}
	}
	if e.Connector != nil {
		c := e.Connector
		if joinedCurrentLaunch(value(a.worker.LaunchNonce), c.Nonce, c.RoomJoined) && c.Reachable {
			a.joined = true
			if a.operation == nil && a.worker.RunSwitch == "run" && (a.worker.State == "starting" || a.worker.State == "recovering") {
				w := cloneWorker(a.worker)
				w.State = "running"
				w.SubState = stringPtr("idle")
				w.Reason = nil
				w.RecoveringSinceUS = nil
				if c.SubState == "busy" {
					w.SubState = stringPtr("busy")
				}
				if err := a.write(ctx, w, nil); err != nil {
					return err
				}
			}
		} else if c.Nonce == value(a.worker.LaunchNonce) && !c.Reachable && a.worker.State == "running" {
			if err := a.loseApp(ctx, errors.New("connector disconnected")); err != nil {
				return err
			}
		}
	}
	if e.Command != nil {
		command := *e.Command
		if command.MemberID != a.worker.MemberID {
			return errors.New("command addressed to another worker")
		}
		if o, err := a.store.loadOutcome(ctx, command.ID); err == nil {
			// A failed Remove still owns a cleanup operation; duplicates never
			// execute it. Only connect resumes that operation.
			a.reportOutcome(ctx, o)
			return nil
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if a.operation != nil && command.ID == a.operation.CommandID {
			return nil
		}
		for _, queued := range a.queue {
			if queued.ID == command.ID {
				return nil
			}
		}
		a.queue = append(a.queue, command)
	}
	if e.Connected {
		if err := a.reportOutcomes(ctx); err != nil {
			return err
		}
		a.report(ctx)
	} else if e.Heartbeat && a.reportPending {
		a.report(ctx)
	}
	if e.RecoveryTick && a.worker.RunSwitch == "run" && a.worker.State == "recovering" && a.operation == nil {
		if a.options.StartApp == nil {
			return errors.New("concrete lifecycle is not installed")
		}
		nonce, err := a.options.StartApp(ctx, cloneWorker(a.worker))
		if err != nil {
			return a.loseApp(ctx, err)
		}
		w := cloneWorker(a.worker)
		w.LaunchNonce = &nonce
		a.joined = false
		if err := a.write(ctx, w, nil); err != nil {
			return err
		}
	}
	// A pending room request, Remove cleanup failure or unresolved native
	// effect retries only on connect, never on unrelated commands or heartbeats.
	if a.waitingConnect && !e.Connected {
		return nil
	}
	if e.Connected {
		a.waitingConnect = false
	}
	for {
		if a.operation == nil {
			if len(a.queue) == 0 {
				return nil
			}
			command := a.queue[0]
			a.queue = a.queue[1:]
			if err := a.admit(ctx, command); err != nil {
				return err
			}
			if a.operation == nil {
				continue
			}
		}
		wait, err := a.advance(ctx)
		if err != nil {
			return err
		}
		if wait {
			return nil
		}
	}
}
func (a *Actor) write(ctx context.Context, w WorkerRecord, op *operationRecord) error {
	w.UpdatedAtUS = a.options.Now().UTC().UnixMicro()
	if err := a.store.save(ctx, &w, op); err != nil {
		return err
	}
	changed := reportStateChanged(a.worker, w)
	a.worker = w
	a.operation = op
	if changed {
		a.report(ctx)
	}
	return nil
}
func reportStateChanged(old, next WorkerRecord) bool {
	return old.State != next.State || !reflect.DeepEqual(old.SubState, next.SubState) || !reflect.DeepEqual(old.Reason, next.Reason) || !reflect.DeepEqual(old.Model, next.Model) || !reflect.DeepEqual(old.Effort, next.Effort) || !reflect.DeepEqual(old.RecoveringSinceUS, next.RecoveringSinceUS)
}
func cloneWorker(w WorkerRecord) WorkerRecord {
	clone := func(p *string) *string {
		if p == nil {
			return nil
		}
		s := *p
		return &s
	}
	w.SubjectNamespace = clone(w.SubjectNamespace)
	w.SubjectValue = clone(w.SubjectValue)
	w.Model = clone(w.Model)
	w.Effort = clone(w.Effort)
	w.SubState = clone(w.SubState)
	w.Reason = clone(w.Reason)
	w.LaunchNonce = clone(w.LaunchNonce)
	if w.RecoveringSinceUS != nil {
		x := *w.RecoveringSinceUS
		w.RecoveringSinceUS = &x
	}
	w.TemplateJSON = append(json.RawMessage(nil), w.TemplateJSON...)
	return w
}
func cloneOperation(op operationRecord) operationRecord {
	op.Args = append(json.RawMessage(nil), op.Args...)
	op.Snapshot = append(json.RawMessage(nil), op.Snapshot...)
	op.Commit = cloneRoomCommit(op.Commit)
	op.Steps = append([]journalStep(nil), op.Steps...)
	for i, s := range op.Steps {
		if s.Request != nil {
			r := *s.Request
			op.Steps[i].Request = &r
		}
		if s.Detail != nil {
			x := *s.Detail
			op.Steps[i].Detail = &x
		}
	}
	if op.FailureText != nil {
		x := *op.FailureText
		op.FailureText = &x
	}
	return op
}
func value(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
func stringPtr(s string) *string { return &s }
func (a *Actor) subject() adapter.Subject {
	return adapter.Subject{Namespace: value(a.worker.SubjectNamespace), Value: value(a.worker.SubjectValue)}
}
func (a *Actor) appEvent(ctx context.Context, e adapter.Event) error {
	if a.worker.State == "removed" || a.worker.State == "stopped" || a.worker.State == "needs_you" {
		return nil
	}
	if e.Kind == adapter.Idle || e.Kind == adapter.Busy {
		if a.worker.State != "running" {
			return nil
		}
		sub := "idle"
		if e.Kind == adapter.Busy {
			sub = "busy"
		}
		w := cloneWorker(a.worker)
		w.SubState = &sub
		return a.write(ctx, w, a.operation)
	}
	if e.Kind != adapter.Exited && e.Kind != adapter.Error {
		return errors.New("unknown app event")
	}
	if a.operation != nil {
		if a.operation.Kind == "create" || a.operation.Kind == "add_existing" || a.operation.Kind == "clear" || a.operation.Kind == "start" {
			err := e.Err
			if err == nil {
				err = errors.New("The host restarted during this command.")
			}
			if a.operation.Commit.State != "committed" {
				return a.beginUndo(ctx, err.Error())
			}
			if err := a.app.Stop(ctx, a.subject()); err != nil {
				return err
			}
			if err := a.loseApp(ctx, e.Err); err != nil {
				return err
			}
			return a.complete(ctx, "done", "", nil, false)
		}
	}
	return a.loseApp(ctx, e.Err)
}
func (a *Actor) loseApp(ctx context.Context, err error) error {
	if a.worker.RunSwitch != "run" || a.worker.State == "removed" || a.worker.State == "needs_you" {
		return nil
	}
	w := cloneWorker(a.worker)
	w.SubState = nil
	w.LaunchNonce = nil
	a.joined = false
	class := a.app.Classify(err)
	if class == adapter.Recoverable {
		w.State = "recovering"
		w.Reason = nil
		if w.RecoveringSinceUS == nil {
			since := a.options.Now().UTC().UnixMicro()
			w.RecoveringSinceUS = &since
		}
	} else {
		classes := map[adapter.Class]failureClass{adapter.AuthRequired: authRequired, adapter.QuotaExhausted: quotaExhausted, adapter.SetupRequired: setupRequired, adapter.ConversationUnavailable: conversationUnavailable}
		c, ok := classes[class]
		if !ok {
			return errors.New("invalid adapter failure classification")
		}
		detail := ""
		if err != nil {
			detail = err.Error()
		}
		text, e := needsYouText(c, a.options.AppName, detail)
		if e != nil {
			return e
		}
		w.State = "needs_you"
		w.Reason = &text
		w.RecoveringSinceUS = nil
	}
	return a.write(ctx, w, a.operation)
}

var operationSteps = map[string][]string{
	"create":       {"reserve", "create_conversation", "rebind", "start_app", "await_join", "report_running"},
	"add_existing": {"reserve", "adopt", "start_app", "await_join", "report_running"},
	"clear":        {"stop_old", "create_conversation", "rebind", "start_app", "await_join"},
	"change_model": {"snapshot", "set_model", "read_back"},
	"start":        {"set_switch", "start_app", "await_join"}, "stop": {"set_switch", "stop_app"},
	"compact": {"compact"}, "stop_task": {"abort"}, "remove": {"stop_app", "apply_option", "delete_record"},
}

func (a *Actor) admit(ctx context.Context, c teamup.HostCommand) error {
	if _, ok := operationSteps[c.Kind]; !ok {
		return fmt.Errorf("unknown host command %q", c.Kind)
	}
	if c.ID == "" || !json.Valid(c.Args) {
		return errors.New("invalid host command")
	}
	if c.Kind != "create" && c.Kind != "add_existing" {
		reason := ""
		if a.worker.State == "needs_you" {
			reason = "setup_required"
			if value(a.worker.Reason) == "The conversation can't be opened. Clear it to start a new one, or remove the worker." {
				reason = "conversation_unavailable"
			}
		}
		refusal, err := admitCommand(a.worker.State, value(a.worker.SubState), reason, c.Kind, func(kind string) string {
			if a.options.CapabilityRefusal != nil {
				return a.options.CapabilityRefusal(kind)
			}
			return ""
		})
		if err != nil {
			return err
		}
		if refusal != "" {
			return a.recordRefusal(ctx, c, refusal)
		}
	}
	op := operationRecord{MemberID: c.MemberID, CommandID: c.ID, Kind: c.Kind, Args: append(json.RawMessage(nil), c.Args...), Phase: "forward", Steps: []journalStep{}, Snapshot: json.RawMessage(`{}`), Commit: roomCommit{State: "none"}, StartedAtUS: a.options.Now().UTC().UnixMicro()}
	if c.Kind == "clear" || c.Kind == "change_model" {
		snapshot := map[string]any{"model": a.worker.Model, "effort": a.worker.Effort}
		if c.Kind == "clear" {
			snapshot["subject"] = teamup.WorkerSubject{Namespace: value(a.worker.SubjectNamespace), Value: value(a.worker.SubjectValue)}
		}
		raw, err := json.Marshal(snapshot)
		if err != nil {
			return err
		}
		op.Snapshot = raw
	}
	w := cloneWorker(a.worker)
	if c.Kind == "remove" {
		op.Snapshot = append(json.RawMessage(nil), c.Args...)
		op.Commit.State = "committed"
		w.State = "removed"
		w.SubState = nil
		w.Reason = nil
		w.RecoveringSinceUS = nil
	}
	if c.Kind == "create" || c.Kind == "add_existing" {
		w.State = "starting"
		w.SubState = nil
		w.RunSwitch = "run"
		w.Reason = nil
		w.RecoveringSinceUS = nil
	}
	// First pending step, snapshot and reserve are one transaction. No native
	// effect can run before this write returns.
	op.Steps = append(op.Steps, journalStep{Step: operationSteps[c.Kind][0], Status: "pending"})
	return a.write(ctx, w, &op)
}
func (a *Actor) recordRefusal(ctx context.Context, c teamup.HostCommand, text string) error {
	o := outcomeRecord{CommandID: c.ID, MemberID: c.MemberID, Outcome: "refused", Text: text, RecordedAtUS: a.options.Now().UTC().UnixMicro()}
	if err := a.store.saveOutcome(ctx, o); err != nil {
		return err
	}
	a.reportOutcome(ctx, o)
	return nil
}
func commitPoint(kind, step string) bool {
	switch kind {
	case "create", "add_existing":
		return step == "report_running"
	case "clear":
		return step == "rebind"
	case "change_model":
		return step == "read_back"
	case "start", "stop":
		return step == "set_switch"
	case "compact":
		return step == "compact"
	case "stop_task":
		return step == "abort"
	}
	return false
}
func (a *Actor) beginUndo(ctx context.Context, text string) error {
	op := cloneOperation(*a.operation)
	if op.Commit.State == "committed" {
		return errors.New("committed operation cannot undo")
	}
	// The call returned a definite failure (or join failed): this step is
	// known not done. A process crash instead passes through resume's table.
	kept := op.Steps[:0]
	for _, step := range op.Steps {
		if step.Status != "pending" {
			kept = append(kept, step)
		}
	}
	op.Steps = kept
	op.Phase = "undo"
	op.FailureText = &text
	return a.write(ctx, cloneWorker(a.worker), &op)
}
func (a *Actor) complete(ctx context.Context, outcome, text string, result json.RawMessage, remove bool) error {
	op := *a.operation
	o := outcomeRecord{CommandID: op.CommandID, MemberID: op.MemberID, Outcome: outcome, Text: text, Result: result, RecordedAtUS: a.options.Now().UTC().UnixMicro()}
	w := cloneWorker(a.worker)
	if err := a.store.finish(ctx, &w, op, o, remove); err != nil {
		return err
	}
	a.operation = nil
	if remove {
		a.worker.State = "removed"
		a.worker.SubState = nil
		a.worker.RecoveringSinceUS = nil
		a.worker.LaunchNonce = nil
	}
	a.reportOutcome(ctx, o)
	return nil
}
func (a *Actor) removeOption() string {
	var args struct {
		Conversation string `json:"conversation"`
	}
	_ = json.Unmarshal(a.operation.Snapshot, &args)
	if args.Conversation == "" {
		return "keep"
	}
	return args.Conversation
}
func undoSentence(kind, app string, s journalStep) string {
	phrase := map[string]string{"create_conversation": "removing the new conversation", "set_model": "restoring the previous model", "reserve": "removing the worker's record"}[s.Step]
	if s.Step == "start_app" || s.Step == "stop_old" {
		phrase = "stopping the app"
		if kind == "clear" {
			phrase = "restarting the previous conversation"
		}
	}
	reason := map[string]string{"unsupported": app + " doesn't allow it", "app_error": app + " returned an error", "unknown_effect": "the host restarted during this step"}[s.Reason]
	return fmt.Sprintf("Couldn't undo: %s (%s).", phrase, reason)
}
func (a *Actor) finishUndo(ctx context.Context) error {
	op := a.operation
	undone := []string{}
	notUndone := []notUndoneStep{}
	text := value(op.FailureText)
	for _, s := range op.Steps {
		if s.Status == "undone" {
			undone = append(undone, s.Step)
		}
		if s.Status == "not_undone" {
			notUndone = append(notUndone, notUndoneStep{Step: s.Step, Reason: s.Reason, Detail: value(s.Detail)})
			text = strings.TrimSpace(text + " " + undoSentence(op.Kind, a.options.AppName, s))
		}
	}
	var result json.RawMessage
	if len(notUndone) > 0 {
		var err error
		result, err = json.Marshal(struct {
			Type      string          `json:"type"`
			Undone    []string        `json:"undone"`
			NotUndone []notUndoneStep `json:"not_undone"`
		}{"undo", undone, notUndone})
		if err != nil {
			return err
		}
	}
	remove := op.Kind == "create" || op.Kind == "add_existing"
	return a.complete(ctx, "failed", text, result, remove)
}
