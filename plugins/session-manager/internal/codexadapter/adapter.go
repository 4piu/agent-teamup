// Package codexadapter implements the managed worker adapter on the native controller.
// Each actor owns one instance and one app-server per launch.
package codexadapter

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/conversation"
	"log"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
	"github.com/google/uuid"
)

var ErrConversationUnavailable = errors.New("The conversation can't be opened. Clear it to start a new one, or remove the worker.")

type Native interface {
	ReviewChanges(context.Context, string) error
	SetDaybreak(context.Context, string, bool) error
	SignedOut(context.Context) (bool, error)
	ListModels(context.Context) ([]codex.ModelOption, error)
	ListThreads(context.Context, string, *string) (codex.ThreadListPage, error)
	Start(context.Context, codex.StartOptions) (codex.ControllerObservation, error)
	Resume(context.Context, codex.ResumeOptions) (codex.ControllerObservation, error)
	Read(context.Context, string, bool) (codex.Thread, error)
	StartTurn(context.Context, string, string, string) (codex.Turn, error)
	WaitTurnTerminal(context.Context, string, string) (codex.Turn, error)
	ReadRateLimits(context.Context) (codex.RateLimitsRead, error)
	NotificationCursor() uint64
	WaitNotificationAfter(context.Context, uint64) (codex.Notification, error)
	Interrupt(context.Context, string, string) (codex.InterruptReceipt, error)
	Compact(context.Context, string) (any, error)
	UpdateSettings(context.Context, string, string, string) (codex.SettingsObservation, error)
	ArchiveThread(context.Context, string) error
	DeleteThread(context.Context, string) error
	Close(context.Context) error
	Done() <-chan struct{}
}
type Launcher func(context.Context, codex.LaunchOptions) (Native, error)
type Adapter struct {
	Executable, Project string
	HistoryPaths        *conversation.PathCache
	historyPaths        conversation.PathCache
	// MaxCandidates is the current max_candidates setting; 0 means the default.
	MaxCandidates           int
	Launch                  Launcher
	native                  Native
	subject                 adapter.Subject
	events                  <-chan adapter.Event
	cancel                  context.CancelFunc
	observerDone, relayDone <-chan struct{}
	mu                      sync.Mutex // activeTurn is shared with the notification observer.
	activeTurn              string
	// requests maps a turn to the landed request that opened it; guarded by mu.
	requests map[string]string
}

var _ adapter.Adapter = (*Adapter)(nil)

func (a *Adapter) ID() string { return codex.AdapterID }

func (a *Adapter) AppVersion(ctx context.Context) string {
	binary := a.Executable
	if binary == "" {
		binary = "codex"
	}
	return adapter.ReadAppVersion(ctx, binary, a.Project)
}

