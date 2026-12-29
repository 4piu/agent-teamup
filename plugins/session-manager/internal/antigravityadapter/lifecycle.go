package antigravityadapter

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"sync"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/acp"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/conversation"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/usagepoll"
)

// frameGate holds the session/update frames of a launch until the load's
// answer says how many were the replayed transcript; later ones
// are live and go to handle, in order.
type frameGate struct {
	mu     sync.Mutex
	count  int
	known  bool
	held   []heldFrame
	handle func(json.RawMessage)
}

type heldFrame struct {
	ordinal int
	raw     json.RawMessage
}

func (g *frameGate) observe(raw json.RawMessage) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.count++
	if !g.known {
		g.held = append(g.held, heldFrame{g.count, raw})
		return
	}
	g.handle(raw)
}

// open ends the replay: the first replayed frames are dropped, the rest handled.
func (g *frameGate) open(replayed int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, f := range g.held {
		if f.ordinal > replayed {
			g.handle(f.raw)
		}
	}
	g.held, g.known = nil, true
}

// turnFrames keeps the live frames since the last landing, the oldest dropped
// first beyond maximumTurnTrace.
type turnFrames struct {
	mu     sync.Mutex
	frames []json.RawMessage
	size   int
}

func (t *turnFrames) reset() {
	t.mu.Lock()
	t.frames, t.size = nil, 0
	t.mu.Unlock()
}

func (t *turnFrames) add(frame json.RawMessage) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.frames = append(t.frames, frame)
	t.size += len(frame)
	for t.size > maximumTurnTrace && len(t.frames) > 0 {
		t.size -= len(t.frames[0])
		t.frames = t.frames[1:]
	}
}

func (t *turnFrames) snapshot() []json.RawMessage {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]json.RawMessage(nil), t.frames...)
}

func updateEnvelope(params json.RawMessage) json.RawMessage {
	out, _ := json.Marshal(struct {
		JSONRPC string          `json:"jsonrpc"`
		Method  string          `json:"method"`
		Params  json.RawMessage `json:"params"`
	}{"2.0", "session/update", params})
	return out
}

func errorEnvelope(code int64, message string) json.RawMessage {
	out, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "error": map[string]any{"code": code, "message": message}})
	return out
}

// contextUsage decodes context-window usage.
func contextUsage(raw json.RawMessage, session string) *adapter.ContextUsage {
	var frame struct {
		Session string `json:"sessionId"`
		Update  struct {
			Type string `json:"sessionUpdate"`
			Used *int64 `json:"used"`
			Size *int64 `json:"size"`
		} `json:"update"`
	}
	if json.Unmarshal(raw, &frame) != nil || frame.Session != session || frame.Update.Type != "usage_update" || frame.Update.Used == nil || *frame.Update.Used < 0 {
		return nil
	}
	size := frame.Update.Size
	if size != nil && *size <= 0 {
		size = nil
	}
	return &adapter.ContextUsage{UsedTokens: *frame.Update.Used, WindowTokens: size}
}

func (a *Adapter) stdioServer(l adapter.Launch, program string) acp.StdioMCPServer {
	server := acp.StdioMCPServer{
		Name:    "teamup",
		Command: program,
		Args:    []string{"connector", "antigravity", "mcp", "--managed", "--project", a.Project},
		Env:     []acp.EnvVar{},
	}
	for _, v := range l.Env {
		k, value, _ := strings.Cut(v, "=")
		switch k {
		case "TEAMUP_MANAGED_LINK", "TEAMUP_MANAGED_MEMBER", "TEAMUP_MANAGED_NONCE", "TEAMUP_MANAGED_SUBJECT":
			server.Env = append(server.Env, acp.EnvVar{Name: k, Value: value})
		}
	}
	return server
}

