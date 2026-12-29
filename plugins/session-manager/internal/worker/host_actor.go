package worker

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

// ActorOptions supplies host-local dependencies. Optional StartApp and
// ModelStep hooks support model-free tests; the actor owns every mutation
// they return. They must not write the host store.
type ActorOptions struct {
	Now                func() time.Time
	Wait               func(context.Context, time.Duration) error
	Timer              func(time.Duration) (<-chan time.Time, func())
	JoinTimeout        func() time.Duration
	RecoveryWarning    func() time.Duration
	LimitRetryInterval func() time.Duration
	LimitResumePolicy  func() string
	TraceLimited       func(string, []json.RawMessage)
	TraceNote          func(requestID, note string)
	UsageFailure       func(error)
	// TurnEnded records how the turn that took a landing ended: completed, failed or limited.
	TurnEnded         func(requestID, outcome string)
	AppName           string
	CapabilityRefusal func(string) string
	StartApp          func(context.Context, WorkerRecord) (string, error)
	ModelStep         func(context.Context, string, WorkerRecord, json.RawMessage) (string, *string, error)
	Environment       func(member, nonce string) []string
	Log               func(string)
	// Landed reports the end of a queued landing: started when
	// the app took the prompt into a turn, else dropped with the reason.
	Landed func(requestID string, started bool, reason string)
}

// ActorEvent is the single input channel's vocabulary. A command waits behind
// an operation; app/connector events can complete its await_join step. Host
// pending-list fetch/dispatch is serialized before another list is fetched.
type ActorEvent struct {
	Command                            *teamup.HostCommand
	LimitResume, LimitResumeManual     bool
	LimitMailNonce                     string
	accountFree                        func()
	App                                *adapter.Event
	Connected, Heartbeat, RecoveryTick bool
	LinkLost                           *LinkLost
	Connector                          *ConnectorState
	PendingList                        *PendingList
	Context                            *teamup.WorkerContext
	Landing                            *Landing
	Startup                            *Startup
	CapabilityReport                   *teamup.AdapterCapabilities
}
type Landing struct{ Nonce, RequestID, Prompt string }
type Startup struct {
	Purpose, RestartPolicy string
	// ServerStartedAtUS is the room's server_started_at_us: a
	// start or clear created at or after it isn't covered by the policy.
	ServerStartedAtUS int64
}

// commandCreatedAtUS reads a command's created_at in microseconds. A value
// that can't be read counts as created now, so a person's start is honoured
// rather than lost.
func commandCreatedAtUS(createdAt string) int64 {
	if t, err := time.Parse(time.RFC3339Nano, createdAt); err == nil {
		return t.UnixMicro()
	}
	return time.Now().UnixMicro()
}

// admittedSince reports a start or clear created at or after the server start.
// launchCovered reports that the running launch came from a start or clear the
// room admitted before this server start.
func (a *Actor) launchCovered(start Startup) bool {
	at, ok := a.admittedAtUS[a.launchedBy]
	return ok && at < start.ServerStartedAtUS
}

// stopCoveredLaunch stops the app this actor launched for a covered command.
func (a *Actor) stopCoveredLaunch(ctx context.Context) error {
	if a.launched {
		if err := a.stopApp(ctx, a.subject()); err != nil {
			return err
		}
		a.appEvents = nil
	}
	a.joinAlarm.clear()
	a.launched = false
	a.launchedBy = ""
	a.joined = false
	return nil
}

func (a *Actor) writeStopped(ctx context.Context, w WorkerRecord, op *operationRecord) error {
	w.LaunchNonce = nil
	w.RunSwitch = "stopped"
	w.State = "stopped"
	w.SubState = nil
	w.Reason = nil
	w.RecoveringSinceUS = nil
	return a.write(ctx, w, op)
}

func (a *Actor) admittedSince(serverStartedAtUS int64) bool {
	for _, at := range a.admittedAtUS {
		if at >= serverStartedAtUS {
			return true
		}
	}
	return false
}

// LinkLost is host-internal and names the welcomed connector’s launch.
type LinkLost struct{ Nonce string }

type ConnectorState struct {
	Nonce                 string
	RoomJoined, Reachable bool
	SubState              string
}
type PendingList struct {
	RemoveKnown bool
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
	conversation *conversationInput
	event        ActorEvent
	reply        chan actorReply
}

type Actor struct {
	input             chan struct{}
	inboxMu           sync.Mutex
	inbox             []actorInput
	done              chan struct{}
	cancel            context.CancelFunc
	store             *HostStore
	app               adapter.Adapter
	room              HostRoom
	options           ActorOptions
	worker            WorkerRecord
	operation         *operationRecord
	queue             []teamup.HostCommand
	joined            bool
	joinedAt          time.Time
	cycleSinceUS      *int64
	startObservations startObservations
	lostLinkNonce     string
	// turnOpen is true from a Busy until the event that ends that turn; an
	// event that names no request ends a traced turn only while it is set.
	turnOpen          bool
	reportPending     bool
	backgroundTasks   int
	observedContext   *teamup.WorkerContext
	contextDirty      bool
	contextReportedAt time.Time
	contextAlarm      actorAlarm
	activityAlarm     actorAlarm
	activity          *string
	activitySentAt    time.Time
	limits            []teamup.RuntimeLimitWindow
	accountFree       func()
	limitJoining      bool
	limitFailureSince time.Time
	limitAlarm        actorAlarm
	limitMailWaiting  bool
	// resuming is consumed before any new command at load; an I/O failure
	// leaves it set so reconnect can finish resolution without a second writer.
	resuming        bool
	waitingConnect  bool
	joinAlarm       actorAlarm
	recoveryAlarm   actorAlarm
	warningAlarm    actorAlarm
	joinBound       time.Duration
	recoveryDelay   time.Duration
	backgroundError error
	appEvents       <-chan adapter.Event
	appProcess      *localruntime.ProcessIdentity
	reportRemoved   bool
	pendingRemove   bool
	modelDeadline   time.Time
	// A busy worker's validated model change is deliberately volatile and
	// outside both the command queue and the operation journal (NEXTMODEL).
	waitingModel    *teamup.HostCommand
	applyingModel   *teamup.HostCommand
	resumeAfterJoin bool
	// restart_policy covers only what the restart
	// interrupted. admittedAt holds when the room admitted each start or
	// clear this actor was given; launched records that the app was started.
	admittedAtUS map[string]int64
	launched     bool
	// launchedBy is the start or clear command whose operation launched the app.
	launchedBy string
	// queued holds the landings the app accepted but hasn't taken into a
	// turn. Only the actor goroutine touches it.
	conversationSends map[string]*conversationReceipt
	queued            map[string]bool
	autocompactRange  *adapter.AutocompactRange
}