func (a *Adapter) launch(ctx context.Context, folder string, args []string, usage ...func([]codex.RuntimeLimitWindow)) (Native, error) {
	return a.launchWith(ctx, folder, args, nil, nil, usage...)
}
func (a *Adapter) launchWith(ctx context.Context, folder string, args []string, unauthorized, failure func(error), usage ...func([]codex.RuntimeLimitWindow)) (Native, error) {
	o := codex.LaunchOptions{Executable: a.Executable, Directory: folder, Args: args, Environment: os.Environ()}
	if len(usage) > 0 {
		o.Usage = usage[0]
	}
	o.UsageUnauthorized = unauthorized
	o.UsageFailure = failure
	if o.Executable == "" {
		o.Executable = "codex"
	}
	if a.Launch != nil {
		return a.Launch(ctx, o)
	}
	return codex.LaunchUnix(ctx, o)
}
func (a *Adapter) Capabilities(ctx context.Context) (adapter.Capabilities, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	n, err := a.launch(ctx, a.Project, []string{"app-server"})
	if err != nil {
		return adapter.Capabilities{}, nativeMessage(err)
	}
	defer n.Close(context.Background())
	signedOut, err := n.SignedOut(ctx)
	if err != nil {
		return adapter.Capabilities{}, nativeMessage(err)
	}
	if signedOut {
		return adapter.Capabilities{}, adapter.ErrSignedOut
	}
	models, err := n.ListModels(ctx)
	if err != nil {
		return adapter.Capabilities{}, nativeMessage(err)
	}
	candidates, err := a.candidates(ctx, n)
	if err != nil {
		return adapter.Capabilities{}, nativeMessage(err)
	}
	c := adapter.Capabilities{Models: []adapter.ModelChoice{}, RemoveOptions: []string{"keep", "archive", "delete"}, Compact: true, AbortTurn: true, ChangeModel: true, Autocompact: &adapter.AutocompactRange{Min: 100000, Max: 1000000}, Candidates: candidates}
	for _, m := range models {
		if !m.Hidden {
			c.Models = append(c.Models, adapter.ModelChoice{Model: m.Model, Efforts: append([]string{}, m.ReasoningEfforts...)})
		}
	}
	if err := n.Close(ctx); err != nil {
		return adapter.Capabilities{}, nativeMessage(err)
	}
	return c, nil
}
func (a *Adapter) Static() adapter.Capabilities {
	return adapter.Capabilities{RemoveOptions: []string{"keep", "archive", "delete"}, Compact: true, AbortTurn: true, ChangeModel: true, Autocompact: &adapter.AutocompactRange{Min: 100000, Max: 1000000}}
}
func (a *Adapter) Candidates(ctx context.Context) ([]adapter.Candidate, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	n, err := a.launch(ctx, a.Project, []string{"app-server"})
	if err != nil {
		return nil, nativeMessage(err)
	}
	defer n.Close(context.Background())
	result, err := a.candidates(ctx, n)
	if err != nil {
		return nil, nativeMessage(err)
	}
	if err = n.Close(ctx); err != nil {
		return nil, nativeMessage(err)
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	return result, nil
}
func (a *Adapter) candidates(ctx context.Context, n Native) ([]adapter.Candidate, error) {
	result := []adapter.Candidate{}
	var cursor *string
	scanned := 0
	limit := adapter.CandidateLimit(a.MaxCandidates)
	for scanned < limit {
		page, err := n.ListThreads(ctx, a.Project, cursor)
		if err != nil {
			return nil, err
		}
		for _, t := range page.Threads {
			if scanned == limit {
				break
			}
			scanned++
			if t.AdoptableRoot(a.Project) {
				title := t.Name
				if title == "" {
					title = t.Preview
				}
				result = append(result, adapter.Candidate{Conversation: t.ID, Title: title, Folder: t.CWD})
			}
		}
		if page.NextCursor == nil {
			break
		}
		cursor = page.NextCursor
	}
	return result, nil
}
func (a *Adapter) Create(ctx context.Context, folder string, template map[string]json.RawMessage, model string, effort adapter.Effort) (subject adapter.Subject, resultErr error) {
	defer func() {
		if errors.Is(resultErr, context.DeadlineExceeded) {
			resultErr = &messageError{text: "Codex didn't finish setting up the conversation.", cause: resultErr}
		}
	}()

	n, err := a.launch(ctx, folder, []string{"app-server"})
	if err != nil {
		return subject, nativeMessage(err)
	}
	var thread string
	defer func() {
		if resultErr != nil && thread != "" {
			cleanup, stop := context.WithTimeout(context.Background(), 15*time.Second)
			_ = n.DeleteThread(cleanup, thread)
			stop()
		}
		_ = n.Close(context.Background())
	}()
	o := codex.StartOptions{CWD: folder, Model: model, ReasoningEffort: value(effort), Sandbox: sandbox(template), BaseInstructions: templateText(template, "base_instructions"), Ephemeral: false,
		// The setup prompt runs before the manager owns the conversation; a
		// folder that names its own teamup server must not let it join the room.
		Config: map[string]any{"mcp_servers": map[string]any{"teamup": map[string]any{"enabled": false}}}}
	started, err := n.Start(ctx, o)
	if refusal, ok := codex.AsControllerError(err); ok && refusal.Kind == codex.ErrorMissingTeamupTransport && refusal.DefiniteNoEffect {
		// Codex merges the override with any existing transport. Supply a
		// disabled stdio entry only when config loading found no transport.
		o.Config = map[string]any{"mcp_servers": map[string]any{"teamup": map[string]any{"command": "", "enabled": false}}}
		started, err = n.Start(ctx, o)
	}
	if err != nil {
		return subject, nativeMessage(err)
	}
	thread = started.Thread.ID
	turnCtx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	turn, err := n.StartTurn(turnCtx, thread, uuid.NewString(), "Teamup created this conversation. Reply with OK.")
	if err == nil {
		var done codex.Turn
		if done, err = n.WaitTurnTerminal(turnCtx, thread, turn.ID); err == nil && done.Status == "failed" {
			message, name := done.FailureInfo()
			log.Printf("codex: the setup turn failed: %s", message)
			if name == codex.Unauthorized {
				return subject, &adapter.UserActionError{Text: "Sign in to Codex on this machine, then press Start.", Err: &authFailure{text: message}}
			}
			return subject, &messageError{text: "Codex didn't finish setting up the conversation."}
		}
	}
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return subject, &messageError{text: "Codex didn't finish setting up the conversation.", cause: err}
		}
		return subject, nativeMessage(err)
	}
	if err = n.Close(ctx); err != nil {
		return subject, nativeMessage(err)
	}
	return adapter.Subject{Namespace: codex.SubjectNamespace, Value: thread}, nil
}
func (a *Adapter) Adopt(ctx context.Context, id string) (adapter.Subject, string, error) {
	n, err := a.launch(ctx, a.Project, []string{"app-server"})
	if err != nil {
		return adapter.Subject{}, "", nativeMessage(err)
	}
	defer n.Close(context.Background())
	candidates, err := a.candidates(ctx, n)
	if err != nil {
		return adapter.Subject{}, "", nativeMessage(err)
	}
	for _, c := range candidates {
		if c.Conversation == id {
			return adapter.Subject{Namespace: codex.SubjectNamespace, Value: id}, c.Folder, nil
		}
	}
	return adapter.Subject{}, "", ErrConversationUnavailable
}
func (a *Adapter) Start(ctx context.Context, l adapter.Launch) (<-chan adapter.Event, error) {
	if err := adapter.CheckAppProgram("Codex", a.Executable, "codex"); err != nil {
		return nil, err
	}
	if a.native != nil {
		return nil, errors.New("Codex is already running.")
	}
	program, err := adapter.ManagedConnectorProgram(a.Project)
	if err != nil {
		return nil, err
	}
	args := []string{"app-server"}
	if l.Autocompact != nil {
		args = append(args, "-c", "model_auto_compact_token_limit="+strconv.FormatInt(*l.Autocompact, 10))
	}
	eventCtx, cancel := context.WithCancel(context.Background())
	events, publish, relayDone := nativeEvents(eventCtx)
	buckets := &limitBuckets{}
	n, err := a.launchWith(ctx, l.Folder, args, func(err error) {
		// The usage read says the sign-in is gone: the same failure as a turn's unauthorized.
		publish(adapter.Event{Kind: adapter.Error, Err: &authFailure{text: nativeMessage(err).Error()}})
	}, l.UsageFailure, func(ws []codex.RuntimeLimitWindow) { buckets.publish(ws, publish) })
	if err != nil {
		cancel()
		<-relayDone
		return nil, nativeMessage(err)
	}
	failed := true
	defer func() {
		if failed {
			_ = n.Close(context.Background())
			cancel()
			<-relayDone
		}
	}()
	cursor := n.NotificationCursor()
	env := map[string]string{}
	for _, pair := range l.Env {
		key, v, ok := strings.Cut(pair, "=")
		if !ok {
			continue
		}
		switch key {
		case "TEAMUP_MANAGED_LINK", "TEAMUP_MANAGED_MEMBER", "TEAMUP_MANAGED_NONCE", "TEAMUP_MANAGED_SUBJECT":
			env[key] = v
		}
	}
	o := codex.ResumeOptions{ThreadID: l.Subject.Value, CWD: l.Folder, Sandbox: sandbox(l.Template), Config: map[string]any{"mcp_servers": map[string]any{"teamup": map[string]any{"command": program, "args": []string{"connector", "codex", "mcp", "--managed", "--project", a.Project}, "cwd": a.Project, "default_tools_approval_mode": "approve", "env": env}}}}
	if l.Model != "" {
		o.Model = l.Model
		o.ReasoningEffort = value(l.Effort)
	}
	if _, err = n.Resume(ctx, o); err != nil {
		err = nativeMessage(endedWith(ctx, n, err))
		if strings.Contains(err.Error(), "already has an active writer") {
			return nil, &adapter.UserActionError{Text: "This conversation is open in another Codex window. Close it there, then add it again.", Err: err}
		}
		return nil, err
	}
	thread, err := n.Read(ctx, l.Subject.Value, true)
	if err != nil {
		return nil, nativeMessage(endedWith(ctx, n, err))
	}
	a.native, a.subject, a.events, a.cancel, a.relayDone = n, l.Subject, events, cancel, relayDone
	l.ReportOwnedProcess(n)
	a.mu.Lock()
	a.activeTurn = ""
	a.requests = nil
	initial := adapter.Idle
	if thread.Status.Type == "active" {
		initial = adapter.Busy
		for _, turn := range thread.Turns {
			if turn.Status == "inProgress" {
				a.activeTurn = turn.ID
				break
			}
		}
	}
	a.mu.Unlock()
	publish(adapter.Event{Kind: initial})
	done := make(chan struct{})
	a.observerDone = done
	go func() {
		defer close(done)
		a.observe(eventCtx, n, l.Subject.Value, cursor, publish, buckets, l.UsageFailure)
	}()
	failed = false
	return events, nil
}
func (a *Adapter) observe(ctx context.Context, n Native, thread string, cursor uint64, publish func(adapter.Event), buckets *limitBuckets, usageFailure func(error)) {
	activity := &conversation.ActivityObserver{App: "codex"}
	readCtx, cancel := context.WithCancel(ctx)
	type observation struct {
		event codex.Notification
		err   error
	}
	next := make(chan observation)
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		for {
			event, err := n.WaitNotificationAfter(readCtx, cursor)
			select {
			case next <- observation{event, err}:
			case <-readCtx.Done():
				return
			}
			if err != nil {
				return
			}
			cursor = event.Sequence
		}
	}()
	defer func() { cancel(); <-readerDone }()
	var trace turnTrace
	var background backgroundTasks
	for {
		select {
		case <-ctx.Done():
			return
		case <-n.Done():
			publish(adapter.Event{Kind: adapter.Exited, Err: exitOf(n)})
			return
		case observed := <-next:
			if ctx.Err() != nil {
				return
			}
			if observed.err != nil {
				// A notification stream that fails because the app's process is
				// ending is the exit, not an app error: it follows within the
				// drain bound.
				if adapter.ProcessEnded(n, n.Done()) {
					publish(adapter.Event{Kind: adapter.Exited, Err: exitOf(n)})
				} else {
					publish(adapter.Event{Kind: adapter.Error, Err: nativeMessage(observed.err)})
				}
				return
			}
			event := observed.event
			if event.Method == "account/rateLimits/updated" {
				// A push whose windows are both null reports nothing.
				at := event.ObservedAt
				if at.IsZero() {
					at = time.Now().UTC()
				}
				if windows := codex.ParseRateLimitsPush(event.Params, at); len(windows) > 0 {
					buckets.publish(windows, publish)
				}
				trace.add(event)
				continue
			}
			var header struct {
				ThreadID string `json:"threadId"`
				TurnID   string `json:"turnId"`
			}
			_ = json.Unmarshal(event.Params, &header)
			previous := background.count()
			background.observe(event, thread, header.ThreadID)
			if count := background.count(); count != previous {
				publish(adapter.Event{Kind: adapter.BackgroundTasks, BackgroundTasks: count})
			}
			if header.ThreadID != "" && header.ThreadID != thread {
				continue
			}
			if header.ThreadID == thread {
				raw, _ := json.Marshal(map[string]any{"method": event.Method, "params": event.Params})
				if text, ok := activity.Observe(raw); ok {
					publish(adapter.Event{Kind: adapter.Activity, Activity: &text})
				}
			}
			if event.Method == "turn/started" {
				trace.reset()
			}
			trace.add(event)
			if event.Method == "thread/tokenUsage/updated" && header.ThreadID == thread {
				if usage, ok := codexContext(event.Params); ok {
					publish(adapter.Event{Kind: adapter.Context, Context: usage})
				}
				continue
			}
			if event.Method == "item/started" {
				// Codex took a landed prompt into a turn. Other
				// items, and user messages Teamup didn't land, carry no clientId we sent.
				var item struct {
					ThreadID string `json:"threadId"`
					Item     struct {
						Type     string `json:"type"`
						ClientID string `json:"clientId"`
					} `json:"item"`
				}
				if json.Unmarshal(event.Params, &item) == nil && item.ThreadID == thread && item.Item.Type == "userMessage" && item.Item.ClientID != "" {
					if header.TurnID != "" {
						a.mu.Lock()
						if a.requests == nil {
							a.requests = map[string]string{}
						}
						if _, known := a.requests[header.TurnID]; !known {
							a.requests[header.TurnID] = item.Item.ClientID
						}
						a.mu.Unlock()
					}
					publish(adapter.Event{Kind: adapter.Taken, RequestID: item.Item.ClientID})
				}
				continue
			}
			if event.Method != "turn/started" && event.Method != "turn/completed" {
				continue
			}
			var value struct {
				ThreadID string     `json:"threadId"`
				Turn     codex.Turn `json:"turn"`
			}
			if err := json.Unmarshal(event.Params, &value); err != nil {
				publish(adapter.Event{Kind: adapter.Error, Err: err})
				return
			}
			if value.ThreadID != thread {
				continue
			}
			a.mu.Lock()
			kind := adapter.Idle
			request := ""
			if event.Method == "turn/started" {
				a.activeTurn = value.Turn.ID
				kind = adapter.Busy
			} else {
				a.activeTurn = ""
				request = a.requests[value.Turn.ID]
				delete(a.requests, value.Turn.ID)
			}
			a.mu.Unlock()
			if kind == adapter.Idle && value.Turn.Status == "failed" {
				message, name := value.Turn.FailureInfo()
				switch name {
				case codex.UsageLimitExceeded:
					a.publishLimited(ctx, n, publish, buckets, request, trace.take(), usageFailure)
				case codex.Unauthorized:
					publish(adapter.Event{Kind: adapter.Error, RequestID: request, Err: &authFailure{text: message}})
				default:
					if message == "" {
						message = "no error text"
					}
					publish(adapter.Event{Kind: kind, RequestID: request, Failed: true, Err: errors.New(message)})
				}
				continue
			}
			publish(adapter.Event{Kind: kind, RequestID: request})
		}
	}
}

