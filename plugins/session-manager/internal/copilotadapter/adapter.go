package copilotadapter

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/acp"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/conversation"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/usagepoll"
)

type Native interface {
	Commands(string) []adapter.AppCommand
	Initialize(context.Context) (acp.Capabilities, error)
	NewSession(context.Context, string, []acp.MCPServer) (acp.Session, error)
	LoadSession(context.Context, string, string, []acp.MCPServer) (acp.Session, error)
	ListSessionPage(context.Context, string, *string) (acp.SessionPage, error)
	Prompt(context.Context, string, string) (acp.PromptResult, error)
	StartPrompt(context.Context, string, string, acp.PromptOptions) (*acp.PromptTask, error)
	Cancel(context.Context, string) (acp.PromptResult, error)
	Close(context.Context) error
	Done() <-chan struct{}
}
type Launcher func(context.Context, acp.LaunchOptions) (Native, error)
type Adapter struct {
	Executable, Project string
	// MaxCandidates is the current max_candidates setting; 0 means the default.
	MaxCandidates           int
	Launch                  Launcher
	mu                      sync.Mutex
	native                  Native
	child                   *toolChild
	subject                 adapter.Subject
	busy                    bool
	events                  <-chan adapter.Event
	publish                 func(adapter.Event)
	cancel                  context.CancelFunc
	observerDone, relayDone <-chan struct{}
	turns                   sync.WaitGroup
	readingLog              atomic.Bool
	quota                   *usagepoll.Poller
}

var _ adapter.Adapter = (*Adapter)(nil)

func (a *Adapter) ID() string { return acp.AdapterID }

func (a *Adapter) AppVersion(ctx context.Context) string {
	binary := a.Executable
	if binary == "" {
		binary = "copilot"
	}
	return adapter.ReadAppVersion(ctx, binary, a.Project)
}

func (a *Adapter) launch(ctx context.Context, folder string, observers ...func(json.RawMessage)) (Native, error) {
	return a.launchWith(ctx, folder, nil, observers...)
}