func NewActor(ctx context.Context, s *HostStore, member string, app adapter.Adapter, room HostRoom, options ActorOptions) (*Actor, error) {
	w, err := s.loadWorker(ctx, member)
	if err != nil {
		return nil, err
	}
	return newActor(ctx, s, w, app, room, options)
}

func OpenActor(ctx context.Context, s *HostStore, w WorkerRecord, app adapter.Adapter, room HostRoom, options ActorOptions) (*Actor, error) {
	stored, err := s.loadWorker(ctx, w.MemberID)
	if err == nil {
		return newActor(ctx, s, stored, app, room, options)
	}
	if !errors.Is(err, sql.ErrNoRows) {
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
	if options.Timer == nil {
		options.Timer = func(d time.Duration) (<-chan time.Time, func()) {
			t := time.NewTimer(d)
			return t.C, func() { t.Stop() }
		}
	}
	if options.JoinTimeout == nil {
		options.JoinTimeout = func() time.Duration { return 120 * time.Second }
	}
	if options.LimitResumePolicy == nil {
		options.LimitResumePolicy = func() string { return "always" }
	}
	if options.LimitRetryInterval == nil {
		options.LimitRetryInterval = func() time.Duration { return 30 * time.Minute }
	}
	if options.RecoveryWarning == nil {
		options.RecoveryWarning = func() time.Duration { return time.Minute }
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
	op, err := s.loadOperation(ctx, w.MemberID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	actorCtx, cancel := context.WithCancel(ctx)
	a := &Actor{input: make(chan struct{}, 1), done: make(chan struct{}), cancel: cancel, store: s, app: app, room: room, options: options, worker: cloneWorker(w), limits: []teamup.RuntimeLimitWindow{}}
	if err == nil {
		a.operation = &op
		a.resuming = true
		a.resumeAfterJoin = options.StartApp == nil && op.Kind == "change_model" && op.Commit.State != "committed"
		if w.State == "limited" && op.Kind == "change_model" {
			// A failed launch leaves the old process down. The next launch will apply
			// the last committed pair, including after an interrupted switch.
			a.worker.LaunchNonce = nil
			a.resumeAfterJoin = false
		}
	}
	go a.run(actorCtx)
	return a, nil
}
func cloneActorEvent(event ActorEvent) ActorEvent {
	if event.CapabilityReport != nil {
		c := *event.CapabilityReport
		if c.Autocompact != nil {
			r := *c.Autocompact
			c.Autocompact = &r
		}
		event.CapabilityReport = &c
	}
	if event.Command != nil {
		c := *event.Command
		c.Args = append(json.RawMessage(nil), c.Args...)
		event.Command = &c
	}
	if event.PendingList != nil {
		p := PendingList{FetchedAtUS: event.PendingList.FetchedAtUS, IDs: map[string]bool{}, RemoveKnown: event.PendingList.RemoveKnown}
		for k, v := range event.PendingList.IDs {
			p.IDs[k] = v
		}
		event.PendingList = &p
	}
	if event.LinkLost != nil {
		lost := *event.LinkLost
		event.LinkLost = &lost
	}
	if event.Connector != nil {
		c := *event.Connector
		event.Connector = &c
	}
	if event.App != nil {
		e := *event.App
		e.Windows = append([]adapter.LimitWindow(nil), e.Windows...)
		e.RawFrames = make([]json.RawMessage, len(event.App.RawFrames))
		for i, f := range event.App.RawFrames {
			e.RawFrames[i] = append(json.RawMessage(nil), f...)
		}
		if e.Activity != nil {
			v := *e.Activity
			e.Activity = &v
		}
		if e.Context != nil {
			c := *e.Context
			if c.WindowTokens != nil {
				w := *c.WindowTokens
				c.WindowTokens = &w
			}
			e.Context = &c
		}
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

	return event
}
func (a *Actor) Handle(ctx context.Context, event ActorEvent) (ActorView, error) {
	reply, err := a.post(ctx, event)
	if err != nil {
		return ActorView{}, err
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
	defer a.cancelTimers()
	// A limited worker's old process died with the previous host. Clear its
	// nonce before any reconnect or overdue alarm can try to use that process.
	if a.worker.State == "limited" {
		w := cloneWorker(a.worker)
		w.LaunchNonce = nil
		err := a.write(ctx, w, a.operation)
		if err == nil {
			err = a.refreshTimers(ctx)
		}
		a.backgroundError = errors.Join(a.backgroundError, err)
	}
	for {
		select {
		case <-ctx.Done():
			if a.worker.LaunchNonce != nil {
				_ = a.stopApp(context.Background(), a.subject())
			}
			return
		case e, ok := <-a.appEvents:
			if !ok {
				a.appEvents = nil
				continue
			}
			err := a.handle(ctx, ActorEvent{App: &e})
			if err == nil {
				err = a.refreshTimers(ctx)
			}
			a.backgroundError = errors.Join(a.backgroundError, err)
		case <-a.activityAlarm.fire:
			a.sendActivity(ctx)
		case <-a.contextAlarm.fire:
			a.contextAlarm.clear()
			if a.contextDirty {
				a.report(ctx)
			}
		case <-a.limitAlarm.fire:
			a.limitAlarm.clear()
			err := a.handle(ctx, ActorEvent{LimitResume: true})
			if err == nil {
				err = a.refreshTimers(ctx)
			}
			a.backgroundError = errors.Join(a.backgroundError, err)
		case <-a.joinAlarm.fire:
			a.joinAlarm.clear()
			a.runBackground(ctx, true, false)
		case <-a.recoveryAlarm.fire:
			a.recoveryAlarm.clear()
			a.runBackground(ctx, false, true)
		case <-a.warningAlarm.fire:
			a.warningAlarm.clear()
			a.runBackground(ctx, false, false)
		case <-a.input:
			a.inboxMu.Lock()
			var input actorInput
			if len(a.inbox) > 0 {
				input = a.inbox[0]
				a.inbox[0] = actorInput{}
				a.inbox = a.inbox[1:]
			}
			more := len(a.inbox) > 0
			a.inboxMu.Unlock()
			if more {
				a.signalInput()
			}
			if input.conversation != nil {
				a.handleConversation(ctx, input.conversation)
				if a.operation == nil && len(a.queue) > 0 {
					a.signalInput()
				}
				continue
			}
			err := a.handle(ctx, input.event)
			if err == nil {
				err = a.refreshTimers(ctx)
			}
			err = errors.Join(a.backgroundError, err)
			a.backgroundError = nil
			if err != nil { // Never keep a speculative in-memory write after failed SQL.
				if w, e := a.store.loadWorker(ctx, a.worker.MemberID); e == nil {
					// A retry error can reload the same turn failure. Its detail
					// belongs to this actor and is absent from the stored row.
					if w.State == a.worker.State && value(w.Reason) == value(a.worker.Reason) &&
						value(w.LaunchNonce) == value(a.worker.LaunchNonce) {
						w.reasonDetail = a.worker.reasonDetail
					}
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
			if input.reply != nil {
				input.reply <- actorReply{view: view, err: err}
			}
			if a.operation == nil && len(a.queue) > 0 {
				a.signalInput()
			}
		}
	}
}
func (a *Actor) handle(ctx context.Context, e ActorEvent) error {
	if e.PendingList != nil {
		a.pendingRemove = e.PendingList.RemoveKnown
	}
	if a.reportRemoved && a.worker.State == "removed" && a.operation == nil {
		// A terminal worker still owns durable command outcomes. Permit their
		// replay and reconciliation without processing lifecycle observations
		// such as Startup, which could recreate the deleted worker row.
		if e.Command != nil {
			if e.Command.MemberID != a.worker.MemberID {
				return errors.New("command addressed to another worker")
			}
			// Duplicates replay below; new commands get the ordinary removed
			// refusal without entering a queue that can no longer execute.
			if _, err := a.store.loadOutcome(ctx, e.Command.ID); errors.Is(err, sql.ErrNoRows) {
				return a.recordRefusal(ctx, *e.Command, "The worker was removed.")
			} else if err != nil {
				return err
			}
		}
		return a.handleEvent(ctx, ActorEvent{
			Command: e.Command, PendingList: e.PendingList,
			Connected: e.Connected, Heartbeat: e.Heartbeat,
		})
	}
	// A room dismissal owns the actor from discovery until cleanup completes.
	// Its durable remove journal also prevents startup/recovery from relaunching it.
	if a.dismissalPending() {
		a.reportRemoved = true
		if !e.Connected {
			return nil
		}
		return a.advanceDismissal(ctx)
	}
	// Check membership before resuming an interrupted native operation. A
	// failed resume must not prevent the startup report for this worker.
	if e.Connected {
		a.report(ctx)
		a.sendActivity(ctx)
		if a.reportRemoved && a.worker.State != "removed" && !a.removeCommandKnown() {
			if err := a.beginDismissal(ctx); err != nil {
				return err
			}
			return a.advanceDismissal(ctx)
		}
	}
	err := a.handleEvent(ctx, e)
	if a.reportRemoved && a.worker.State != "removed" && !a.removeCommandKnown() {
		if cleanupErr := a.beginDismissal(ctx); cleanupErr != nil {
			return errors.Join(err, cleanupErr)
		}
		return errors.Join(err, a.advanceDismissal(ctx))
	}
	return err
}

func (a *Actor) handleEvent(ctx context.Context, e ActorEvent) error {
	if e.accountFree != nil {
		a.accountFree = e.accountFree
	}
	if err := a.finishStableRecovery(ctx); err != nil {
		return err
	}
	if c := e.CapabilityReport; c != nil && c.Adapter == a.worker.Adapter {
		a.autocompactRange = nil
		if c.Autocompact != nil {
			a.autocompactRange = &adapter.AutocompactRange{Min: c.Autocompact.Min, Max: c.Autocompact.Max}
		}
	}
	if a.resuming && !a.resumeAfterJoin {
		if err := a.resume(ctx); err != nil {
			return err
		}
		a.resuming = false
	}
	if e.Startup != nil && a.operation != nil {
		if err := a.startPending(ctx, *e.Startup); err != nil {
			return err
		}
	}
	if e.Landing != nil {
		if e.Landing.Nonce == "" || e.Landing.Nonce != value(a.worker.LaunchNonce) {
			return errors.New("Managed link refused: stale launch.")
		}
		if a.worker.State == "limited" {
			return errors.New("The worker is not ready for mail.")
		}
		if err := a.app.Land(ctx, e.Landing.RequestID, e.Landing.Prompt); err != nil {
			return err
		}
		if a.queued == nil {
			a.queued = map[string]bool{}
		}
		a.queued[e.Landing.RequestID] = true
		return nil
	}
	if e.Startup != nil && a.worker.State != "limited" && a.operation == nil && a.launched && a.launchCovered(*e.Startup) && e.Startup.Purpose == "server_start" && e.Startup.RestartPolicy == "off" {
		// A start the room admitted before this server start launched the app
		// during Connect; policy off covers it, so stop it.
		if err := a.stopCoveredLaunch(ctx); err != nil {
			return err
		}
		return a.writeStopped(ctx, cloneWorker(a.worker), nil)
	}
	if e.Startup != nil && a.operation == nil && !a.launched {
		w := cloneWorker(a.worker)
		w.LaunchNonce = nil
		if w.State == "limited" {
			a.joined = false
			return a.write(ctx, w, nil)
		}
		if e.Startup.Purpose == "server_start" && !a.admittedSince(e.Startup.ServerStartedAtUS) {
			switch e.Startup.RestartPolicy {
			case "on":
				w.RunSwitch = "run"
			case "off":
				w.RunSwitch = "stopped"
			case "last_state":
			default:
				return errors.New("invalid restart policy")
			}
		}
		if w.RunSwitch == "stopped" {
			w.State = "stopped"
			w.SubState = nil
			w.Reason = nil
			w.RecoveringSinceUS = nil
			return a.write(ctx, w, nil)
		}
		if w.State != "needs_you" && w.State != "removed" {
			nonce, err := a.startApp(ctx, w)
			if err != nil {
				return a.handleAppLoss(ctx, w, err, true)
			}
			markStartupLaunch(&w, nonce)
			a.joined = false
			if err = a.write(ctx, w, nil); err != nil {
				return err
			}
		}
	}
	if e.PendingList != nil {
		if err := a.store.pruneOutcomes(ctx, a.worker.MemberID, e.PendingList.FetchedAtUS, e.PendingList.IDs); err != nil {
			return err
		}
		if !e.Connected {
			if err := a.reportOutcomes(ctx); err != nil {
				return err
			}
		}
	}
	if e.Context != nil {
		a.observeContext(ctx, e.Context)
	}
	if e.LimitMailNonce != "" && a.worker.State == "limited" && value(a.worker.LaunchNonce) == e.LimitMailNonce {
		a.limitMailWaiting = true
	}
	if (e.LimitResume || e.LimitResumeManual) && a.worker.State == "limited" && a.operation == nil {
		resume := a.automaticLimitResume
		if e.LimitResumeManual {
			resume = a.resumeLimited
		}
		if err := resume(ctx); err != nil {
			if errors.Is(err, errLimitRetry) {
				return nil
			}
			return err
		}
	}

	if e.App != nil {
		if err := a.appEvent(ctx, *e.App); err != nil {
			return err
		}
	}
	if e.LinkLost != nil {
		if err := a.linkLost(ctx, e.LinkLost.Nonce); err != nil {
			return err
		}
	}
	if e.Connector != nil {
		c := e.Connector
		if joinedCurrentLaunch(value(a.worker.LaunchNonce), c.Nonce, c.RoomJoined) && c.Reachable {
			earlyRunning := !a.joined && a.joinAlarm.fire != nil && a.operation == nil && a.worker.State == "running"
			if a.options.StartApp == nil {
				if err := a.readJoinedModel(ctx); err != nil {
					return err
				}
			}
			if !a.joined {
				a.joinedAt = a.options.Now()
			}
			a.joined = true
			if a.worker.RecoveringSinceUS != nil && a.cycleSinceUS == nil {
				since := *a.worker.RecoveringSinceUS
				a.cycleSinceUS = &since
			}
			a.joinAlarm.clear()
			if a.operation == nil && a.limitJoining && a.worker.State == "limited" {
				if err := a.landLimitNote(ctx); err != nil {
					if errors.Is(err, errLimitRetry) {
						return nil
					}
					return err
				}
			}
			if a.operation == nil && a.worker.RunSwitch == "run" && (a.worker.State == "starting" || a.worker.State == "recovering") {
				w := cloneWorker(a.worker)
				w.State = "running"
				w.SubState = stringPtr("idle")
				w.Reason = nil
				w.RecoveringSinceUS = nil
				if c.SubState == "busy" {
					w.SubState = stringPtr("busy")
				}
				a.recordSuccessfulStart(ctx, &w)
				if err := a.write(ctx, w, nil); err != nil {
					return err
				}
			} else if earlyRunning {
				// Native Busy can report running before the authenticated join.
				// Preserve the observed sub-state while committing the version.
				w := cloneWorker(a.worker)
				a.recordSuccessfulStart(ctx, &w)
				if err := a.write(ctx, w, nil); err != nil {
					return err
				}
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
		if a.waitingModel != nil && command.ID == a.waitingModel.ID {
			return nil
		}
		for _, queued := range a.queue {
			if queued.ID == command.ID {
				return nil
			}
		}
		a.queue = append(a.queue, command)
		if command.Kind == "start" || command.Kind == "clear" {
			if a.admittedAtUS == nil {
				a.admittedAtUS = map[string]int64{}
			}
			a.admittedAtUS[command.ID] = commandCreatedAtUS(command.CreatedAt)
		}
	}
	if e.Connected {
		if err := a.reportOutcomes(ctx); err != nil {
			return err
		}
	} else if e.Heartbeat {
		if a.reportPending {
			a.report(ctx)
		}
		if err := a.reportOutcomes(ctx); err != nil {
			return err
		}
	}
	if a.reportRemoved && !a.removeCommandKnown() {
		return nil
	}
	if e.RecoveryTick && a.worker.RunSwitch == "run" && a.worker.State == "recovering" && (a.operation == nil || a.resumeAfterJoin) {
		nonce, err := a.startApp(ctx, cloneWorker(a.worker))
		if err != nil {
			if err = a.failAppStart(ctx, err); err != nil {
				return err
			}
			if a.resumeAfterJoin && a.worker.State == "needs_you" {
				return a.failLostModelChange(ctx)
			}
			return nil
		}
		w := cloneWorker(a.worker)
		w.LaunchNonce = &nonce
		a.joined = false
		// Autonomous recovery may run before Connect finishes and Startup
		// resumes the interrupted model change. Keep its journal attached
		// until the authenticated join can read back and settle the pair.
		if err := a.write(ctx, w, a.operation); err != nil {
			return err
		}
	}
	// A pending room request, Remove cleanup failure or unresolved native
	// effect retries only on connect, never on unrelated commands or heartbeats.
	if a.waitingConnect && !e.Connected {
		return nil
	}
	if a.resumeAfterJoin {
		return nil
	}
	if e.Connected {
		a.waitingConnect = false
	}
	for {
		if a.reportRemoved && !a.removeCommandKnown() {
			return nil
		}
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

func (a *Actor) signalInput() {
	select {
	case a.input <- struct{}{}:
	default:
	}
}

// stopApp is the one place the host stops the app. A turn still open then is
// lost to the trace, so a later start-up Idle can't end it.
func (a *Actor) stopApp(ctx context.Context, s adapter.Subject) error {
	err := a.app.Stop(ctx, s)
	if err == nil {
		a.appProcess = nil
		a.backgroundTasks = 0
	}
	a.endOpenTurn("lost")
	return err
}

// endOpenTurn writes the end of the turn that is still open, if any.
func (a *Actor) endOpenTurn(outcome string) {
	if !a.turnOpen {
		return
	}
	a.turnOpen = false
	if a.options.TurnEnded != nil {
		a.options.TurnEnded("", outcome)
	}
}

func (a *Actor) write(ctx context.Context, w WorkerRecord, op *operationRecord) error {
	w.UpdatedAtUS = a.options.Now().UTC().UnixMicro()
	if w.State != "running" || value(w.Reason) != a.failedTurnReason() {
		w.reasonDetail = nil
	}
	if w.State != "limited" {
		a.limitJoining = false
		w.ResumesAtUS = nil
	}
	if w.LaunchNonce == nil {
		w.LaunchAutocompact = nil
	} else if !reflect.DeepEqual(w.LaunchNonce, a.worker.LaunchNonce) {
		w.LaunchAutocompact = cloneInt64(w.Autocompact)
	}
	if err := a.store.save(ctx, &w, op); err != nil {
		return err
	}
	if value(w.LaunchNonce) != value(a.worker.LaunchNonce) {
		a.joinedAt = time.Time{}
	}
	if value(w.SubjectValue) != value(a.worker.SubjectValue) || (a.worker.LaunchNonce != nil && w.LaunchNonce == nil) {
		a.resetContext()
		a.backgroundTasks = 0
	}
	if w.State != "running" && a.turnOpen {
		// The host stopped the worker, or its link was lost, with a turn open.
		a.endOpenTurn("lost")
	}
	changed := reportStateChanged(a.worker, w)
	a.worker = w
	if w.State != "running" || value(w.SubState) != "busy" {
		a.observeActivity(ctx, nil)
	}
	if value(w.LaunchNonce) != a.lostLinkNonce {
		a.lostLinkNonce = ""
	}
	a.operation = op
	if w.State != "running" {
		a.dropQueued(a.leftRunningReason(w.State))
		if err := a.failWaitingModel(ctx, "The model wasn't changed because the worker stopped before its turn ended."); err != nil {
			return err
		}
	}
	if changed {
		a.report(ctx)
	}
	return nil
}

// dropQueued ends every queued landing the app hasn't taken in.
func (a *Actor) dropQueued(reason string) {
	for id := range a.queued {
		delete(a.queued, id)
		if a.options.Landed != nil {
			a.options.Landed(id, false, reason)
		}
	}
}
func (a *Actor) leftRunningReason(state string) string {
	switch state {
	case "stopped":
		return a.options.AppName + " stopped before taking the message."
	case "needs_you":
		return a.options.AppName + " needs you."
	}
	return a.options.AppName + " restarted before taking the message."
}
func reportStateChanged(old, next WorkerRecord) bool {
	if !reflect.DeepEqual(old.ResumesAtUS, next.ResumesAtUS) {
		return true
	}
	return !reflect.DeepEqual(old.LaunchNonce, next.LaunchNonce) || !reflect.DeepEqual(old.LaunchAutocompact, next.LaunchAutocompact) || old.State != next.State || !reflect.DeepEqual(old.SubState, next.SubState) || !reflect.DeepEqual(old.Reason, next.Reason) || !reflect.DeepEqual(old.reasonDetail, next.reasonDetail) || !reflect.DeepEqual(old.Model, next.Model) || !reflect.DeepEqual(old.Effort, next.Effort) || !reflect.DeepEqual(old.RecoveringSinceUS, next.RecoveringSinceUS)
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
	w.AppVersion = clone(w.AppVersion)
	w.SubState = clone(w.SubState)
	w.Reason = clone(w.Reason)
	w.reasonDetail = clone(w.reasonDetail)
	w.LaunchNonce = clone(w.LaunchNonce)
	if w.RecoveringSinceUS != nil {
		x := *w.RecoveringSinceUS
		w.RecoveringSinceUS = &x
	}
	w.ResumesAtUS = cloneInt64(w.ResumesAtUS)
	w.Autocompact = cloneInt64(w.Autocompact)
	w.LaunchAutocompact = cloneInt64(w.LaunchAutocompact)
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

// linkLost runs only on the actor goroutine. Its pending nonce belongs to the
// current busy turn; native output (not the connector) supplies the later Idle.
func (a *Actor) linkLost(ctx context.Context, nonce string) error {
	if nonce == "" || nonce != value(a.worker.LaunchNonce) || a.lostLinkNonce == nonce {
		return nil
	}
	if a.worker.State == "limited" {
		if a.limitJoining {
			return a.failLimitResume(ctx, errPreJoinLinkLost, true)
		}
		return a.limitedProcessGone(ctx, true)
	}
	switch a.worker.State {
	case "starting", "running", "recovering":
	default:
		return nil
	}
	a.lostLinkNonce = nonce
	a.joinedAt = time.Time{}
	if a.options.Log != nil {
		a.options.Log(fmt.Sprintf("Managed link lost for %s; restarting %s.", a.worker.MemberID, a.options.AppName))
	}
	if a.joined && a.worker.State == "running" && value(a.worker.SubState) == "busy" {
		return nil
	}
	return a.handleAppEvent(ctx, adapter.Event{Kind: adapter.Exited}, true)
}

func (a *Actor) appEvent(ctx context.Context, e adapter.Event) error {
	return a.handleAppEvent(ctx, e, false)
}

// stopLiveProcess distinguishes connector loss from a process that already
// exited, while preserving the existing pre-join/operation/recovery rows.
func (a *Actor) handleAppEvent(ctx context.Context, e adapter.Event, stopLiveProcess bool) error {
	if e.Kind == adapter.BackgroundTasks {
		count := min(e.BackgroundTasks, 10000)
		if a.backgroundTasks != count {
			a.backgroundTasks = count
			if a.worker.State == "running" {
				a.report(ctx)
			}
		}
		return nil
	}
	if e.Kind == adapter.Activity {
		a.observeActivity(ctx, e.Activity)
		return nil
	}
	if e.Kind == adapter.Idle || e.Kind == adapter.Limited || e.Kind == adapter.Error || e.Kind == adapter.Exited {
		a.observeActivity(ctx, nil)
	}
	if e.Kind == adapter.Context {
		var usage *teamup.WorkerContext
		if e.Context != nil {
			usage = &teamup.WorkerContext{UsedTokens: e.Context.UsedTokens, WindowTokens: cloneInt64(e.Context.WindowTokens)}
		}
		a.observeContext(ctx, usage)
		return nil
	}
	if e.Kind == adapter.Exited {
		hadContext := a.observedContext != nil
		a.resetContext()
		a.backgroundTasks = 0
		defer func() {
			if hadContext && a.contextDirty {
				a.report(ctx)
			}
		}()
	}
	if e.Kind == adapter.Busy {
		a.turnOpen = true
	}
	if e.Kind == adapter.Idle || e.Kind == adapter.Limited || e.Kind == adapter.Error || e.Kind == adapter.Exited {
		if a.options.TurnEnded != nil && (e.RequestID != "" || a.turnOpen) {
			switch {
			case e.Kind == adapter.Idle && !e.Failed:
				a.options.TurnEnded(e.RequestID, "completed")
			case e.Kind == adapter.Limited:
				a.options.TurnEnded(e.RequestID, "limited")
			case e.Kind == adapter.Exited:
				a.options.TurnEnded(e.RequestID, "lost")
			default: // a failed Idle, or an Error the app reported
				a.options.TurnEnded(e.RequestID, "failed")
			}
		}
		a.turnOpen = false
	}
	var failureDetail string
	if e.Kind == adapter.Idle && e.Failed {
		failureDetail = e.TraceNote
		if e.Err != nil && e.Err.Error() != "" {
			failureDetail = e.Err.Error()
		}
		if a.options.Log != nil {
			detail := failureDetail
			if detail == "" {
				detail = "no error text"
			}
			a.options.Log(fmt.Sprintf("worker %s: %s's turn failed: %s", a.worker.MemberID, a.options.AppName, detail))
		}
	}
	if (e.Kind == adapter.Idle || e.Kind == adapter.Limited || e.Kind == adapter.Error) && e.TraceNote != "" && a.options.TraceNote != nil {
		a.options.TraceNote(e.RequestID, e.TraceNote)
	}
	if e.Kind == adapter.Error && len(e.RawFrames) > 0 && a.options.TraceLimited != nil {
		a.options.TraceLimited(e.RequestID, e.RawFrames)
	}
	if e.Kind == adapter.Limits {
		a.limits = teamup.ReportLimitWindows(e.Windows)
		a.report(ctx)
		return nil
	}
	if e.Kind == adapter.Limited {
		if a.worker.State == "running" {
			if a.options.TraceLimited != nil {
				a.options.TraceLimited(e.RequestID, e.RawFrames)
			}
			return a.enterLimited(ctx, e.ResetAt)
		}
		return nil
	}
	if a.worker.State == "limited" {
		if a.limitJoining && (e.Kind == adapter.Exited || e.Kind == adapter.Error) {
			return a.failLimitResume(ctx, e.Err, true)
		}
		if e.Kind == adapter.Error && a.app.Classify(e.Err) != adapter.Recoverable {
			return a.failLimitResume(ctx, e.Err, false)
		}
		if e.Kind == adapter.Exited || e.Kind == adapter.Error {
			return a.limitedProcessGone(ctx, e.Kind == adapter.Error || stopLiveProcess)
		}
		if e.Kind != adapter.Taken && e.Kind != adapter.Dropped {
			return nil
		}
	}
	if e.Kind == adapter.Taken || e.Kind == adapter.Dropped {
		if a.queued[e.RequestID] {
			delete(a.queued, e.RequestID)
			if a.options.Landed != nil {
				if e.Kind == adapter.Taken {
					a.options.Landed(e.RequestID, true, "")
				} else {
					a.options.Landed(e.RequestID, false, a.options.AppName+" ended the turn before taking the message.")
				}
			}
		}
		return nil
	}
	if e.Kind == adapter.Exited || e.Kind == adapter.Error {
		a.lostLinkNonce = ""
		// The process is gone: whatever it hadn't taken in is lost. A state
		// change below names the more precise reason first.
		defer a.dropQueued(a.options.AppName + " stopped before taking the message.")
	}
	if a.worker.State == "removed" || a.worker.State == "stopped" || a.worker.State == "needs_you" {
		return nil
	}
	if e.Kind == adapter.Idle && a.lostLinkNonce != "" && a.lostLinkNonce == value(a.worker.LaunchNonce) {
		return a.handleAppEvent(ctx, adapter.Event{Kind: adapter.Exited}, true)
	}
	if e.Kind == adapter.Idle || e.Kind == adapter.Busy {
		if e.Kind == adapter.Idle && a.worker.State != "running" {
			return nil
		}
		// A Claude result precedes the next queued landing's Taken. That
		// landing, or a model change due at Idle, keeps delivery fenced.
		queuedLanding := e.Kind == adapter.Idle && a.app.ID() == "claude-stream-json" && len(a.queued) > 0
		changeModel := e.Kind == adapter.Idle && !queuedLanding && a.waitingModel != nil && a.operation == nil
		holdBusy := queuedLanding || changeModel

		w := cloneWorker(a.worker)
		if !holdBusy {
			w.State = "running"
			if e.Kind == adapter.Busy {
				w.SubState = stringPtr("busy")
			} else {
				w.SubState = stringPtr("idle")
			}
			w.RecoveringSinceUS = nil
		}
		w.Reason = nil
		switch {
		case e.Kind == adapter.Idle && e.Failed:
			// A failed turn that isn't the person's to fix stays visible until a later turn ends well.
			w.Reason = stringPtr(a.failedTurnReason())
			w.reasonDetail = displayTurnFailure(failureDetail)
		case e.Kind == adapter.Busy && a.worker.State == "running" && value(a.worker.Reason) == a.failedTurnReason():
			w.Reason = a.worker.Reason
		}
		if !holdBusy || reportStateChanged(a.worker, w) {
			if err := a.write(ctx, w, a.operation); err != nil {
				return err
			}
		}
		if changeModel {
			c := *a.waitingModel
			if err := a.startCommand(ctx, c); err != nil {
				return err
			}
			a.waitingModel = nil
			a.applyingModel = &c
		}
		// The result still frees same-account peers, even if this worker stays busy.
		if e.Kind == adapter.Idle && a.accountFree != nil {
			a.accountFree()
		}
		return nil
	}
	if e.Kind != adapter.Exited && e.Kind != adapter.Error {
		return errors.New("unknown app event")
	}
	// Closing a failed process drains its independent stderr pipe before
	// classification. The Claude result retains that bounded evidence source.
	closed := false
	if e.Kind == adapter.Error && a.appEvents != nil {
		if err := a.stopApp(ctx, a.subject()); err != nil {
			return err
		}
		a.appEvents = nil
		closed = true
	}
	if e.Kind == adapter.Error && a.app.Classify(e.Err) != adapter.Recoverable {
		if !closed {
			if err := a.stopApp(ctx, a.subject()); err != nil {
				return err
			}
		}
		a.appEvents = nil
		var err error
		if !a.joined && a.joinAlarm.fire != nil {
			err = a.failAppStart(ctx, e.Err)
		} else {
			err = a.loseApp(ctx, e.Err)
		}
		if err != nil {
			return err
		}
		if a.resumeAfterJoin {
			return a.failLostModelChange(ctx)
		}
		if a.operation != nil && (a.operation.Kind == "create" || a.operation.Kind == "add_existing" || a.operation.Kind == "clear" || a.operation.Kind == "start") {
			if a.operation.Commit.State == "committed" {
				return a.complete(ctx, "done", "", nil, false)
			}
			return a.beginUndo(ctx, value(a.worker.Reason))
		}
		return nil
	}
	if !a.joined && (a.joinAlarm.fire != nil || stopLiveProcess && (a.worker.State == "starting" || a.worker.State == "recovering")) {
		cause := e.Err
		if stopLiveProcess && cause == nil {
			cause = errPreJoinLinkLost
		}
		return a.joinFailed(ctx, cause)
	}
	if a.operation != nil {
		if a.operation.Kind == "create" || a.operation.Kind == "add_existing" || a.operation.Kind == "clear" || a.operation.Kind == "start" {
			err := e.Err
			if err == nil {
				err = errHostRestarted
			}
			if a.operation.Commit.State != "committed" {
				return a.beginUndo(ctx, a.failureText(err))
			}
			if err := a.stopApp(ctx, a.subject()); err != nil {
				return err
			}
			if err := a.loseApp(ctx, e.Err); err != nil {
				return err
			}
			return a.complete(ctx, "done", "", nil, false)
		}
	}
	if a.appEvents != nil || stopLiveProcess {
		if err := a.stopApp(ctx, a.subject()); err != nil {
			return err
		}
		a.appEvents = nil
	}
	return a.loseApp(ctx, e.Err)
}

// logUnexpected writes the raw error of a replaced setup reason.
func (a *Actor) logUnexpected(err error) {
	if a.options.Log == nil {
		return
	}
	if a.operation != nil {
		a.options.Log(fmt.Sprintf("command %s %s for %s: %v", a.operation.CommandID, a.operation.Kind, a.worker.MemberID, err))
		return
	}
	a.options.Log(fmt.Sprintf("worker %s: %v", a.worker.MemberID, err))
}
func (a *Actor) loseApp(ctx context.Context, err error) error {
	return a.handleAppLoss(ctx, cloneWorker(a.worker), err, false)
}

func (a *Actor) failAppStart(ctx context.Context, err error) error {
	return a.handleAppLoss(ctx, cloneWorker(a.worker), err, true)
}

func (a *Actor) handleAppLoss(ctx context.Context, w WorkerRecord, err error, failedStart bool) error {
	if missing, ok := err.(missingFolderError); ok {
		a.markFolderMissing(&w, missing)
		return a.write(ctx, w, a.operation)
	}
	if w.RunSwitch != "run" || w.State == "removed" || w.State == "needs_you" {
		return nil
	}
	class, ok := startFailureClass(a.app.Classify(err))
	if !ok {
		return errors.New("invalid adapter failure classification")
	}
	a.joinAlarm.clear()
	w.SubState = nil
	w.LaunchNonce = nil
	a.joined = false
	a.joinedAt = time.Time{}
	if w.RecoveringSinceUS == nil {
		if a.cycleSinceUS != nil {
			w.RecoveringSinceUS = a.cycleSinceUS
		} else if class == recoverable {
			since := a.options.Now().UTC().UnixMicro()
			w.RecoveringSinceUS = &since
		}
	}

	var text string
	if failedStart {
		if class == recoverable {
			if text = a.missingStartModelReason(ctx, value(w.Model)); text != "" {
				class = modelUnavailable
			}
		}
		a.observeAppVersion(ctx, w, false)
		if class != modelUnavailable && w.RecoveringSinceUS != nil {
			since := time.UnixMicro(*w.RecoveringSinceUS)
			warning := recoveryWarning("recovering", a.options.AppName, since, a.options.Now(), a.options.RecoveryWarning())
			warning = a.warnAppUpdate(ctx, w, warning)
			if version := a.changedAppVersion(w); warning != "" && version != "" && !a.startObservations.recovered {
				// If this attempt overlapped the warning deadline, publish the
				// warning before the terminal reason.
				if value(w.Reason) != warning {
					w.State, w.Reason = "recovering", &warning
					if writeErr := a.write(ctx, w, a.operation); writeErr != nil {
						return writeErr
					}
				}
				class = appChanged
				text = fmt.Sprintf("%s was updated from %s to %s, and Teamup can't start it since. Update Teamup, or go back to %s. The details are in the host's log.", a.options.AppName, value(w.AppVersion), version, value(w.AppVersion))
			}
		}
		a.logStartFailure(class, err)
	}
	if class == recoverable {
		w.State = "recovering"
		w.Reason = nil
	} else {
		if text == "" && class == modelRefused {
			var refused *adapter.ModelRefusedError
			message := ""
			if errors.As(err, &refused) {
				message = refused.Message
			}
			text = modelRefusedText(a.options.AppName, value(w.Model), message)
		}
		var script *adapter.ScriptProgramError
		if text == "" && errors.As(err, &script) {
			text = script.Error()
		}
		if text == "" {
			detail := ""
			var userAction *adapter.UserActionError
			if errors.As(err, &userAction) {
				detail = userAction.Text
			} else if err != nil && !failedStart {
				a.logUnexpected(err)
			}
			var textErr error
			text, textErr = needsYouText(class, a.options.AppName, detail)
			if textErr != nil {
				return textErr
			}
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
	"clear":        {"stop_old", "create_conversation", "rebind", "remove_old", "start_app", "await_join"},
	"change_model": {"snapshot", "set_model", "read_back"},
	"start":        {"set_switch", "start_app", "await_join"}, "stop": {"set_switch", "stop_app"},
	"compact": {"compact"}, "stop_task": {"abort"}, "remove": {"stop_app", "apply_option", "delete_record"},
}

func (a *Actor) admit(ctx context.Context, c teamup.HostCommand) error {
	if _, ok := operationSteps[c.Kind]; !ok && c.Kind != "change_autocompact" {
		return fmt.Errorf("unknown host command %q", c.Kind)
	}
	if c.ID == "" || !json.Valid(c.Args) {
		return errors.New("invalid host command")
	}
	if c.Kind == "change_model" {
		if err := a.failWaitingModel(ctx, "Replaced by a later model change."); err != nil {
			return err
		}
	}
	if c.Kind != "create" && c.Kind != "add_existing" {
		reason := ""
		if a.worker.State == "needs_you" {
			reason = "setup_required"
			if value(a.worker.Reason) == "The conversation can't be opened. Clear it to start a new one, or remove the worker." {
				reason = "conversation_unavailable"
			}
		}
		state := a.worker.State
		if c.Kind == "start" && state == "limited" && a.limitJoining {
			state = "starting"
		}
		refusal, err := admitCommand(state, value(a.worker.SubState), reason, c.Kind, func(kind string) string {
			if a.options.CapabilityRefusal != nil {
				return a.options.CapabilityRefusal(kind)
			}
			if kind == "change_model" {
				var requested struct {
					Model  string
					Effort *string
				}
				if json.Unmarshal(c.Args, &requested) == nil && a.worker.Model != nil && *a.worker.Model == requested.Model && equalEffort(a.worker.Effort, requested.Effort) {
					return ""
				}
			}
			if kind != "compact" && kind != "stop_task" && kind != "change_model" {
				return ""
			}
			return adapterCapabilityRefusal(a.app.Static(), a.options.AppName, kind)
		})
		if err != nil {
			return err
		}
		if refusal != "" {
			return a.recordRefusal(ctx, c, refusal)
		}
	}
	if c.Kind == "change_autocompact" {
		return a.changeAutocompact(ctx, c)
	}
	if c.Kind == "change_model" {
		var args struct {
			Model  string
			Effort *string
		}
		if err := json.Unmarshal(c.Args, &args); err != nil {
			return err
		}
		if a.worker.Model != nil && *a.worker.Model == args.Model && equalEffort(a.worker.Effort, args.Effort) {
			return a.recordCommandOutcome(ctx, c, "done", "")
		}
		if a.options.ModelStep == nil {
			caps, err := a.capabilities(ctx)
			if err != nil {
				return a.recordRefusal(ctx, c, ModelReadRefusal(a.options.AppName, err))
			}
			if err = ValidateModel(caps, a.options.AppName, args.Model, args.Effort); err != nil {
				return a.recordRefusal(ctx, c, err.Error())
			}
		}
		if a.worker.State == "stopped" || a.worker.State == "needs_you" ||
			a.worker.State == "limited" && a.worker.LaunchNonce == nil {
			return a.saveStoredModel(ctx, c, args.Model, args.Effort)
		}
		if value(a.worker.SubState) == "busy" {
			c.Args = append(json.RawMessage(nil), c.Args...)
			a.waitingModel = &c
			return nil
		}
	}
	return a.startCommand(ctx, c)
}

// startCommand starts an already admitted command. A held model change uses
// this at Idle without repeating its admission-time capability read.
func (a *Actor) startCommand(ctx context.Context, c teamup.HostCommand) error {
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
	if c.Kind == "start" && w.State == "limited" {
		now := a.options.Now().UTC().UnixMicro()
		w.ResumesAtUS = &now
	}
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

func (a *Actor) failWaitingModel(ctx context.Context, text string) error {
	if a.waitingModel == nil {
		return nil
	}
	if err := a.recordCommandOutcome(ctx, *a.waitingModel, "failed", text); err != nil {
		return err
	}
	a.waitingModel = nil
	return nil
}
func (a *Actor) recordRefusal(ctx context.Context, c teamup.HostCommand, text string) error {
	return a.recordCommandOutcome(ctx, c, "refused", text)
}
func (a *Actor) recordCommandOutcome(ctx context.Context, c teamup.HostCommand, outcome, text string) error {
	o := outcomeRecord{CommandID: c.ID, MemberID: c.MemberID, Outcome: outcome, Text: text, RecordedAtUS: a.options.Now().UTC().UnixMicro()}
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
	dismissed := a.dismissalPending()
	retryOnNewModel := op.Kind == "change_model" && outcome == "done" && w.State == "limited" && !dismissed
	if retryOnNewModel {
		w.ResumesAtUS = &o.RecordedAtUS
		w.UpdatedAtUS = o.RecordedAtUS
	}
	if dismissed {
		if _, err := a.store.db.ExecContext(ctx, `DELETE FROM workers WHERE member_id=?`, op.MemberID); err != nil {
			return err
		}
	} else if err := a.store.finish(ctx, &w, op, o, remove); err != nil {
		return err
	}
	a.operation = nil
	if remove {
		a.worker.State = "removed"
		a.worker.SubState = nil
		a.worker.RecoveringSinceUS = nil
		a.worker.LaunchNonce = nil
	}
	if op.CommandID != dismissalID(op.MemberID) {
		a.reportOutcome(ctx, o)
	}
	if op.Kind == "change_model" {
		a.modelDeadline = time.Time{}
	}
	if retryOnNewModel {
		a.worker = w
		return a.resumeAfterModelChange(ctx)
	}
	if a.applyingModel != nil && a.applyingModel.ID == op.CommandID {
		a.applyingModel = nil
		if a.worker.State == "running" {
			w := cloneWorker(a.worker)
			w.SubState = stringPtr("idle")
			return a.write(ctx, w, nil)
		}
	}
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
	if !slices.Contains(a.app.Static().RemoveOptions, args.Conversation) {
		return "keep"
	}
	return args.Conversation
}

func (a *Actor) removeResultText() string {
	var args struct {
		Conversation string `json:"conversation"`
	}
	_ = json.Unmarshal(a.operation.Snapshot, &args)
	if args.Conversation != "" && args.Conversation != a.removeOption() {
		return fmt.Sprintf("%s can't %s a conversation from Teamup; it was kept.", a.options.AppName, args.Conversation)
	}
	return ""
}
func undoSentence(kind, app string, s journalStep) string {
	phrase := map[string]string{"create_conversation": "removing the new conversation", "set_model": "restoring the previous model", "reserve": "removing the worker's record"}[s.Step]
	if s.Step == "start_app" || s.Step == "stop_old" {
		phrase = "stopping the app"
		if kind == "clear" {
			phrase = "restarting the previous conversation"
		}
	}
	reason := map[string]string{
		"unsupported":         app + " doesn't allow it",
		"app_error":           app + " returned an error",
		"unknown_effect":      "the host restarted during this step",
		string(folderMissing): "its folder no longer exists",
	}[s.Reason]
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
			// A sentence already in the text is not said again.
			if sentence := undoSentence(op.Kind, a.options.AppName, s); !strings.Contains(text, sentence) {
				text = strings.TrimSpace(text + " " + sentence)
			}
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
