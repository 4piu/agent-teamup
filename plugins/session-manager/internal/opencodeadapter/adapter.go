// Package opencodeadapter implements the managed-worker seam with one owned OpenCode server per launch.
package opencodeadapter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/conversation"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/opencode"
	"log"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

var errSignIn = errors.New("OpenCode sign-in is required.")
var errConversationUnavailable = errors.New("The conversation can't be opened. Clear it to start a new one, or remove the worker.")
var eventOpenTimeout = 10 * time.Second
var errEventOpen = errors.New("OpenCode's event stream didn't open.")

type Native interface {
	Commands(context.Context) ([]opencode.AppCommand, error)
	SendCommand(context.Context, string, string, string) error
	Messages(context.Context, string, string, int) (opencode.MessagePage, error)
	CreateSession(context.Context, opencode.CreateOptions) (opencode.Session, error)
	GetSession(context.Context, string) (opencode.Session, error)
	ListModels(context.Context) ([]opencode.ModelOption, error)
	ReadModels(context.Context) ([]opencode.ModelOption, error)
	HasActiveCredential(context.Context) (bool, error)
	ListSessions(context.Context, *string) (opencode.SessionListPage, error)
	SessionActive(context.Context, string) (bool, error)
	SwitchModel(context.Context, string, opencode.ModelRef) (opencode.Session, error)
	PromptMessage(context.Context, string, string) (string, error)
	Compact(context.Context, string) error
	Interrupt(context.Context, string) (bool, error)
	DeleteSession(context.Context, string) error
	ReadUsage(context.Context) (opencode.Usage, error)
	WatchExecutions(context.Context, func(), func(opencode.ExecutionEvent)) error
	Close(context.Context) error
	Done() <-chan struct{}
}
type Launcher func(context.Context, opencode.LaunchOptions) (Native, error)
type Adapter struct {
	Executable, Project string
	// MaxCandidates is the current max_candidates setting; 0 means the default.
	MaxCandidates           int
	Launch                  Launcher
	native                  Native
	subject                 adapter.Subject
	events                  <-chan adapter.Event
	cancel                  context.CancelFunc
	observerDone, relayDone <-chan struct{}
	mu                      sync.Mutex
	busy                    bool
	contextWindow           *int64
	contextWindows          map[string]*int64
	// landings maps an inbox message ID to the landing's request ID until a
	// turn takes it (guarded by mu).
	landings map[string]string
	// The execution in progress (guarded by mu): whether one is open, the
	// request whose landing it answers, the landings it answers that aren't
	// yet reported taken, whether it has shown the model call accepted, the
	// landings delivered before it opened or while another turn ran (each
	// waits for its own turn), and its frames.
	executing       bool
	executionAsk    string
	pendingAsks     []string
	accepted        bool
	aheadAsks       []string
	executionFrames turnTrace
	activity        conversation.ActivityObserver
}

var _ adapter.Adapter = (*Adapter)(nil)

func (a *Adapter) ID() string { return opencode.AdapterID }

func (a *Adapter) AppVersion(ctx context.Context) string {
	binary := a.Executable
	if binary == "" {
		binary = "opencode"
	}
	return adapter.ReadAppVersion(ctx, binary, a.Project)
}

func (a *Adapter) launch(ctx context.Context, folder, config string) (Native, error) {
	binary := a.Executable
	if binary == "" {
		binary = "opencode"
	}
	if !strings.Contains(binary, "/") {
		var err error
		binary, err = exec.LookPath(binary)
		if err != nil {
			return nil, err
		}
	}
	env := []string{}
	for _, v := range os.Environ() {
		k, _, _ := strings.Cut(v, "=")
		if k != "OPENCODE_CONFIG_CONTENT" && k != "OPENCODE_DISABLE_PROJECT_CONFIG" {
			env = append(env, v)
		}
	}
	env = append(env, "OPENCODE_DISABLE_PROJECT_CONFIG=1")
	if config != "" {
		env = append(env, "OPENCODE_CONFIG_CONTENT="+config)
	}
	o := opencode.LaunchOptions{Executable: binary, Directory: folder, Environment: env, Trace: func(s string) { log.Print("opencode: " + s) }}
	if a.Launch != nil {
		return a.Launch(ctx, o)
	}
	return opencode.Launch(ctx, o)
}