// launchWith starts Copilot with extra arguments after the managed ones.
func (a *Adapter) launchWith(ctx context.Context, folder string, extra []string, observers ...func(json.RawMessage)) (Native, error) {
	binary := a.Executable
	if binary == "" {
		binary = "copilot"
	}
	if !strings.Contains(binary, "/") {
		var err error
		binary, err = exec.LookPath(binary)
		if err != nil {
			return nil, err
		}
	}
	o := acp.LaunchOptions{Executable: binary, Args: []string{"--acp", "--allow-all", "--no-custom-instructions", "--no-auto-update", "--no-color"}, Directory: folder, Environment: os.Environ()}
	o.Args = append(o.Args, extra...)
	if len(observers) > 0 {
		o.Update = observers[0]
	}
	if a.Launch != nil {
		return a.Launch(ctx, o)
	}
	return acp.Launch(ctx, o)
}
func (a *Adapter) Static() adapter.Capabilities {
	return adapter.Capabilities{RemoveOptions: []string{"keep", "delete"}, AbortTurn: true}
}
func (a *Adapter) Capabilities(ctx context.Context) (adapter.Capabilities, error) {
	n, err := a.launch(ctx, a.Project)
	if err != nil {
		return adapter.Capabilities{}, err
	}
	defer n.Close(context.Background())
	if _, err = n.Initialize(ctx); err != nil {
		return adapter.Capabilities{}, err
	}
	candidates, err := a.candidates(ctx, n)
	if err != nil {
		return adapter.Capabilities{}, err
	}
	c := a.Static()
	model := "auto"
	c.DefaultModel = &model
	c.Models = []adapter.ModelChoice{{Model: model, Efforts: []string{}}}
	c.Candidates = candidates
	return c, nil
}
func (a *Adapter) candidates(ctx context.Context, n Native) ([]adapter.Candidate, error) {
	out := []adapter.Candidate{}
	var cursor *string
	previous := ""
	havePrevious := false
	scanned := 0
	limit := adapter.CandidateLimit(a.MaxCandidates)
	for scanned < limit {
		page, err := n.ListSessionPage(ctx, a.Project, cursor)
		if err != nil {
			return nil, err
		}
		first := ""
		if len(page.Sessions) > 0 {
			first = page.Sessions[0].ID
		}
		if havePrevious && first == previous {
			break
		}
		previous = first
		havePrevious = true
		for _, s := range page.Sessions {
			if scanned == limit {
				break
			}
			scanned++
			out = append(out, adapter.Candidate{Conversation: s.ID, Title: s.Title, Folder: s.CWD})
		}
		if page.NextCursor == nil {
			break
		}
		cursor = page.NextCursor
	}
	return out, nil
}
func (a *Adapter) Candidates(ctx context.Context) ([]adapter.Candidate, error) {
	n, err := a.launch(ctx, a.Project)
	if err != nil {
		return nil, err
	}
	defer n.Close(context.Background())
	if _, err = n.Initialize(ctx); err != nil {
		return nil, err
	}
	return a.candidates(ctx, n)
}
func (a *Adapter) Create(ctx context.Context, folder string, _ map[string]json.RawMessage, model string, effort adapter.Effort) (adapter.Subject, error) {
	// The setup prompt runs before the manager owns the conversation; a
	// configured teamup server must not let it join the room.
	n, err := a.launchWith(ctx, folder, []string{"--disable-mcp-server", "teamup"})
	if err != nil {
		return adapter.Subject{}, err
	}
	defer n.Close(context.Background())
	if _, err = n.Initialize(ctx); err != nil {
		return adapter.Subject{}, err
	}
	s, err := n.NewSession(ctx, folder, nil)
	if err != nil {
		return adapter.Subject{}, err
	}
	// Without a catalog, auto leaves model selection to Copilot.
	nativeDefault := s.Models == nil && model == "auto"
	if !nativeDefault && !offersModel(s.Models, model) {
		text := fmt.Sprintf("Copilot doesn't offer the model %s.", model)
		return adapter.Subject{}, &adapter.UserActionError{Text: text, Err: errors.New(text)}
	}
	if effort != nil {
		return adapter.Subject{}, adapter.ErrUnsupported
	}
	turnCtx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	if _, err = n.Prompt(turnCtx, s.ID, "Teamup created this conversation. Reply with OK."); err != nil {
		return adapter.Subject{}, &adapter.UserActionError{Text: "Copilot didn't finish setting up the conversation.", Err: fmt.Errorf("Copilot didn't finish setting up the conversation.: %w", err)}
	}
	return adapter.Subject{Namespace: acp.SubjectNamespace, Value: s.ID}, nil
}