// readTimeout bounds the account read made when a turn is refused.
const readTimeout = 5 * time.Second

// publishLimited reports a turn refused for the usage limit : the account
// is read once for the window that refused it  and its windows are
// reported before the turn.
func (a *Adapter) publishLimited(ctx context.Context, n Native, publish func(adapter.Event), buckets *limitBuckets, request string, frames []json.RawMessage, usageFailure func(error)) {
	event := adapter.Event{Kind: adapter.Limited, RequestID: request, RawFrames: frames}
	readCtx, cancel := context.WithTimeout(ctx, readTimeout)
	read, err := n.ReadRateLimits(readCtx)
	cancel()
	if err != nil {
		if usageFailure == nil {
			event.TraceNote = "the account usage read failed: " + err.Error()
		} else if ctx.Err() == nil {
			usageFailure(err)
		}
	} else {
		latest := func(full bool) {
			for _, w := range read.Windows {
				if (full || w.UsedPercent == 100) && w.ResetsAt != nil && w.ResetsAt.After(event.ResetAt) {
					event.ResetAt = *w.ResetsAt
				}
			}
		}
		latest(false)
		if event.ResetAt.IsZero() && read.OrdinaryUsageAllowed != nil && !*read.OrdinaryUsageAllowed {
			// The app says usage isn't allowed: a rounded 99 is still a refusal.
			latest(true)
		}
		if len(read.Windows) > 0 {
			buckets.publish(read.Windows, publish)
		}
	}
	publish(event)
}