func stringAt(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

func offeredModes(modes map[string]any) []string {
	list, _ := modes["availableModes"].([]any)
	var ids []string
	for _, entry := range list {
		if m, ok := entry.(map[string]any); ok {
			ids = append(ids, stringAt(m, "id"))
		}
	}
	return ids
}

// Start launches and resumes a managed conversation.
func (a *Adapter) Start(ctx context.Context, l adapter.Launch) (_ <-chan adapter.Event, startErr error) {
	if err := adapter.CheckAppProgram("Antigravity", a.Executable, "agy"); err != nil {
		return nil, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.runningLocked() {
		return nil, errors.New("Antigravity is already running.")
	}
	program, err := adapter.ManagedConnectorProgram(a.Project)
	if err != nil {
		return nil, err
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
	frames := &turnFrames{}
	session := l.Subject.Value
	gate := &frameGate{handle: func(raw json.RawMessage) {
		var header struct {
			SessionID string `json:"sessionId"`
		}
		if json.Unmarshal(raw, &header) != nil || header.SessionID != session {
			return
		}
		frames.add(updateEnvelope(raw))
		if text, ok := conversation.CopilotActivity(raw); ok {
			publish(adapter.Event{Kind: adapter.Activity, Activity: &text})
		}
		if usage := contextUsage(raw, session); usage != nil {
			publish(adapter.Event{Kind: adapter.Context, Context: usage})
		}
	}}
	n, err := a.launch(ctx, l.Folder, gate.observe)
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
	if _, err = n.Initialize(ctx); err != nil {
		return nil, err
	}
	loaded, err := n.LoadSessionStdio(ctx, l.Folder, session, []acp.StdioMCPServer{a.stdioServer(l, program)})
	if err != nil {
		if a.Classify(err) == adapter.Recoverable {
			// A signed-out app answers a load with a recoverable error; the
			// models read tells.
			if _, modelsErr := a.readModels(ctx); modelsErr != nil && a.Classify(modelsErr) == adapter.AuthRequired {
				return nil, modelsErr
			}
		}
		return nil, err
	}
	model := stringAt(loaded.Models, "currentModelId")
	if l.Model != "" && l.Model != model {
		if err = n.SetModel(ctx, session, l.Model); err != nil {
			return nil, err
		}
		model = l.Model
	}
	if stringAt(loaded.Modes, "currentModeId") != "auto" {
		offered := false
		for _, id := range offeredModes(loaded.Modes) {
			offered = offered || id == "auto"
		}
		if !offered {
			return nil, userAction(textModeMissing)
		}
		if err = n.SetMode(ctx, session, "auto"); err != nil {
			return nil, err
		}
	}
	done := make(chan struct{})
	a.native, a.subject, a.model, a.busy, a.frames = n, l.Subject, model, false, frames
	l.ReportOwnedProcess(n)
	a.events, a.publish, a.cancel, a.observerDone, a.relayDone = events, publish, cancel, done, relayDone
	publish(adapter.Event{Kind: adapter.Idle})
	// Live frames that arrived before this point follow the Idle, in order.
	gate.open(loaded.Replayed)
	a.skipped = &skipLog{}
	skipped := a.skipped
	a.poller = usagepoll.Start(n.Done(), func(readCtx context.Context) bool {
		a.pollUsage(readCtx, publish, skipped, l.UsageFailure)
		return true
	})
	go func() {
		defer close(done)
		select {
		case <-eventCtx.Done():
			return
		case <-n.Done():
		}
		if eventCtx.Err() == nil {
			publish(adapter.Event{Kind: adapter.Exited, Err: exitOf(n)})
		}
	}()
	failed, ready = false, true
	return events, nil
}

// pollUsage reads the windows and reports them whole.
func (a *Adapter) pollUsage(ctx context.Context, publish func(adapter.Event), skipped *skipLog, failed func(error)) []adapter.LimitWindow {
	windows, err := a.readUsage(ctx, skipped)
	if err != nil {
		// The host's trace keeps one line per worker and error an hour.
		if failed != nil && !errors.Is(err, context.Canceled) {
			failed(err)
		}
		return nil
	}
	publish(adapter.Event{Kind: adapter.Limits, Windows: windows})
	return windows
}

func (a *Adapter) runningLocked() bool {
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
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.runningLocked() && a.subject == l.Subject {
		return a.events, nil
	}
	return nil, errors.New(textNotRunning)
}

// Land sends a prompt to the managed conversation.
func (a *Adapter) Land(ctx context.Context, requestID, prompt string) error {
	_, err := a.land(ctx, requestID, prompt, false)
	return err
}

func (a *Adapter) land(ctx context.Context, requestID, prompt string, capture bool) (adapter.ConversationWait, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.runningLocked() {
		return nil, errors.New(textNotRunning)
	}
	if a.busy {
		return nil, errors.New(textBusy)
	}
	a.frames.reset()
	a.setRequest(requestID)
	task, err := a.native.StartPrompt(ctx, a.subject.Value, prompt, acp.PromptOptions{CaptureReply: capture})
	if err != nil {
		a.setRequest("")
		return nil, err
	}
	a.busy = true
	publish, n, poller, frames := a.publish, a.native, a.poller, a.frames
	publish(adapter.Event{Kind: adapter.Busy})
	var ready chan struct{}
	var wait adapter.ConversationWait
	if capture {
		ready = make(chan struct{})
		wait = task.LocalReply(ready)
	}
	a.turns.Add(1)
	go func() {
		defer a.turns.Done()
		if ready != nil {
			defer close(ready)
		}
		var once sync.Once
		taken := func() { once.Do(func() { publish(adapter.Event{Kind: adapter.Taken, RequestID: requestID}) }) }
		go func() {
			select {
			case <-task.Started():
				taken()
			case <-task.Retired():
			case <-n.Done():
			}
		}()
		result, err := task.Wait(context.Background())
		if err == nil && result.StopReason != "" {
			taken()
		}
		select {
		case <-task.Retired():
		case <-n.Done():
		}
		var ended []adapter.Event
		trigger := false
		var remote *acp.ControllerError
		switch {
		case err == nil:
			ended = []adapter.Event{{Kind: adapter.Idle, RequestID: requestID}}
			trigger = true
		case errors.As(err, &remote) && remote.Kind == acp.ErrorRemote:
			ended = a.failedTurn(requestID, remote, err, publish, frames, taken)
		default:
			ended = []adapter.Event{{Kind: adapter.Error, Err: err, RequestID: requestID}}
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		a.busy = false
		a.setRequest("")
		for _, e := range ended {
			publish(e)
		}
		if trigger {
			poller.Trigger()
		}
	}()
	return wait, nil
}

// A prompt that ended in a JSON-RPC error is a usage
// limit when a window reads 0% remaining, otherwise an error.
func (a *Adapter) failedTurn(requestID string, remote *acp.ControllerError, err error, publish func(adapter.Event), frames *turnFrames, taken func()) []adapter.Event {
	failure := adapter.Event{Kind: adapter.Error, Err: err, RequestID: requestID, TraceNote: fmtPromptFailed(remote.Code)}
	ctx, cancel := context.WithTimeout(context.Background(), a.usageBound())
	windows, readErr := a.readUsage(ctx, a.skipped)
	cancel()
	if readErr != nil {
		failure.TraceNote = noteUsageFailTurn
		return []adapter.Event{failure}
	}
	publish(adapter.Event{Kind: adapter.Limits, Windows: windows})
	reset, limited := exhausted(windows)
	if !limited {
		return []adapter.Event{failure}
	}
	taken()
	trace := capFrames(append(frames.snapshot(), errorEnvelope(remote.Code, remote.Message)))
	return []adapter.Event{{Kind: adapter.Limited, RequestID: requestID, ResetAt: reset, RawFrames: trace}}
}

func fmtPromptFailed(code int64) string {
	return "Antigravity's prompt failed: JSON-RPC " + strconv.FormatInt(code, 10)
}

func capFrames(frames []json.RawMessage) []json.RawMessage {
	size := 0
	for _, f := range frames {
		size += len(f)
	}
	for size > maximumTurnTrace && len(frames) > 0 {
		size -= len(frames[0])
		frames = frames[1:]
	}
	return frames
}

// AbortTurn cancels the active turn.
func (a *Adapter) AbortTurn(ctx context.Context, _ adapter.Subject) error {
	a.mu.Lock()
	if !a.runningLocked() {
		a.mu.Unlock()
		return errors.New(textNotRunning)
	}
	n, id := a.native, a.subject.Value
	a.mu.Unlock()
	_, err := n.Cancel(ctx, id)
	if e, ok := acp.AsControllerError(err); ok && e.Message == "no active prompt task" {
		return errors.New(textNoTask)
	}
	return err
}

// SetModel and ReadModel use the session configuration.
func (a *Adapter) SetModel(ctx context.Context, _ adapter.Subject, model string, effort adapter.Effort) error {
	a.mu.Lock()
	if !a.runningLocked() {
		a.mu.Unlock()
		return errors.New(textNotRunning)
	}
	if effort != nil {
		a.mu.Unlock()
		return adapter.ErrUnsupported
	}
	n, id := a.native, a.subject.Value
	a.mu.Unlock()
	if err := n.SetModel(ctx, id, model); err != nil {
		return err
	}
	a.mu.Lock()
	a.model = model
	a.mu.Unlock()
	return nil
}

func (a *Adapter) ReadModel(context.Context, adapter.Subject) (string, adapter.Effort, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.runningLocked() {
		return "", nil, errors.New(textNotRunning)
	}
	return a.model, nil, nil
}

// Stop ends the managed process.
func (a *Adapter) Stop(ctx context.Context, _ adapter.Subject) error {
	a.mu.Lock()
	n, cancel, done, relay, poller := a.native, a.cancel, a.observerDone, a.relayDone, a.poller
	if n == nil {
		a.mu.Unlock()
		return nil
	}
	a.mu.Unlock()
	cancel()
	err := n.Close(ctx)
	<-done
	poller.Wait()
	a.turns.Wait()
	<-relay
	a.mu.Lock()
	a.native, a.events, a.poller, a.busy = nil, nil, nil, false
	a.mu.Unlock()
	a.setRequest("")
	return err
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