// Struct field order fixes the launch config bytes, including the managed environment order.
func (a *Adapter) launchConfig(l adapter.Launch, program string) string {
	type environment struct {
		Link    string `json:"TEAMUP_MANAGED_LINK"`
		Member  string `json:"TEAMUP_MANAGED_MEMBER"`
		Nonce   string `json:"TEAMUP_MANAGED_NONCE"`
		Subject string `json:"TEAMUP_MANAGED_SUBJECT"`
	}
	type server struct {
		Type        string      `json:"type"`
		Command     []string    `json:"command"`
		CWD         string      `json:"cwd"`
		Environment environment `json:"environment"`
		Disabled    bool        `json:"disabled"`
	}
	values := map[string]string{}
	for _, v := range l.Env {
		k, v, ok := strings.Cut(v, "=")
		if ok {
			values[k] = v
		}
	}
	c := struct {
		MCP struct {
			Teamup server `json:"teamup"`
		} `json:"mcp"`
		Permission map[string]string `json:"permission"`
	}{Permission: map[string]string{"*": "allow"}}
	c.MCP.Teamup = server{"local", []string{program, "connector", "opencode", "mcp", "--managed", "--project", a.Project}, a.Project, environment{values["TEAMUP_MANAGED_LINK"], values["TEAMUP_MANAGED_MEMBER"], values["TEAMUP_MANAGED_NONCE"], values["TEAMUP_MANAGED_SUBJECT"]}, false}
	b, _ := json.Marshal(c)
	return string(b)
}
func (a *Adapter) Static() adapter.Capabilities {
	return adapter.Capabilities{RemoveOptions: []string{"keep", "delete"}, Compact: true, AbortTurn: true, ChangeModel: true}
}
func (a *Adapter) Capabilities(ctx context.Context) (adapter.Capabilities, error) {
	return a.capabilitiesFor(ctx, "")
}

// CapabilitiesForModel is Capabilities for the read that words a failed start
// of a worker on model: a catalog without the model's provider, while that
// provider's sign-in is active, is read again before it is believed.
func (a *Adapter) CapabilitiesForModel(ctx context.Context, model string) (adapter.Capabilities, error) {
	return a.capabilitiesFor(ctx, model)
}

func (a *Adapter) capabilitiesFor(ctx context.Context, model string) (adapter.Capabilities, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	n, err := a.launch(ctx, a.Project, "")
	if err != nil {
		return adapter.Capabilities{}, err
	}
	defer n.Close(context.Background())
	provider, _, _ := strings.Cut(model, "/")
	models, err := listModelsForProvider(ctx, n, provider)
	if err != nil {
		return adapter.Capabilities{}, err
	}
	candidates, err := a.candidates(ctx, n)
	if err != nil {
		return adapter.Capabilities{}, err
	}
	c := a.Static()
	c.Models = []adapter.ModelChoice{}
	c.Candidates = candidates
	for _, m := range models {
		c.Models = append(c.Models, adapter.ModelChoice{Model: m.Model, Efforts: append([]string{}, m.Variants...)})
	}
	return c, nil
}
func (a *Adapter) candidates(ctx context.Context, n Native) ([]adapter.Candidate, error) {
	result := []adapter.Candidate{}
	var cursor *string
	scanned := 0
	limit := adapter.CandidateLimit(a.MaxCandidates)
	for scanned < limit {
		page, err := n.ListSessions(ctx, cursor)
		if err != nil {
			return nil, err
		}
		for _, s := range page.Sessions {
			if scanned == limit {
				break
			}
			scanned++
			if s.AdoptableRoot(a.Project) {
				result = append(result, adapter.Candidate{Conversation: s.ID, Title: s.Title, Folder: s.Directory})
			}
		}
		if page.NextCursor == nil {
			break
		}
		cursor = page.NextCursor
	}
	return result, nil
}
func (a *Adapter) Candidates(ctx context.Context) ([]adapter.Candidate, error) {
	n, err := a.launch(ctx, a.Project, "")
	if err != nil {
		return nil, err
	}
	defer n.Close(context.Background())
	return a.candidates(ctx, n)
}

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