// offersModel reports whether Copilot's own list for the new session, the
// session/new result's models.availableModels, holds model by exact id.
func offersModel(models map[string]any, model string) bool {
	list, _ := models["availableModels"].([]any)
	for _, entry := range list {
		if m, ok := entry.(map[string]any); ok {
			if id, ok := m["modelId"].(string); ok && id == model {
				return true
			}
		}
	}
	return false
}
func (a *Adapter) Adopt(ctx context.Context, id string) (adapter.Subject, string, error) {
	cs, err := a.Candidates(ctx)
	if err != nil {
		return adapter.Subject{}, "", err
	}
	for _, c := range cs {
		if c.Conversation == id {
			return adapter.Subject{Namespace: acp.SubjectNamespace, Value: id}, c.Folder, nil
		}
	}
	text := fmt.Sprintf("The conversation %s can't be opened.", id)
	return adapter.Subject{}, "", &adapter.UserActionError{Text: text, Err: errors.New(text)}
}
func (a *Adapter) Start(ctx context.Context, l adapter.Launch) (_ <-chan adapter.Event, startErr error) {
	if err := adapter.CheckAppProgram("Copilot", a.Executable, "copilot"); err != nil {
		return nil, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.runningLocked() {
		return nil, errors.New("Copilot is already running.")
	}
	tokenBytes := make([]byte, 32)
	if _, err := rand.Read(tokenBytes); err != nil {
		return nil, err
	}
	token := hex.EncodeToString(tokenBytes)
	program, err := adapter.ManagedConnectorProgram(a.Project)
	if err != nil {
		return nil, err
	}
	child, url, err := a.startTools(ctx, l, token, program)
	if err != nil {
		return nil, &adapter.UserActionError{Text: "Teamup's tools for Copilot didn't start.", Err: fmt.Errorf("Teamup's tools for Copilot didn't start.: %w", err)}
	}
	eventCtx, cancel := context.WithCancel(context.Background())
	events, publish, relayDone := nativeEvents(eventCtx)
	ready := false
	defer func() {
		if !ready {
			cancel()
			<-relayDone
		}
	}()
	n, err := a.launch(ctx, l.Folder, func(raw json.RawMessage) {
		var frame struct {
			SessionID string `json:"sessionId"`
		}
		_ = json.Unmarshal(raw, &frame)
		if frame.SessionID == l.Subject.Value {
			if text, ok := conversation.CopilotActivity(raw); ok {
				publish(adapter.Event{Kind: adapter.Activity, Activity: &text})
			}
		}
		if usage := copilotContext(raw, l.Subject.Value); usage != nil {
			publish(adapter.Event{Kind: adapter.Context, Context: usage})
		}
	})
	if err != nil {
		child.stop()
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
			child.stop()
		}
	}()
	if _, err = n.Initialize(ctx); err != nil {
		return nil, err
	}
	entry := acp.MCPServer{Type: "http", Name: "teamup", URL: url, Headers: []acp.HTTPHeader{{Name: "Authorization", Value: "Bearer " + token}}}
	if _, err = n.LoadSession(ctx, l.Folder, l.Subject.Value, []acp.MCPServer{entry}); err != nil {
		return nil, err
	}
	done := make(chan struct{})
	a.native, a.child, a.subject, a.busy = n, child, l.Subject, false
	l.ReportOwnedProcess(n)
	a.events, a.publish, a.cancel, a.observerDone, a.relayDone = events, publish, cancel, done, relayDone
	publish(adapter.Event{Kind: adapter.Idle})
	quotaCtx, stopQuota := context.WithCancel(eventCtx)
	binary := a.Executable
	if binary == "" {
		binary = "copilot"
	}
	a.quota = startQuota(quotaCtx.Done(), func(ctx context.Context) ([]adapter.LimitWindow, error) {
		return readQuota(ctx, binary, a.Project)
	}, publish, l.UsageFailure)
	quota := a.quota
	go func() {
		defer close(done)
		defer quota.Wait()
		defer stopQuota()
		var exit error
		select {
		case <-eventCtx.Done():
			return
		case <-n.Done():
		case <-child.done:
		}
		stopQuota()
		exit = whoEnded(n, child)
		_ = n.Close(context.Background())
		if eventCtx.Err() == nil {
			publish(adapter.Event{Kind: adapter.Exited, Err: exit})
		}
	}()
	failed = false
	ready = true
	return events, nil
}
func (a *Adapter) runningLocked() bool {
	if a.native == nil {
		return false
	}
	select {
	case <-a.native.Done():
		return false
	default:
	}
	if a.child != nil {
		select {
		case <-a.child.done:
			return false
		default:
		}
	}
	return true
}
func (a *Adapter) Attach(_ context.Context, l adapter.Launch) (<-chan adapter.Event, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.runningLocked() && a.subject == l.Subject {
		return a.events, nil
	}
	return nil, errors.New("Copilot is not running.")
}
func (a *Adapter) Land(ctx context.Context, requestID, prompt string) error {
	_, err := a.land(ctx, requestID, prompt, false)
	return err
}