// limitBuckets keeps the last windows of each bucket, so one bucket's push
// does not drop another's windows from the full set a Limits event carries.
type limitBuckets struct {
	mu       sync.Mutex
	byBucket map[string][]adapter.LimitWindow
}

func newLimitWindows(windows []codex.RuntimeLimitWindow) map[string][]adapter.LimitWindow {
	out := map[string][]adapter.LimitWindow{}
	for _, w := range windows {
		label := ""
		if w.BucketLabel != nil {
			label = *w.BucketLabel
		}
		var reset time.Time
		if w.ResetsAt != nil {
			reset = *w.ResetsAt
		}
		out[w.BucketID] = append(out[w.BucketID], adapter.LimitWindow{BucketID: w.BucketID, BucketLabel: label, Slot: w.Slot, Kind: w.Kind, WindowMinutes: int(w.WindowMinutes), UsedPercent: w.UsedPercent, ResetsAt: reset, ObservedAt: w.ObservedAt, Source: "codex.app_server"})
	}
	return out
}
func (b *limitBuckets) full() []adapter.LimitWindow {
	ids := make([]string, 0, len(b.byBucket))
	for id := range b.byBucket {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var out []adapter.LimitWindow
	for _, id := range ids {
		out = append(out, b.byBucket[id]...)
	}
	return out
}

// replace sets the windows of the buckets a push or an account read names.
func (b *limitBuckets) publish(windows []codex.RuntimeLimitWindow, publish func(adapter.Event)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	publish(adapter.Event{Kind: adapter.Limits, Windows: b.replaceLocked(windows)})
}
func (b *limitBuckets) replace(windows []codex.RuntimeLimitWindow) []adapter.LimitWindow {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.replaceLocked(windows)
}
func (b *limitBuckets) replaceLocked(windows []codex.RuntimeLimitWindow) []adapter.LimitWindow {
	if b.byBucket == nil {
		b.byBucket = map[string][]adapter.LimitWindow{}
	}
	for id, ws := range newLimitWindows(windows) {
		if old := b.byBucket[id]; len(old) > 0 && old[0].ObservedAt.After(ws[0].ObservedAt) {
			continue
		}
		b.byBucket[id] = ws
	}
	return b.full()
}

// maximumTurnTrace bounds the frames kept for one turn : the
// oldest are dropped first.
const maximumTurnTrace = 256 << 10

// turnTrace keeps the app-server notifications of the turn in progress, from
// its turn/started on, as the frames the app sent.
type turnTrace struct {
	frames []json.RawMessage
	size   int
}

func (t *turnTrace) reset() { t.frames, t.size = nil, 0 }
func (t *turnTrace) add(n codex.Notification) {
	frame := n.Raw
	if len(frame) == 0 {
		var err error
		frame, err = json.Marshal(struct {
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}{n.Method, n.Params})
		if err != nil {
			return
		}
	}
	t.frames = append(t.frames, frame)
	t.size += len(frame)
	for t.size > maximumTurnTrace && len(t.frames) > 0 {
		t.size -= len(t.frames[0])
		t.frames = t.frames[1:]
	}
}
func (t *turnTrace) take() []json.RawMessage {
	out := t.frames
	t.reset()
	return out
}
func (a *Adapter) Attach(ctx context.Context, l adapter.Launch) (<-chan adapter.Event, error) {
	if a.running() && a.subject == l.Subject {
		return a.events, nil
	}
	return nil, errors.New("Codex is not running.")
}
func (a *Adapter) running() bool {
	if a.native == nil {
		return false
	}
	select {
	case <-a.native.Done():
		return false
	default:
		return true
	}
}
func (a *Adapter) Land(ctx context.Context, requestID, prompt string) error {
	if !a.running() {
		return errors.New("Codex is not running.")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.activeTurn != "" {
		return errors.New("Codex is busy.")
	}
	turn, err := a.native.StartTurn(ctx, a.subject.Value, requestID, prompt)
	if err != nil {
		return nativeMessage(err)
	}
	// Set immediately: a second landing cannot slip ahead of turn/started.
	a.activeTurn = turn.ID
	if a.requests == nil {
		a.requests = map[string]string{}
	}
	a.requests[turn.ID] = requestID
	return nil
}
func (a *Adapter) Stop(ctx context.Context, _ adapter.Subject) error {
	if a.native == nil {
		return nil
	}
	if a.cancel != nil {
		a.cancel()
	}
	err := a.native.Close(ctx)
	if a.observerDone != nil {
		<-a.observerDone
	}
	if a.relayDone != nil {
		<-a.relayDone
	}
	a.native = nil
	a.events = nil
	a.mu.Lock()
	a.activeTurn = ""
	a.requests = nil
	a.mu.Unlock()
	return nativeMessage(err)
}
func (a *Adapter) AbortTurn(ctx context.Context, s adapter.Subject) error {
	if !a.running() {
		return errors.New("Codex is not running.")
	}
	a.mu.Lock()
	turn := a.activeTurn
	a.mu.Unlock()
	_, err := a.native.Interrupt(ctx, s.Value, turn)
	return nativeMessage(err)
}
func (a *Adapter) Compact(ctx context.Context, s adapter.Subject) error {
	if !a.running() {
		return errors.New("Codex is not running.")
	}
	_, err := a.native.Compact(ctx, s.Value)
	return nativeMessage(err)
}
func (a *Adapter) SetModel(ctx context.Context, s adapter.Subject, model string, effort adapter.Effort) error {
	if !a.running() {
		return errors.New("Codex is not running.")
	}
	_, err := a.native.UpdateSettings(ctx, s.Value, model, value(effort))
	return nativeMessage(err)
}
func (a *Adapter) ReadModel(ctx context.Context, s adapter.Subject) (string, adapter.Effort, error) {
	if !a.running() {
		return "", nil, errors.New("Codex is not running.")
	}
	t, err := a.native.Read(ctx, s.Value, true)
	return value(t.Model), t.ReasoningEffort, nativeMessage(err)
}
func (a *Adapter) disposition(ctx context.Context, s adapter.Subject, archive bool) error {
	n := a.native
	if !a.running() {
		var err error
		n, err = a.launch(ctx, a.Project, []string{"app-server"})
		if err != nil {
			return nativeMessage(err)
		}
		defer nativeprocess.WaitForCleanup(ctx, func() { _ = n.Close(ctx) })
	}
	if archive {
		return nativeMessage(n.ArchiveThread(ctx, s.Value))
	}
	return nativeMessage(n.DeleteThread(ctx, s.Value))
}
func (a *Adapter) ArchiveSession(ctx context.Context, s adapter.Subject) error {
	return a.disposition(ctx, s, true)
}
func (a *Adapter) DeleteSession(ctx context.Context, s adapter.Subject) error {
	return a.disposition(ctx, s, false)
}
func (a *Adapter) Classify(err error) adapter.Class {
	var script *adapter.ScriptProgramError
	if errors.As(err, &script) {
		return adapter.SetupRequired
	}
	if errors.Is(err, ErrConversationUnavailable) {
		return adapter.ConversationUnavailable
	}
	var failure *authFailure
	if errors.As(err, &failure) {
		return adapter.AuthRequired
	}
	var preflight *codex.PreflightError
	if errors.As(err, &preflight) && preflight.Code == codex.PreflightAuthRequired {
		return adapter.AuthRequired
	}
	var rpc *codex.ControllerError
	if errors.As(err, &rpc) && rpc.Code == -32600 {
		if strings.HasPrefix(rpc.Message, "codex account authentication required") {
			return adapter.AuthRequired
		}
		if strings.HasPrefix(rpc.Message, "no rollout found for thread id") {
			return adapter.ConversationUnavailable
		}
	}
	return adapter.Recoverable
}

// authFailure is a turn Codex failed because the account isn't signed in. Its text is the app's own message.
type authFailure struct{ text string }

func (e *authFailure) Error() string { return e.text }

type messageError struct {
	text  string
	cause error
}

func (e *messageError) Error() string { return e.text }
func (e *messageError) Unwrap() error { return e.cause }

// endedWith returns err as the end of the app's process when that process
// ended on its own while the call failed.
func endedWith(ctx context.Context, n Native, err error) error {
	if c, ok := n.(interface {
		EndedWith(context.Context, error) error
	}); ok {
		return c.EndedWith(ctx, err)
	}
	return err
}

// exitOf is the Exited event's error: how the app's process ended.
func exitOf(n Native) error {
	if e, ok := n.(interface {
		Exit() *nativeprocess.ProcessExit
	}); ok {
		if exit := e.Exit(); exit != nil {
			return adapter.AppExitOf(exit)
		}
	}
	return adapter.AppExitOf(nil)
}

func nativeMessage(err error) error {
	if err == nil {
		return nil
	}
	var exit *nativeprocess.ProcessExit
	if errors.As(err, &exit) {
		return adapter.AppExitOf(err)
	}
	var rpc *codex.ControllerError
	if errors.As(err, &rpc) {
		return &messageError{text: rpc.Message, cause: err}
	}
	return err
}
func value(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
func templateText(t map[string]json.RawMessage, key string) string {
	var s string
	_ = json.Unmarshal(t[key], &s)
	return s
}
func sandbox(t map[string]json.RawMessage) string {
	s := templateText(t, "sandbox")
	if s == "" {
		s = "danger-full-access"
	}
	return s
}