// exitError turns a process exit reported by the controller into the
// AppExitError that carries it; any other error is returned as it is.
func exitError(err error) error {
	var exit *nativeprocess.ProcessExit
	if errors.As(err, &exit) {
		return adapter.AppExitOf(err)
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

func modelRef(model string, effort adapter.Effort) opencode.ModelRef {
	p, id, _ := strings.Cut(model, "/")
	m := opencode.ModelRef{ProviderID: p, ID: id}
	if effort != nil {
		m.Variant = *effort
	}
	return m
}
func (a *Adapter) Create(ctx context.Context, folder string, _ map[string]json.RawMessage, model string, effort adapter.Effort) (subject adapter.Subject, resultErr error) {
	n, err := a.launch(ctx, folder, "")
	if err != nil {
		return subject, err
	}
	var s opencode.Session
	defer func() {
		if resultErr != nil && s.ID != "" {
			cleanup, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			_ = n.DeleteSession(cleanup, s.ID)
			cancel()
		}
		_ = n.Close(context.Background())
	}()
	m := modelRef(model, effort)
	s, err = n.CreateSession(ctx, opencode.CreateOptions{Model: &m})
	if err != nil {
		return subject, err
	}
	if err = n.Close(ctx); err != nil {
		return subject, err
	}
	return adapter.Subject{Namespace: opencode.SubjectNamespace, Value: s.ID}, nil
}
func (a *Adapter) Adopt(ctx context.Context, id string) (adapter.Subject, string, error) {
	cs, err := a.Candidates(ctx)
	if err != nil {
		return adapter.Subject{}, "", err
	}
	for _, c := range cs {
		if c.Conversation == id {
			return adapter.Subject{Namespace: opencode.SubjectNamespace, Value: id}, c.Folder, nil
		}
	}
	return adapter.Subject{}, "", errConversationUnavailable
}
func (a *Adapter) Start(ctx context.Context, l adapter.Launch) (_ <-chan adapter.Event, startErr error) {
	if err := adapter.CheckAppProgram("OpenCode", a.Executable, "opencode"); err != nil {
		return nil, err
	}
	if a.running() {
		return nil, errors.New("OpenCode is already running.")
	}
	program, err := adapter.ManagedConnectorProgram(a.Project)
	if err != nil {
		return nil, err
	}
	n, err := a.launch(ctx, l.Folder, a.launchConfig(l, program))
	if err != nil {
		return nil, exitError(err)
	}
	failed := true
	defer func() {
		if startErr != nil {
			// The app's process ending on its own is a quit, not whatever the failed call said.
			startErr = exitError(endedWith(ctx, n, startErr))
		}
		if failed {
			_ = n.Close(context.Background())
		}
	}()
	session, err := n.GetSession(ctx, l.Subject.Value)
	if err != nil {
		return nil, err
	}
	workerModel := l.Model
	if workerModel == "" && session.Model != nil {
		workerModel = session.Model.ProviderID + "/" + session.Model.ID
	}
	provider, _, _ := strings.Cut(workerModel, "/")
	models, err := listModelsForProvider(ctx, n, provider)
	if err != nil {
		return nil, err
	}
	contextWindows := make(map[string]*int64, len(models))
	for _, m := range models {
		contextWindows[m.Model] = m.ContextWindow
	}
	if provider != "" {
		found := false
		for _, m := range models {
			p, _, _ := strings.Cut(m.Model, "/")
			if p == provider {
				found = true
				break
			}
		}
		if !found {
			active, err := n.HasActiveCredential(ctx)
			if err != nil {
				return nil, err
			}
			if !active {
				return nil, errSignIn
			}
			return nil, errors.New("OpenCode's provider models are unavailable.")
		}
	}
	if l.Model != "" {
		wanted := modelRef(l.Model, l.Effort)
		if session.Model == nil || *session.Model != wanted {
			confirmed, switchErr := n.SwitchModel(ctx, l.Subject.Value, wanted)
			if switchErr != nil {
				return nil, switchErr
			}
			workerModel = ""
			if confirmed.Model != nil {
				workerModel = confirmed.Model.ProviderID + "/" + confirmed.Model.ID
			}
		}
	}
	eventCtx, cancel := context.WithCancel(context.Background())
	events, publish, relayDone := nativeEvents(eventCtx)
	var usage *usageReader
	usageReady := make(chan struct{})
	watchDone := make(chan error, 1)
	watchCtx, stopWatch := context.WithCancel(eventCtx)
	ready := make(chan struct{})
	var once sync.Once
	// Hold the observation lock until the active snapshot and its initial event have been published.
	a.mu.Lock()
	a.contextWindows = contextWindows
	a.contextWindow = contextWindows[workerModel]
	go func() {
		watchDone <- n.WatchExecutions(watchCtx, func() { once.Do(func() { close(ready) }) }, func(e opencode.ExecutionEvent) {
			if e.SessionID != l.Subject.Value {
				return
			}
			select {
			case <-usageReady:
				a.observe(usage, publish, e)
			case <-watchCtx.Done():
			}
		})
	}()
	timer := time.NewTimer(eventOpenTimeout)
	select {
	case <-ready:
		timer.Stop()
	case watchErr := <-watchDone:
		timer.Stop()
		a.mu.Unlock()
		stopWatch()
		cancel()
		<-relayDone
		if watchErr != nil {
			// What ended the stream tells whether the app's process did.
			return nil, fmt.Errorf("%w: %w", errEventOpen, watchErr)
		}
		return nil, errEventOpen
	case <-timer.C:
		a.mu.Unlock()
		stopWatch()
		cancel()
		<-watchDone
		<-relayDone
		return nil, errEventOpen
	case <-ctx.Done():
		timer.Stop()
		a.mu.Unlock()
		stopWatch()
		cancel()
		<-watchDone
		<-relayDone
		return nil, ctx.Err()
	}
	active, err := n.SessionActive(ctx, l.Subject.Value)
	var page opencode.MessagePage
	if err == nil {
		page, err = n.Messages(ctx, l.Subject.Value, "", 1)
	}
	if err != nil {
		a.mu.Unlock()
		stopWatch()
		cancel()
		<-watchDone
		<-relayDone
		return nil, err
	}
	a.busy = active
	kind := adapter.Idle
	if active {
		kind = adapter.Busy
	}
	publish(adapter.Event{Kind: kind})
	if len(page.Records) > 0 {
		if usage := openCodeMessageContext(page.Records[0], a.contextWindow); usage != nil {
			publish(adapter.Event{Kind: adapter.Context, Context: usage})
		}
	}
	usageCtx, stopUsage := context.WithCancel(eventCtx)
	usage = startUsage(usageCtx.Done(), n.ReadUsage, publish, l.UsageFailure)
	close(usageReady)
	a.mu.Unlock()
	a.native, a.subject, a.events, a.cancel, a.relayDone = n, l.Subject, events, cancel, relayDone
	l.ReportOwnedProcess(n)
	done := make(chan struct{})
	a.observerDone = done
	go func() {
		defer close(done)
		defer usage.Wait()
		defer stopUsage()
		defer stopWatch()
		select {
		case <-eventCtx.Done():
			stopWatch()
			<-watchDone
		case <-n.Done():
			stopUsage()
			stopWatch()
			<-watchDone
			publish(adapter.Event{Kind: adapter.Exited, Err: exitOf(n)})
		case e := <-watchDone:
			if eventCtx.Err() == nil {
				// A stream that fails because the app's process is ending is the
				// exit, not an app error: it follows within the drain bound.
				if adapter.ProcessEnded(n, n.Done()) {
					publish(adapter.Event{Kind: adapter.Exited, Err: exitOf(n)})
				} else {
					if e == nil {
						e = errors.New("OpenCode event stream ended")
					}
					publish(adapter.Event{Kind: adapter.Error, Err: e})
				}
			}
		}
	}()
	failed = false
	return events, nil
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
func (a *Adapter) Attach(_ context.Context, l adapter.Launch) (<-chan adapter.Event, error) {
	if a.running() && a.subject == l.Subject {
		return a.events, nil
	}
	return nil, errors.New("OpenCode is not running.")
}
func (a *Adapter) Land(ctx context.Context, requestID, prompt string) error {
	if !a.running() {
		return errors.New("OpenCode is not running.")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.busy {
		return errors.New("OpenCode is busy.")
	}
	message, err := a.native.PromptMessage(ctx, a.subject.Value, prompt)
	if err != nil {
		return err
	}
	// The lock is held until here, so an early delivered event waits for it.
	if a.landings == nil {
		a.landings = map[string]string{}
	}
	a.landings[message] = requestID
	a.busy = true
	return nil
}
func (a *Adapter) Stop(ctx context.Context, _ adapter.Subject) error {
	if a.native == nil {
		return nil
	}
	a.cancel()
	err := a.native.Close(ctx)
	<-a.observerDone
	<-a.relayDone
	a.native = nil
	a.events = nil
	a.mu.Lock()
	a.busy = false
	a.landings = nil
	a.executing, a.executionAsk, a.accepted, a.pendingAsks, a.aheadAsks = false, "", false, nil, nil
	a.executionFrames = turnTrace{}
	a.mu.Unlock()
	return err
}
func (a *Adapter) AbortTurn(ctx context.Context, s adapter.Subject) error {
	if !a.running() {
		return errors.New("OpenCode is not running.")
	}
	ok, err := a.native.Interrupt(ctx, s.Value)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("The worker has no task running.")
	}
	return nil
}
func (a *Adapter) Compact(ctx context.Context, s adapter.Subject) error {
	if !a.running() {
		return errors.New("OpenCode is not running.")
	}
	return a.native.Compact(ctx, s.Value)
}
func (a *Adapter) SetModel(ctx context.Context, s adapter.Subject, m string, e adapter.Effort) error {
	if !a.running() {
		return errors.New("OpenCode is not running.")
	}
	confirmed, err := a.native.SwitchModel(ctx, s.Value, modelRef(m, e))
	if err == nil {
		a.selectContextModel(confirmed.Model)
	}
	return err
}
func (a *Adapter) ReadModel(ctx context.Context, s adapter.Subject) (string, adapter.Effort, error) {
	if !a.running() {
		return "", nil, errors.New("OpenCode is not running.")
	}
	v, err := a.native.GetSession(ctx, s.Value)
	if err != nil {
		return "", nil, err
	}
	a.selectContextModel(v.Model)
	if v.Model == nil {
		return "", nil, nil
	}
	var e adapter.Effort
	if v.Model.Variant != "" {
		effort := v.Model.Variant
		e = &effort
	}
	return v.Model.ProviderID + "/" + v.Model.ID, e, nil
}
func (a *Adapter) DeleteSession(ctx context.Context, s adapter.Subject) error {
	n := a.native
	if !a.running() {
		var err error
		n, err = a.launch(ctx, a.Project, "")
		if err != nil {
			return err
		}
		defer nativeprocess.WaitForCleanup(ctx, func() { _ = n.Close(ctx) })
	}
	return n.DeleteSession(ctx, s.Value)
}
func (a *Adapter) ArchiveSession(context.Context, adapter.Subject) error {
	return adapter.ErrUnsupported
}
func (a *Adapter) Classify(err error) adapter.Class {
	var script *adapter.ScriptProgramError
	if errors.As(err, &script) {
		return adapter.SetupRequired
	}
	if errors.Is(err, errSignIn) {
		return adapter.AuthRequired
	}
	var refused *adapter.ModelRefusedError
	if errors.As(err, &refused) {
		return adapter.ModelRefused
	}
	if errors.Is(err, opencode.ErrSessionNotFound) || errors.Is(err, errConversationUnavailable) {
		return adapter.ConversationUnavailable
	}
	return adapter.Recoverable
}

// modelAccepted reports whether an event-stream frame shows the model call
// was accepted: a part carrying the model's output, or a step that ended.
// session.inbox.delivered and session.step.started don't.
func modelAccepted(raw json.RawMessage) bool {
	var frame struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(raw, &frame) != nil {
		return false
	}
	return strings.HasPrefix(frame.Type, "session.text.") || strings.HasPrefix(frame.Type, "session.reasoning.") ||
		strings.HasPrefix(frame.Type, "session.tool.") || frame.Type == "session.step.ended"
}

// takePending reports the landings the execution answers as taken. a.mu is held.
func (a *Adapter) takePending(publish func(adapter.Event)) {
	a.accepted = true
	for _, id := range a.pendingAsks {
		publish(adapter.Event{Kind: adapter.Taken, RequestID: id})
	}
	a.pendingAsks = nil
}

// dropPending ends the landings the failed execution never took. a.mu is held.
func (a *Adapter) dropPending(publish func(adapter.Event)) {
	for _, id := range a.pendingAsks {
		publish(adapter.Event{Kind: adapter.Dropped, RequestID: id})
	}
	a.pendingAsks = nil
}

// observe turns one event of the session into the adapter's events.
func (a *Adapter) observe(usageReader *usageReader, publish func(adapter.Event), e opencode.ExecutionEvent) {
	a.mu.Lock()
	a.activity.App = "opencode"
	if text, ok := a.activity.Observe(e.Raw); ok {
		publish(adapter.Event{Kind: adapter.Activity, Activity: &text})
	}
	if usage := openCodeStepContext(e.Raw, a.contextWindow); usage != nil {
		publish(adapter.Event{Kind: adapter.Context, Context: usage})
	}
	if e.Kind == opencode.EventStarted {
		a.executing, a.executionFrames, a.accepted = true, turnTrace{}, false
		a.pendingAsks, a.aheadAsks = a.aheadAsks, nil
		a.executionAsk = ""
		if len(a.pendingAsks) > 0 {
			a.executionAsk = a.pendingAsks[0]
		}
	}
	if a.executing && e.Raw != nil {
		a.executionFrames.add(e.Raw)
		if !a.accepted && modelAccepted(e.Raw) {
			a.takePending(publish)
		}
	}
	var kind adapter.EventKind
	switch e.Kind {
	case opencode.EventDelivered:
		if id, ok := a.landings[e.InboxID]; ok {
			delete(a.landings, e.InboxID)
			// Delivery isn't acceptance: the mail is reported taken when the
			// model call is, and waits for its own turn when another
			// turn is running.
			switch {
			case !a.executing:
				a.aheadAsks = append(a.aheadAsks, id)
			case a.executionAsk == "":
				a.executionAsk = id
				if a.accepted {
					publish(adapter.Event{Kind: adapter.Taken, RequestID: id})
				} else {
					a.pendingAsks = append(a.pendingAsks, id)
				}
			default:
				a.aheadAsks = append(a.aheadAsks, id)
			}
		}
		a.mu.Unlock()
		return
	case opencode.EventStarted:
		kind = adapter.Busy
	case opencode.EventFailed, opencode.EventSucceeded, opencode.EventInterrupted:
		kind = adapter.Idle
	default:
		a.mu.Unlock()
		return
	}
	if kind == adapter.Busy {
		a.busy = true
		publish(adapter.Event{Kind: kind})
		a.mu.Unlock()
		return
	}
	request, frames := a.executionAsk, a.executionFrames.take()
	if e.Kind == opencode.EventFailed {
		// A turn that fails before the model call was accepted never took its mail.
		a.dropPending(publish)
	} else {
		// A successful end, or a Stop, counts the mail as delivered.
		a.takePending(publish)
	}
	a.executing, a.executionAsk, a.accepted, a.pendingAsks = false, "", false, nil
	if e.Kind != opencode.EventFailed || !limitFailure(e.ErrorType) {
		usageReader.Trigger()
		a.busy = false
		ended := adapter.Event{Kind: kind}
		if e.Kind == opencode.EventFailed {
			ended.Failed = true
			ended.Err = errors.New(e.Error)
			if e.Error == "" {
				ended.Err = errors.New("no error text")
			}
		}
		publish(ended)
		a.mu.Unlock()
		return
	}
	// The account read waits on the network, so it runs without the lock; the
	// worker stays busy meanwhile and takes no landing.
	a.mu.Unlock()
	event := adapter.Event{Kind: adapter.Limited, RequestID: request, RawFrames: frames}
	// A 402 is a refused model, not a usage limit : no read needed.
	if e.ErrorType == "provider.quota" && e.ErrorStatus == 402 {
		usageReader.Trigger()
		a.refuseModel(publish, request, frames, e.ErrorMessage)
		return
	}
	if e.ErrorType == "provider.rate-limit" {
		usageReader.Trigger()
		if e.RetryAfterMs > 0 {
			event.ResetAt = e.At.Add(time.Duration(e.RetryAfterMs) * time.Millisecond)
		}
	} else {
		usage, err := usageReader.afterRefusal()
		if err != nil && usageReader.failure == nil {
			event.TraceNote = "the account usage read failed: " + err.Error()
		}
		limited := false
		for _, meter := range usage.Go {
			if meter.Limited {
				limited = true
				if meter.ResetsAt.After(event.ResetAt) {
					event.ResetAt = meter.ResetsAt
				}
			}
		}
		// A successful read with no limited meter means the account isn't at
		// a limit, so the quota refusal is about the model.
		if err == nil && !limited && e.ErrorType == "provider.quota" {
			a.refuseModel(publish, request, frames, e.ErrorMessage)
			return
		}
	}
	a.mu.Lock()
	a.busy = false
	publish(event)
	a.mu.Unlock()
}

// refuseModel ends the turn as the app's refusal of the model : an Error
// whose Classify is ModelRefused, with the raw frames for the host log.
func (a *Adapter) refuseModel(publish func(adapter.Event), request string, frames []json.RawMessage, message string) {
	a.mu.Lock()
	a.busy = false
	publish(adapter.Event{Kind: adapter.Error, RequestID: request, RawFrames: frames, Err: &adapter.ModelRefusedError{Message: message}})
	a.mu.Unlock()
}

// limitFailure reports whether an execution failure type is the account's
// allowance or a provider still refusing after OpenCode's own retries.
func limitFailure(errorType string) bool {
	return errorType == "provider.free-limit" || errorType == "provider.quota" || errorType == "provider.rate-limit"
}

// maximumTurnTrace bounds the frames kept for one execution :
// the oldest are dropped first.
const maximumTurnTrace = 256 << 10

// turnTrace keeps the event-stream frames of the execution in progress.
type turnTrace struct {
	frames []json.RawMessage
	size   int
}

func (t *turnTrace) add(frame json.RawMessage) {
	t.frames = append(t.frames, frame)
	t.size += len(frame)
	for t.size > maximumTurnTrace && len(t.frames) > 0 {
		t.size -= len(t.frames[0])
		t.frames = t.frames[1:]
	}
}
func (t *turnTrace) take() []json.RawMessage {
	out := t.frames
	t.frames, t.size = nil, 0
	return out
}

// providerWaitBound and providerWaitInterval bound the wait for a provider
// that a settled catalog lacks: OpenCode builds its catalog in
// stages, and a partial stage can repeat itself, so two equal reads don't show
// the catalog is complete. Both are internal; both are variables only
// so a test can shorten it.
var providerWaitBound = 5 * time.Second

var providerWaitInterval = 250 * time.Millisecond

func offersProvider(models []opencode.ModelOption, provider string) bool {
	for _, m := range models {
		if p, _, _ := strings.Cut(m.Model, "/"); p == provider {
			return true
		}
	}
	return false
}

// listModelsForProvider answers the settled catalog. When it has no model of
// provider while a stored sign-in is active, it reads the catalog again every
// providerWaitInterval until a read includes the provider (that read is the
// answer) or providerWaitBound after the first read, within ctx's deadline.
// At the bound the settled catalog stands, and the caller fails as before.
func listModelsForProvider(ctx context.Context, n Native, provider string) ([]opencode.ModelOption, error) {
	first := time.Now()
	models, err := n.ListModels(ctx)
	if err != nil || provider == "" || offersProvider(models, provider) {
		return models, err
	}
	if active, credentialErr := n.HasActiveCredential(ctx); credentialErr != nil || !active {
		return models, nil
	}
	bound := first.Add(providerWaitBound)
	if deadline, ok := ctx.Deadline(); ok && deadline.Before(bound) {
		bound = deadline
	}
	for {
		wait := min(providerWaitInterval, time.Until(bound))
		if wait <= 0 {
			return models, nil
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return models, nil
		case <-timer.C:
		}
		read, readErr := n.ReadModels(ctx)
		if readErr != nil {
			return models, nil
		}
		if offersProvider(read, provider) {
			return read, nil
		}
	}
}
