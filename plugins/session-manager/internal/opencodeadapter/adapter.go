// Package opencodeadapter implements the managed-worker seam with one owned OpenCode server per launch.
package opencodeadapter

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/opencode"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

var errSignIn = errors.New("OpenCode sign-in is required.")
var errQuotaExhausted = errors.New("OpenCode quota is used up. Start again after it resets.")
var errConversationUnavailable = errors.New("The conversation can't be opened. Clear it to start a new one, or remove the worker.")
var eventOpenTimeout = 10 * time.Second
var errEventOpen = errors.New("OpenCode's event stream didn't open.")

type Native interface {
	CreateSession(context.Context, opencode.CreateOptions) (opencode.Session, error)
	GetSession(context.Context, string) (opencode.Session, error)
	ListModels(context.Context) ([]opencode.ModelOption, error)
	HasActiveCredential(context.Context) (bool, error)
	ListSessions(context.Context, *string) (opencode.SessionListPage, error)
	SessionActive(context.Context, string) (bool, error)
	SwitchModel(context.Context, string, opencode.ModelRef) (opencode.Session, error)
	PromptMessage(context.Context, string, string) (string, error)
	Compact(context.Context, string) error
	Interrupt(context.Context, string) (bool, error)
	DeleteSession(context.Context, string) error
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
	// landings maps an inbox message ID to the landing's request ID until a
	// turn takes it (guarded by mu).
	landings map[string]string
}

var _ adapter.Adapter = (*Adapter)(nil)

func (a *Adapter) ID() string { return opencode.AdapterID }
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
	o := opencode.LaunchOptions{Executable: binary, Directory: folder, Environment: env}
	if a.Launch != nil {
		return a.Launch(ctx, o)
	}
	return opencode.Launch(ctx, o)
}

// Struct field order fixes the launch config bytes, including the managed environment order.
func (a *Adapter) launchConfig(l adapter.Launch) string {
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
	c.MCP.Teamup = server{"local", []string{filepath.Join(a.Project, ".teamup/programs/core/teamup-core"), "connector", "opencode", "mcp", "--managed", "--project", a.Project}, a.Project, environment{values["TEAMUP_MANAGED_LINK"], values["TEAMUP_MANAGED_MEMBER"], values["TEAMUP_MANAGED_NONCE"], values["TEAMUP_MANAGED_SUBJECT"]}, false}
	b, _ := json.Marshal(c)
	return string(b)
}
func (a *Adapter) Static() adapter.Capabilities {
	return adapter.Capabilities{RemoveOptions: []string{"keep", "delete"}, Compact: true, AbortTurn: true, ChangeModel: true}
}
func (a *Adapter) Capabilities(ctx context.Context) (adapter.Capabilities, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	n, err := a.launch(ctx, a.Project, "")
	if err != nil {
		return adapter.Capabilities{}, err
	}
	defer n.Close(context.Background())
	models, err := n.ListModels(ctx)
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
func (a *Adapter) Start(ctx context.Context, l adapter.Launch) (<-chan adapter.Event, error) {
	if a.running() {
		return nil, errors.New("OpenCode is already running.")
	}
	n, err := a.launch(ctx, l.Folder, a.launchConfig(l))
	if err != nil {
		return nil, err
	}
	failed := true
	defer func() {
		if failed {
			_ = n.Close(context.Background())
		}
	}()
	session, err := n.GetSession(ctx, l.Subject.Value)
	if err != nil {
		return nil, err
	}
	provider, _, _ := strings.Cut(l.Model, "/")
	if l.Model == "" && session.Model != nil {
		provider = session.Model.ProviderID
	}
	if provider != "" {
		models, e := n.ListModels(ctx)
		if e != nil {
			return nil, e
		}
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
			if _, err = n.SwitchModel(ctx, l.Subject.Value, wanted); err != nil {
				return nil, err
			}
		}
	}
	eventCtx, cancel := context.WithCancel(context.Background())
	events, publish, relayDone := nativeEvents(eventCtx)
	watchDone := make(chan error, 1)
	watchCtx, stopWatch := context.WithCancel(eventCtx)
	ready := make(chan struct{})
	var once sync.Once
	// Hold the observation lock until the active snapshot and its initial event have been published.
	a.mu.Lock()
	go func() {
		watchDone <- n.WatchExecutions(watchCtx, func() { once.Do(func() { close(ready) }) }, func(e opencode.ExecutionEvent) {
			if e.SessionID != l.Subject.Value {
				return
			}
			var kind adapter.EventKind
			switch e.Kind {
			case opencode.EventDelivered:
				a.mu.Lock()
				if id, ok := a.landings[e.InboxID]; ok {
					delete(a.landings, e.InboxID)
					publish(adapter.Event{Kind: adapter.Taken, RequestID: id})
				}
				a.mu.Unlock()
				return
			case opencode.EventStarted:
				kind = adapter.Busy
			case opencode.EventFailed:
				kind = adapter.Idle
				if e.ErrorType == "provider.quota" {
					kind = adapter.Error
				}
			case opencode.EventSucceeded, opencode.EventInterrupted:
				kind = adapter.Idle
			default:
				return
			}
			a.mu.Lock()
			a.busy = kind == adapter.Busy
			event := adapter.Event{Kind: kind}
			if kind == adapter.Error {
				event.Err = errQuotaExhausted
			}
			publish(event)
			a.mu.Unlock()
		})
	}()
	timer := time.NewTimer(eventOpenTimeout)
	select {
	case <-ready:
		timer.Stop()
	case <-watchDone:
		timer.Stop()
		a.mu.Unlock()
		stopWatch()
		cancel()
		<-relayDone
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
	a.mu.Unlock()
	a.native, a.subject, a.events, a.cancel, a.relayDone = n, l.Subject, events, cancel, relayDone
	done := make(chan struct{})
	a.observerDone = done
	go func() {
		defer close(done)
		defer stopWatch()
		select {
		case <-eventCtx.Done():
			stopWatch()
			<-watchDone
		case <-n.Done():
			stopWatch()
			<-watchDone
			publish(adapter.Event{Kind: adapter.Exited})
		case e := <-watchDone:
			if eventCtx.Err() == nil {
				select {
				case <-n.Done():
					publish(adapter.Event{Kind: adapter.Exited})
				default:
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
	_, err := a.native.SwitchModel(ctx, s.Value, modelRef(m, e))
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
		defer n.Close(context.Background())
	}
	return n.DeleteSession(ctx, s.Value)
}
func (a *Adapter) ArchiveSession(context.Context, adapter.Subject) error {
	return adapter.ErrUnsupported
}
func (a *Adapter) Classify(err error) adapter.Class {
	if errors.Is(err, errQuotaExhausted) {
		return adapter.QuotaExhausted
	}
	if errors.Is(err, errSignIn) {
		return adapter.AuthRequired
	}
	if errors.Is(err, opencode.ErrSessionNotFound) || errors.Is(err, errConversationUnavailable) {
		return adapter.ConversationUnavailable
	}
	return adapter.Recoverable
}