func (a *Adapter) land(ctx context.Context, requestID, prompt string, capture bool) (adapter.ConversationWait, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.runningLocked() {
		return nil, errors.New("Copilot is not running.")
	}
	if a.busy {
		return nil, errors.New("Copilot is busy.")
	}
	var mark sessionLog
	if !a.readingLog.Load() {
		mark = markLog(a.subject.Value)
	}
	task, err := a.native.StartPrompt(ctx, a.subject.Value, prompt, acp.PromptOptions{CaptureReply: capture})
	if err != nil {
		return nil, err
	}
	a.busy = true
	a.publish(adapter.Event{Kind: adapter.Busy})
	var ready chan struct{}
	var wait adapter.ConversationWait
	if capture {
		ready = make(chan struct{})
		wait = task.LocalReply(ready)
	}
	a.turns.Add(1)
	publish := a.publish
	n := a.native
	quota := a.quota
	go func() {
		defer a.turns.Done()
		if ready != nil {
			defer close(ready)
		}
		go func() {
			select {
			case <-task.Started():
				publish(adapter.Event{Kind: adapter.Taken, RequestID: requestID})
			case <-task.Retired():
			case <-n.Done():
			}
		}()
		result, err := task.Wait(context.Background())
		if err == nil && result.StopReason != "" {
			// A turn Copilot answered, with any stop reason, was taken in
			// even if no update preceded its end; the actor ignores a repeat.
			publish(adapter.Event{Kind: adapter.Taken, RequestID: requestID})
		}
		// Idle means the next Land is admitted: wait until the controller retires the task (an outgoing cancel may still be
		// in flight) or has stopped.
		select {
		case <-task.Retired():
		case <-n.Done():
		}
		quota.Trigger()
		var ended adapter.Event
		if err == nil {
			if capture {
				ended = a.judgeDirectTurn(ctx, requestID, func() adapter.Event {
					return mark.judge(requestID)
				})
			} else {
				time.Sleep(logSettle)
				ended = mark.judge(requestID)
			}
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		a.busy = false
		if err != nil {
			publish(adapter.Event{Kind: adapter.Error, Err: err})
		} else {
			publish(ended)
		}
	}()
	return wait, nil
}
func (a *Adapter) AbortTurn(ctx context.Context, _ adapter.Subject) error {
	a.mu.Lock()
	if !a.runningLocked() {
		a.mu.Unlock()
		return errors.New("Copilot is not running.")
	}
	n, id := a.native, a.subject.Value
	a.mu.Unlock()
	_, err := n.Cancel(ctx, id)
	if e, ok := acp.AsControllerError(err); ok && e.Message == "no active prompt task" {
		return errors.New("The worker has no task running.")
	}
	return err
}
func (a *Adapter) Stop(ctx context.Context, _ adapter.Subject) error {
	a.mu.Lock()
	n, child, cancel, done, relay := a.native, a.child, a.cancel, a.observerDone, a.relayDone
	if n == nil {
		a.mu.Unlock()
		return nil
	}
	a.mu.Unlock()
	cancel()
	err := n.Close(ctx)
	child.stop()
	<-done
	a.turns.Wait()
	<-relay
	a.mu.Lock()
	a.native = nil
	a.child = nil
	a.events = nil
	a.busy = false
	a.mu.Unlock()
	return err
}
func (*Adapter) Compact(context.Context, adapter.Subject) error { return adapter.ErrUnsupported }
func (*Adapter) SetModel(context.Context, adapter.Subject, string, adapter.Effort) error {
	return adapter.ErrUnsupported
}
func (*Adapter) ArchiveSession(context.Context, adapter.Subject) error { return adapter.ErrUnsupported }
func (*Adapter) ReadModel(context.Context, adapter.Subject) (string, adapter.Effort, error) {
	return "auto", nil, nil
}
func (*Adapter) Classify(err error) adapter.Class {
	var script *adapter.ScriptProgramError
	if errors.As(err, &script) {
		return adapter.SetupRequired
	}
	e, ok := acp.AsControllerError(err)
	if ok && e.Kind == acp.ErrorRemote {
		if e.Code == -32002 && strings.HasPrefix(e.Message, "Resource not found") {
			return adapter.ConversationUnavailable
		}
		if e.Code == -32000 && e.Message == "Authentication required" {
			return adapter.AuthRequired
		}
	}
	return adapter.Recoverable
}

type toolChild struct {
	cmd  *toolsCommand
	done chan struct{}
	once sync.Once
	// waitErr is Wait's result and endedAt the moment Wait returned; both are
	// set before done is closed.
	waitErr error
	endedAt time.Time
}

// exit is the Exited event's error when Teamup's tools for Copilot ended
// before Copilot did. Their standard error already goes to the host's log.
func (c *toolChild) exit() error {
	status := "exit status 0"
	if c.waitErr != nil {
		status = c.waitErr.Error()
	}
	return &adapter.AppExitError{Status: "Teamup's tools for Copilot ended: " + status}
}

// whoEnded reports the exit of whichever process ended first, once at least
// one of them has.
func whoEnded(n Native, child *toolChild) error {
	appDone, toolsDone := closed(n.Done()), closed(child.done)
	switch {
	case appDone && toolsDone:
		// Both ended: the recorded order says which came first.
		if endedFirst(n, child) {
			return exitOf(n)
		}
		return child.exit()
	case appDone:
		child.stop()
		return exitOf(n)
	case endedFirst(n, child):
		// Copilot's own process ended before the tools did; its done
		// follows the drain of its output, a moment behind.
		timer := time.NewTimer(adapter.ExitSettleBound)
		select {
		case <-n.Done():
		case <-timer.C:
		}
		timer.Stop()
		return exitOf(n)
	default:
		return child.exit()
	}
}

func closed(c <-chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

// endedFirst reports whether Copilot's own process ended no later than the
// tools did.
func endedFirst(n Native, child *toolChild) bool {
	e, ok := n.(interface{ EndedAt() (time.Time, bool) })
	if !ok {
		return false
	}
	at, ok := e.EndedAt()
	return ok && !at.After(child.endedAt)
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

func (a *Adapter) startTools(ctx context.Context, l adapter.Launch, token, program string) (*toolChild, string, error) {
	cmd := newToolsCommand(program, "connector", "copilot", "mcp", "--managed", "--project", a.Project)
	cmd.Dir = a.Project
	cmd.Stderr = os.Stderr
	for _, v := range os.Environ() {
		k, _, _ := strings.Cut(v, "=")
		if !strings.HasPrefix(k, "TEAMUP_MANAGED_") {
			cmd.Env = append(cmd.Env, v)
		}
	}
	for _, v := range l.Env {
		k, _, _ := strings.Cut(v, "=")
		switch k {
		case "TEAMUP_MANAGED_LINK", "TEAMUP_MANAGED_MEMBER", "TEAMUP_MANAGED_NONCE", "TEAMUP_MANAGED_SUBJECT":
			cmd.Env = append(cmd.Env, v)
		}
	}
	cmd.Env = append(cmd.Env, "TEAMUP_MANAGED_HTTP_TOKEN="+token)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, "", err
	}
	if err = cmd.Start(); err != nil {
		return nil, "", err
	}
	c := &toolChild{cmd: cmd, done: make(chan struct{})}
	go func() { c.waitErr = cmd.Wait(); c.endedAt = time.Now(); close(c.done) }()
	type result struct {
		url string
		err error
	}
	ready := make(chan result, 1)
	go func() {
		reader := bufio.NewReader(io.LimitReader(stdout, 4096))
		line, err := reader.ReadBytes('\n')
		var v struct {
			URL string `json:"url"`
		}
		if err == nil {
			err = json.Unmarshal(line, &v)
		}
		if err == nil && !validToolURL(v.URL) {
			err = errors.New("invalid Copilot tool URL")
		}
		ready <- result{v.URL, err}
	}()
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	select {
	case r := <-ready:
		if r.err == nil {
			return c, r.url, nil
		}
		c.stop()
		return nil, "", r.err
	case <-timer.C:
		c.stop()
		return nil, "", errors.New("tool URL timeout")
	case <-ctx.Done():
		c.stop()
		return nil, "", ctx.Err()
	}
}
func validToolURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.User != nil || u.Path != "/mcp" || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	host, port, err := net.SplitHostPort(u.Host)
	p, e := strconv.Atoi(port)
	return err == nil && e == nil && host == "127.0.0.1" && p > 0 && p <= 65535
}
