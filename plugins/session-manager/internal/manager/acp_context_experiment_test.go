package manager

// These model-free experiments exercise production contexts and subprocess
// lifetime boundaries. Barriers deliberately widen otherwise brief schedules;
// they are not evidence that the widened window occurs in normal operation.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/acp"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/copilotbridge"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/service"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const acpExperimentText = "experiment delivery: hold the native turn"

type acpExperimentEvent struct {
	Kind string          `json:"kind"`
	Data json.RawMessage `json:"data,omitempty"`
}

type acpExperimentBroker struct {
	server   *httptest.Server
	commands map[string]chan string
	events   chan acpExperimentEvent
	mu       sync.Mutex
	seen     []acpExperimentEvent
	counts   map[string]int
}

func newACPExperimentBroker(t *testing.T) *acpExperimentBroker {
	t.Helper()
	b := &acpExperimentBroker{commands: map[string]chan string{"native": make(chan string, 16), "presence": make(chan string, 16)}, events: make(chan acpExperimentEvent, 128), counts: make(map[string]int)}
	b.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/command":
			select {
			case command := <-b.commands[r.URL.Query().Get("role")]:
				_, _ = fmt.Fprint(w, command)
			case <-r.Context().Done():
			}
		case "/event":
			var event acpExperimentEvent
			if json.NewDecoder(r.Body).Decode(&event) != nil {
				http.Error(w, "invalid event", 400)
				return
			}
			b.mu.Lock()
			b.counts[event.Kind]++
			b.mu.Unlock()
			b.events <- event
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(b.server.Close)
	return b
}

func (b *acpExperimentBroker) count(kind string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.counts[kind]
}

func (b *acpExperimentBroker) wait(t *testing.T, kind string) acpExperimentEvent {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		b.mu.Lock()
		for i, event := range b.seen {
			if event.Kind == kind {
				b.seen = append(b.seen[:i], b.seen[i+1:]...)
				b.mu.Unlock()
				return event
			}
		}
		b.mu.Unlock()
		select {
		case event := <-b.events:
			if event.Kind == kind {
				return event
			}
			b.mu.Lock()
			b.seen = append(b.seen, event)
			b.mu.Unlock()
		case <-ctx.Done():
			t.Fatalf("waiting for subprocess event %q", kind)
		}
	}
}

type acpExperimentPrompt struct {
	result     acp.PromptResult
	err        error
	contextErr error
}

// Every status method is inherited from the real controller. Close is held
// only in forced-schedule fault tests; Prompt admission is held only in the
// graceful initial-idle/drain test, before forwarding to the real controller.
type acpExperimentController struct {
	*acp.Controller
	promptEntered  chan struct{}
	promptPermit   chan struct{}
	promptReturned chan acpExperimentPrompt
	closeEntered   chan struct{}
	closePermit    chan struct{}
	closeOnce      sync.Once
	waitIdlePassed chan struct{}
	idleOnce       sync.Once
}

func (c *acpExperimentController) WaitIdle(ctx context.Context) error {
	err := c.Controller.WaitIdle(ctx)
	if err == nil {
		c.idleOnce.Do(func() { close(c.waitIdlePassed) })
	}
	return err
}

func (c *acpExperimentController) Prompt(ctx context.Context, session, text string) (acp.PromptResult, error) {
	if text != acpExperimentText {
		return c.Controller.Prompt(ctx, session, text)
	}
	close(c.promptEntered)
	if c.promptPermit != nil {
		select {
		case <-c.promptPermit:
		case <-ctx.Done():
		}
	}
	result, err := c.Controller.Prompt(ctx, session, text)
	c.promptReturned <- acpExperimentPrompt{result: result, err: err, contextErr: ctx.Err()}
	return result, err
}

func (c *acpExperimentController) Close(ctx context.Context) error {
	c.closeOnce.Do(func() { close(c.closeEntered) })
	if c.closePermit != nil {
		select {
		case <-c.closePermit:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return c.Controller.Close(ctx)
}

type acpExperimentBridge struct {
	*copilotbridge.Bridge
	drainEntered chan struct{}
	drainOnce    sync.Once
	doneVisible  chan struct{}
}

func (b *acpExperimentBridge) Done() <-chan struct{} {
	if b.doneVisible != nil {
		return b.doneVisible
	}
	return b.Bridge.Done()
}

func (b *acpExperimentBridge) Drain(ctx context.Context) error {
	b.drainOnce.Do(func() { close(b.drainEntered) })
	return b.Bridge.Drain(ctx)
}

type acpExperimentRuntime struct {
	broker                *acpExperimentBroker
	executable            string
	controller            *acpExperimentController
	bridge                *acpExperimentBridge
	holdPrompt, holdClose bool
	delayFaultDone        bool
	onboardingFault       bool
}

func (r *acpExperimentRuntime) Prepare(p config.Profile) (config.Profile, error) { return p, nil }
func (r *acpExperimentRuntime) OpenBridge(ctx context.Context, p config.Profile) (CopilotBridge, error) {
	b, err := copilotbridge.Listen(ctx, copilotbridge.Options{TeamupExecutable: r.executable, Directory: p.Workspace, Environment: append(os.Environ(), "TEAMUP_ACP_EXPERIMENT_ROLE=presence", "TEAMUP_ACP_EXPERIMENT_URL="+r.broker.server.URL)})
	if err != nil {
		return nil, err
	}
	r.bridge = &acpExperimentBridge{Bridge: b, drainEntered: make(chan struct{})}
	if r.delayFaultDone {
		r.bridge.doneVisible = make(chan struct{})
	}
	return r.bridge, nil
}
func (r *acpExperimentRuntime) LaunchProbe(context.Context, config.Profile) (CopilotCatalogProbe, error) {
	return nil, errors.New("the ACP context experiment does not list sessions")
}
func (r *acpExperimentRuntime) Launch(ctx context.Context, authority RegisteredBinding, p config.Profile) (CopilotController, error) {
	// Use the production default grace. A race-instrumented Go subprocess
	// deliberately waits one second in os.Exit; a shorter fixture-only grace
	// would test SIGTERM escalation rather than these context boundaries.
	environment := append(os.Environ(), "TEAMUP_ACP_EXPERIMENT_ROLE=native", "TEAMUP_ACP_EXPERIMENT_URL="+r.broker.server.URL)
	if r.onboardingFault {
		environment = append(environment, "TEAMUP_ACP_EXPERIMENT_ONBOARDING_FAULT=1")
	}
	c, err := acp.Launch(ctx, acp.LaunchOptions{Executable: os.Args[0], Args: []string{"-test.run=^TestACPExperimentHelperProcess$"}, Directory: p.Workspace, Environment: environment})
	if err != nil {
		return nil, err
	}
	r.controller = &acpExperimentController{Controller: c, promptEntered: make(chan struct{}), promptReturned: make(chan acpExperimentPrompt, 1), closeEntered: make(chan struct{}), waitIdlePassed: make(chan struct{})}
	if r.holdPrompt {
		r.controller.promptPermit = make(chan struct{})
	}
	if r.holdClose {
		r.controller.closePermit = make(chan struct{})
	}
	return r.controller, nil
}

type acpExperimentFixture struct {
	manager     *NativeManager
	state       *store.Store
	owners      *fakeControlOwnerClient
	runtime     *acpExperimentRuntime
	created     store.PublicBinding
	broker      *acpExperimentBroker
	presencePID int
}

func newACPContextExperiment(t *testing.T, holdPrompt, holdClose, delayFaultDone bool) *acpExperimentFixture {
	t.Helper()
	f := newACPContextExperimentUnstarted(t, holdPrompt, holdClose, delayFaultDone)
	f.created = successfulProjection(t, f.manager.Spawn(context.Background(), SpawnRequest{CommandID: testCommand, InputDigest: testDigest("real-acp-context-experiment"), Input: operations.SpawnInput{HarnessID: "copilot", ProfileID: "copilot"}}))
	f.broker.wait(t, "delivery_enabled")
	event := f.broker.wait(t, "presence_started")
	if err := json.Unmarshal(event.Data, &f.presencePID); err != nil || f.presencePID <= 0 {
		t.Fatalf("presence process identity: %s %v", event.Data, err)
	}
	return f
}

func newACPContextExperimentUnstarted(t *testing.T, holdPrompt, holdClose, delayFaultDone bool) *acpExperimentFixture {
	t.Helper()
	broker := newACPExperimentBroker(t)
	manager, state, _ := copilotManagerFixture(t)
	path := filepath.Join(t.TempDir(), "presence")
	script := "#!/bin/sh\nexec '" + strings.ReplaceAll(os.Args[0], "'", "'\\''") + "' -test.run=^TestACPExperimentHelperProcess$ \"$@\"\n"
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	runtime := &acpExperimentRuntime{broker: broker, executable: path, holdPrompt: holdPrompt, holdClose: holdClose, delayFaultDone: delayFaultDone}
	manager.copilotRuntime = runtime
	manager.processObserver = nativeprocess.LocalObserver()
	f := &acpExperimentFixture{manager: manager, state: state, owners: manager.owners.(*fakeControlOwnerClient), runtime: runtime, broker: broker}
	t.Cleanup(func() {
		// Release test-only barriers before real forced cleanup. No helper or
		// native process may outlive this disposable test fixture.
		if c := runtime.controller; c != nil {
			for _, gate := range []chan struct{}{c.promptPermit, c.closePermit} {
				if gate != nil && !channelClosed(gate) {
					close(gate)
				}
			}
		}
		if b := runtime.bridge; b != nil && b.doneVisible != nil && !channelClosed(b.doneVisible) {
			close(b.doneVisible)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := manager.CloseOwned(ctx); err != nil {
			t.Errorf("fixture manager cleanup: %v", err)
		}
		if c := runtime.controller; c != nil {
			if err := c.Controller.Close(ctx); err != nil {
				t.Errorf("fixture native cleanup: %v", err)
			}
			if !channelClosed(c.Done()) {
				t.Error("fixture cleanup left native process alive")
			}
		}
		if b := runtime.bridge; b != nil {
			if err := b.Close(ctx); err != nil {
				t.Errorf("fixture bridge cleanup: %v", err)
			}
			if !channelClosed(b.Done()) {
				t.Error("fixture cleanup left bridge alive")
			}
		}
	})
	return f
}

func TestACPOnboardingTransportFaultCleansOwnedProcessWithoutTaskDeadline(t *testing.T) {
	f := newACPContextExperimentUnstarted(t, false, false, false)
	f.runtime.onboardingFault = true
	finished := make(chan service.Outcome, 1)
	go func() {
		finished <- f.manager.Spawn(context.Background(), SpawnRequest{CommandID: testCommand, InputDigest: testDigest("acp-onboarding-transport-fault"), Input: operations.SpawnInput{HarnessID: "copilot", ProfileID: "copilot"}})
	}()
	f.broker.wait(t, "native_onboarding_fault")
	outcome := acpExperimentAwait(t, finished, "onboarding fault cleanup without task deadline")
	if outcome.Terminal != "outcome_unknown" {
		t.Fatalf("onboarding fault invented a terminal task result: %+v", outcome)
	}
	if !channelClosed(f.runtime.controller.Faulted()) || !channelClosed(f.runtime.controller.Done()) || !channelClosed(f.runtime.bridge.Done()) {
		t.Fatal("pre-ready fault left native or connector process running")
	}
	journal, found, err := f.state.Journal(context.Background(), testCommand)
	if err != nil || !found || journal.Terminal != "outcome_unknown" {
		t.Fatalf("fault journal=%+v found=%t err=%v", journal, found, err)
	}
	binding, err := f.state.Get(context.Background(), journal.BindingID)
	if err != nil || binding.ControllerState == "ready" || binding.NativeLocator != copilotFixtureSession {
		t.Fatalf("fault lost identity or invented ready: %+v err=%v", binding, err)
	}
	record, found, err := f.state.NativeProcess(context.Background(), journal.BindingID)
	if err != nil || !found || !record.Exited {
		t.Fatalf("pre-ready owned exit not recorded: %+v found=%t err=%v", record, found, err)
	}
	if f.owners.releaseCalls != 1 {
		t.Fatalf("pre-ready exact handback count=%d", f.owners.releaseCalls)
	}
}

func acpExperimentAwait[T any](t *testing.T, ch <-chan T, name string) T {
	t.Helper()
	select {
	case result := <-ch:
		return result
	case <-time.After(5 * time.Second):
		t.Fatalf("waiting for %s", name)
		var zero T
		return zero
	}
}

func (f *acpExperimentFixture) release(ctx context.Context, id string, revision int64) service.Outcome {
	return f.manager.Mutate(ctx, MutationRequest{CommandID: id, InputDigest: testDigest(id), Operation: "controller.release", Input: operations.MutationInput{BindingID: f.created.BindingID, ExpectedRevision: revision}})
}

func (f *acpExperimentFixture) binding(t *testing.T) store.Binding {
	t.Helper()
	b, err := f.state.Get(context.Background(), f.created.BindingID)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func (f *acpExperimentFixture) assertLiveOwned(t *testing.T) {
	t.Helper()
	c := f.runtime.controller
	if channelClosed(c.Done()) || syscall.Kill(c.ProcessID(), 0) != nil {
		t.Fatal("real native process was not alive")
	}
	b := f.binding(t)
	if b.ControlOwner == nil || b.ControlOwner.ControlMode != "managed" || b.ControlOwner.AcquisitionID != testCommand+"/1" {
		t.Fatalf("live native lost captured owner: %+v", b)
	}
	f.owners.mu.Lock()
	releases := f.owners.releaseCalls
	f.owners.mu.Unlock()
	if releases != 0 {
		t.Fatalf("ownership handback before actual native exit: %d", releases)
	}
}

func (f *acpExperimentFixture) assertNativeTaskWorking(t *testing.T) {
	t.Helper()
	f.broker.commands["native"] <- "inspect"
	event := f.broker.wait(t, "native_task_inspected")
	var state struct {
		Working bool `json:"working"`
	}
	if err := json.Unmarshal(event.Data, &state); err != nil || !state.Working {
		t.Fatalf("independent native helper task state: %s %v", event.Data, err)
	}
}

func (f *acpExperimentFixture) assertExitedHandback(t *testing.T) {
	t.Helper()
	acpExperimentAwait(t, f.runtime.controller.Done(), "native process exit")
	record, found, err := f.state.NativeProcess(context.Background(), f.created.BindingID)
	if err != nil || !found {
		t.Fatalf("native process record: %+v %v", record, err)
	}
	absent, err := f.manager.processObserver.Absent(record.Identity)
	if err != nil || !absent {
		t.Fatalf("owned native process group not absent: %+v %v", record, err)
	}
	owner, err := f.owners.InspectControlOwner(context.Background(), acp.SubjectNamespace, copilotFixtureSession)
	if err != nil || owner.Owner == nil || owner.Owner.ControlMode != "byoc" || owner.Owner.AcquisitionID != testCommand+"/1" {
		t.Fatalf("exact native ownership not handed back: %+v %v", owner, err)
	}
	f.owners.mu.Lock()
	releases := f.owners.releaseCalls
	f.owners.mu.Unlock()
	if releases != 1 {
		t.Fatalf("exact native acquisition handed back %d times", releases)
	}
	if err := syscall.Kill(f.presencePID, 0); err != syscall.ESRCH {
		t.Fatalf("presence process not absent: pid=%d err=%v", f.presencePID, err)
	}
	if effects := f.broker.count("native_delivery_started"); effects != 1 {
		t.Fatalf("native delivery effects=%d, want one", effects)
	}
}

func TestACPContextExperimentGracefulDrainTimeoutDoesNotCancelNativePrompt(t *testing.T) {
	f := newACPContextExperiment(t, true, false, false)
	f.broker.commands["presence"] <- "deliver"
	acpExperimentAwait(t, f.runtime.controller.promptEntered, "admitted Prompt forwarding barrier")
	// The bridge has admitted work, but the real native controller has not
	// received it yet. This forces release's valid initial-idle observation.
	if !f.runtime.controller.Idle() {
		t.Fatal("pre-forward real controller not idle")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	released := make(chan service.Outcome, 1)
	go func() { released <- f.release(ctx, "cmd_real_drain_timeout", f.created.Revision) }()
	acpExperimentAwait(t, f.runtime.bridge.drainEntered, "real graceful drain entry")
	close(f.runtime.controller.promptPermit)
	f.broker.wait(t, "native_delivery_started")
	outcome := acpExperimentAwait(t, released, "release timeout")
	if outcome.Terminal != "failed" || outcome.Code != "delivery_drain_incomplete" {
		t.Fatalf("release=%+v", outcome)
	}
	f.assertLiveOwned(t)
	if f.runtime.controller.Idle() || channelClosed(f.runtime.bridge.Done()) {
		t.Fatal("graceful drain timeout stopped task or bridge")
	}
	select {
	case r := <-f.runtime.controller.promptReturned:
		t.Fatalf("graceful timeout cancelled native Prompt: %+v", r)
	default:
	}
	f.broker.commands["native"] <- "terminal"
	prompt := acpExperimentAwait(t, f.runtime.controller.promptReturned, "normal native terminal after drain timeout")
	if prompt.err != nil || prompt.contextErr != nil || prompt.result.StopReason != "end_turn" {
		t.Fatalf("native result=%+v", prompt)
	}
	event := f.broker.wait(t, "delivery_response")
	var receipt struct{ Outcome, Code string }
	if err := json.Unmarshal(event.Data, &receipt); err != nil || receipt.Outcome != "succeeded" {
		t.Fatalf("original receipt=%s %v", event.Data, err)
	}
	if !f.runtime.controller.Idle() {
		t.Fatal("terminal native controller not idle")
	}
	binding := f.binding(t)
	successfulProjection(t, f.release(context.Background(), "cmd_real_drain_retry", binding.Revision))
	f.assertExitedHandback(t)
	t.Log("forced admission schedule: drain timeout retained live task/controller/owner; terminal response emitted original succeeded private bridge receipt (core durability not tested); explicit retry exited both processes and handed back exact acquisition once")
}

func TestACPContextExperimentNormalCompletionRelease(t *testing.T) {
	f := newACPContextExperiment(t, false, false, false)
	f.broker.commands["presence"] <- "deliver"
	f.broker.wait(t, "native_delivery_started")
	f.assertLiveOwned(t)
	if f.runtime.controller.Idle() {
		t.Fatal("real in-flight native Prompt reported idle")
	}
	busy := f.release(context.Background(), "cmd_real_busy_release", f.created.Revision)
	if busy.Terminal != "failed" || busy.Code != "turn_active" {
		t.Fatalf("busy release=%+v", busy)
	}
	f.broker.commands["native"] <- "terminal"
	prompt := acpExperimentAwait(t, f.runtime.controller.promptReturned, "native completion")
	if prompt.err != nil || prompt.contextErr != nil {
		t.Fatalf("native result=%+v", prompt)
	}
	event := f.broker.wait(t, "delivery_response")
	if !bytes.Contains(event.Data, []byte(`"outcome":"succeeded"`)) {
		t.Fatalf("delivery receipt=%s", event.Data)
	}
	successfulProjection(t, f.release(context.Background(), "cmd_real_normal_release", f.binding(t).Revision))
	f.assertExitedHandback(t)
	t.Log("ordinary schedule: busy release refused; correlated terminal response produced one succeeded delivery; later graceful release exited native process before exact handback")
}

func TestACPContextExperimentFaultCancellationAndReleaseRace(t *testing.T) {
	for _, schedule := range []string{"release_while_pending", "late_terminal", "hold_exit"} {
		t.Run(schedule, func(t *testing.T) {
			f := newACPContextExperiment(t, false, true, false)
			f.broker.commands["presence"] <- "deliver"
			f.broker.wait(t, "native_delivery_started")
			if f.runtime.controller.Idle() {
				t.Fatal("real Prompt did not become busy")
			}
			fault := "protocol_failure"
			if schedule == "hold_exit" {
				fault = "hold_exit"
			}
			f.broker.commands["presence"] <- fault
			acpExperimentAwait(t, f.runtime.controller.closeEntered, "production fault monitor Close barrier")
			f.assertLiveOwned(t)
			if !channelClosed(f.runtime.bridge.Done()) {
				t.Fatal("fault did not close bridge")
			}
			if f.broker.count("native_terminal_written") != 0 {
				t.Fatal("fixture native task already completed before fault observation")
			}
			f.assertNativeTaskWorking(t)
			if schedule == "hold_exit" {
				// EOF stops presence but does not cancel holdCtx. Fault cleanup
				// will terminate native work; do not mislabel this as idle proof.
				if f.runtime.controller.Idle() {
					t.Fatal("plain hold EOF unexpectedly ended native Prompt")
				}
				busy := f.release(context.Background(), "cmd_fault_busy", f.created.Revision)
				if busy.Terminal != "failed" || busy.Code != "turn_active" {
					t.Fatalf("EOF release=%+v", busy)
				}
				close(f.runtime.controller.closePermit)
				prompt := acpExperimentAwait(t, f.runtime.controller.promptReturned, "forced fault native exit")
				failure, ok := acp.AsControllerError(prompt.err)
				if !ok || !failure.OutcomeUnknown || prompt.contextErr != nil {
					t.Fatalf("EOF native result=%+v", prompt)
				}
				acpExperimentAwait(t, f.runtime.controller.Done(), "fault native process exit")
				// Exit monitor persists handback after actual process absence.
				acpExperimentAwaitManagerCleanup(t, f)
				f.assertExitedHandback(t)
				t.Log("plain hold EOF: native Prompt remained busy until fault cleanup stopped process; release refused while busy; unknown input and verified exact owner handback")
				return
			}
			prompt := acpExperimentAwait(t, f.runtime.controller.promptReturned, "production hold-context cancellation")
			failure, ok := acp.AsControllerError(prompt.err)
			if !ok || !failure.OutcomeUnknown || prompt.contextErr != context.Canceled || f.runtime.controller.Idle() {
				t.Fatalf("cancelled Prompt=%+v failure=%+v idle=%v", prompt, failure, f.runtime.controller.Idle())
			}
			idleCtx, idleCancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
			if err := f.runtime.controller.Controller.WaitIdle(idleCtx); err != context.DeadlineExceeded {
				t.Fatalf("unresolved native task passed WaitIdle: %v", err)
			}
			idleCancel()
			// The fake native task remains unresolved and the real controller
			// is live. Only the deliberately held Close makes this inspectable.
			f.assertLiveOwned(t)
			if schedule == "release_while_pending" {
				busy := f.release(context.Background(), "cmd_fault_still_working", f.created.Revision)
				if busy.Terminal != "failed" || busy.Code != "turn_active" {
					t.Fatalf("unresolved-task release=%+v", busy)
				}
				f.assertNativeTaskWorking(t)
				close(f.runtime.controller.closePermit)
				acpExperimentAwait(t, f.runtime.controller.Done(), "fault cleanup native exit")
				acpExperimentAwaitManagerCleanup(t, f)
				f.assertExitedHandback(t)
				t.Log("fault ended caller wait, not native tracking: task stayed busy, release refused; independent fault cleanup verified exit before exact handback")
				return
			}
			if schedule == "late_terminal" {
				f.broker.commands["native"] <- "terminal"
				f.broker.wait(t, "native_terminal_written")
				// A subsequent correlated initialize reply is a read-loop barrier:
				// the late Prompt terminal response has already been correlated.
				if _, err := f.runtime.controller.Initialize(context.Background()); err != nil {
					t.Fatal(err)
				}
				idleCtx, idleCancel := context.WithTimeout(context.Background(), time.Second)
				if err := f.runtime.controller.Controller.WaitIdle(idleCtx); err != nil {
					t.Fatal(err)
				}
				idleCancel()
				select {
				case again := <-f.runtime.controller.promptReturned:
					t.Fatalf("late response rewrote original unknown result: %+v", again)
				default:
				}
			}
			released := make(chan service.Outcome, 1)
			go func() { released <- f.release(context.Background(), "cmd_fault_release_race", f.created.Revision) }()
			acpExperimentAwait(t, f.runtime.bridge.drainEntered, "release racing fault cleanup")
			acpExperimentAwait(t, f.runtime.controller.waitIdlePassed, "real WaitIdle passed during fault release")
			acpExperimentAwaitReleasePhase(t, f, "cmd_fault_release_race", "controller_stop_requested")
			// Drain has joined the original response-write attempt. The dead
			// presence did not receive that private receipt. There is no real
			// core here, so this says nothing about durable Finish acceptance.
			if f.broker.count("delivery_response") != 0 {
				t.Fatal("dead fault presence unexpectedly captured original delivery receipt")
			}
			f.assertLiveOwned(t)
			if schedule == "release_while_pending" {
				f.assertNativeTaskWorking(t)
			}
			select {
			case early := <-released:
				t.Fatalf("release returned before actual process exit: %+v", early)
			default:
			}
			close(f.runtime.controller.closePermit)
			outcome := acpExperimentAwait(t, released, "raced release result")
			if outcome.Terminal != "succeeded" {
				t.Fatalf("fault release=%+v", outcome)
			}
			acpExperimentAwaitManagerCleanup(t, f)
			f.assertExitedHandback(t)
			t.Logf("%s: the late matching response settled native liveness without rewriting the original unknown input; release waited for shared fault cleanup and verified process exit before exact handback; no core receipt durability claim", schedule)
		})
	}
}

func TestACPContextExperimentReleaseWinsFaultProofLock(t *testing.T) {
	// Complementary forced schedule: delay only the monitor's observation of
	// bridge Done, not the bridge fault or caller-wait cancellation itself.
	// A late native terminal settles tracked work first; release then acquires
	// the shared exit-proof lock before the monitor observes that bridge fault.
	f := newACPContextExperiment(t, false, true, true)
	f.broker.commands["presence"] <- "deliver"
	f.broker.wait(t, "native_delivery_started")
	f.broker.commands["presence"] <- "protocol_failure"
	acpExperimentAwait(t, f.runtime.bridge.Bridge.Done(), "actual bridge fault exit")
	prompt := acpExperimentAwait(t, f.runtime.controller.promptReturned, "actual fault-cancelled Prompt")
	failure, ok := acp.AsControllerError(prompt.err)
	if !ok || !failure.OutcomeUnknown || prompt.contextErr != context.Canceled || f.runtime.controller.Idle() {
		t.Fatalf("fault result=%+v idle=%v", prompt, f.runtime.controller.Idle())
	}
	if channelClosed(f.runtime.controller.closeEntered) {
		t.Fatal("monitor bypassed test-only Done visibility barrier")
	}
	f.assertLiveOwned(t)
	f.assertNativeTaskWorking(t)
	f.broker.commands["native"] <- "terminal"
	f.broker.wait(t, "native_terminal_written")
	if _, err := f.runtime.controller.Initialize(context.Background()); err != nil {
		t.Fatal(err)
	}
	idleCtx, cancelIdle := context.WithTimeout(context.Background(), time.Second)
	defer cancelIdle()
	if err := f.runtime.controller.Controller.WaitIdle(idleCtx); err != nil {
		t.Fatal(err)
	}
	released := make(chan service.Outcome, 1)
	go func() { released <- f.release(context.Background(), "cmd_release_wins_fault", f.created.Revision) }()
	acpExperimentAwait(t, f.runtime.controller.waitIdlePassed, "release passed real WaitIdle")
	acpExperimentAwait(t, f.runtime.controller.closeEntered, "release holds native exit-proof lock")
	acpExperimentAwaitReleasePhase(t, f, "cmd_release_wins_fault", "controller_stop_requested")
	f.assertLiveOwned(t)
	if f.broker.count("delivery_response") != 0 {
		t.Fatal("dead presence captured original receipt")
	}
	close(f.runtime.bridge.doneVisible)
	select {
	case early := <-released:
		t.Fatalf("release before verified exit: %+v", early)
	default:
	}
	close(f.runtime.controller.closePermit)
	outcome := acpExperimentAwait(t, released, "release-wins fault result")
	if outcome.Terminal != "succeeded" {
		t.Fatalf("release=%+v", outcome)
	}
	acpExperimentAwaitManagerCleanup(t, f)
	f.assertExitedHandback(t)
	t.Log("forced Done visibility schedule: bridge fault ended caller waiting, late exact terminal settled tracked native work; release then won the shared exit-proof lock, monitor observed the fault, and one verified exit preceded one exact handback. Original input uncertainty was not rewritten")
}

func acpExperimentAwaitReleasePhase(t *testing.T, f *acpExperimentFixture, command, phase string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		journal, found, err := f.state.Journal(ctx, command)
		if err != nil {
			t.Fatal(err)
		}
		if found && journal.Phase == phase {
			return
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatalf("release never reached %s: %+v", phase, journal)
		}
	}
}

func TestACPContextExperimentMCPClientCancellationDoesNotCancelNativeTask(t *testing.T) {
	f := newACPContextExperiment(t, false, false, false)
	f.broker.commands["presence"] <- "deliver"
	f.broker.wait(t, "native_delivery_started")
	finished := acpExperimentCancelMCPTool(t, f)
	if err := acpExperimentAwait(t, finished, "cancelled MCP client return"); err == nil {
		t.Fatal("MCP client cancellation unexpectedly succeeded")
	}
	f.assertLiveOwned(t)
	f.assertNativeTaskWorking(t)
	if f.runtime.controller.Idle() || channelClosed(f.runtime.bridge.Done()) {
		t.Fatal("MCP client cancellation stopped native task or bridge")
	}
	select {
	case result := <-f.runtime.controller.promptReturned:
		t.Fatalf("MCP client cancellation ended native Prompt: %+v", result)
	default:
	}
	busy := f.release(context.Background(), "cmd_mcp_cancel_busy", f.created.Revision)
	if busy.Terminal != "failed" || busy.Code != "turn_active" {
		t.Fatalf("MCP cancellation release=%+v", busy)
	}
	f.broker.commands["presence"] <- "tool_complete"
	f.broker.wait(t, "tool_response_written")
	f.broker.commands["native"] <- "terminal"
	result := acpExperimentAwait(t, f.runtime.controller.promptReturned, "native terminal after MCP client cancellation")
	if result.err != nil || result.contextErr != nil {
		t.Fatalf("native result=%+v", result)
	}
	f.broker.wait(t, "delivery_response")
	successfulProjection(t, f.release(context.Background(), "cmd_mcp_cancel_release", f.binding(t).Revision))
	f.assertExitedHandback(t)
	t.Log("real MCP client cancellation negative control: current stateless SDK did not cancel bridge invoke/holdCtx; native task stayed busy and release refused; completion later permitted release. This does not establish all client transports have identical cancellation behavior")
}

func acpExperimentAwaitManagerCleanup(t *testing.T, f *acpExperimentFixture) {
	t.Helper()
	// Existing manager monitor has no completion channel. Observe its concrete
	// retained-control removal, not a guessed delay or fabricated native state.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		f.manager.mu.Lock()
		_, retained := f.manager.copilotControls[f.created.BindingID]
		f.manager.mu.Unlock()
		if !retained {
			return
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatal("manager fault cleanup retained control")
		}
	}
}

type acpExperimentAuth struct{ value string }

func (a acpExperimentAuth) RoundTrip(r *http.Request) (*http.Response, error) {
	clone := r.Clone(r.Context())
	clone.Header.Set("Authorization", a.value)
	return http.DefaultTransport.RoundTrip(clone)
}

func acpExperimentCancelMCPTool(t *testing.T, f *acpExperimentFixture) <-chan error {
	t.Helper()
	server := f.runtime.bridge.MCPServer()
	client := mcp.NewClient(&mcp.Implementation{Name: "fault-context-experiment", Version: "1"}, nil)
	session, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: server.URL, HTTPClient: &http.Client{Transport: acpExperimentAuth{server.Headers[0].Value}}, DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	done := make(chan error, 1)
	go func() {
		_, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "room_snapshot", Arguments: map[string]any{}})
		done <- err
	}()
	f.broker.wait(t, "tool_blocked")
	cancel()
	return done
}

// Helper subprocesses speak the actual ACP and private presence wire formats.
// A broker command is an explicit barrier, not a timed approximation. No
// harness executable, account, subscription, native model or network provider
// is used. stdout is reserved for protocol; every path exits before test output.
func TestACPExperimentHelperProcess(t *testing.T) {
	role := os.Getenv("TEAMUP_ACP_EXPERIMENT_ROLE")
	if role == "" {
		return
	}
	url := os.Getenv("TEAMUP_ACP_EXPERIMENT_URL")
	var writerMu sync.Mutex
	write := func(v any) {
		writerMu.Lock()
		defer writerMu.Unlock()
		if json.NewEncoder(os.Stdout).Encode(v) != nil {
			os.Exit(21)
		}
	}
	event := func(kind string, data any) {
		payload, _ := json.Marshal(data)
		body, _ := json.Marshal(acpExperimentEvent{Kind: kind, Data: payload})
		response, err := http.Post(url+"/event", "application/json", bytes.NewReader(body))
		if err != nil {
			os.Exit(22)
		}
		_ = response.Body.Close()
	}
	next := func() string {
		response, err := http.Get(url + "/command?role=" + role)
		if err != nil {
			os.Exit(23)
		}
		defer response.Body.Close()
		var command strings.Builder
		_, _ = bufio.NewReader(response.Body).WriteTo(&command)
		return command.String()
	}
	if role == "presence" {
		event("presence_started", os.Getpid())
		write(map[string]any{"kind": "ready", "member_id": nativeMember, "native_subject": copilotFixtureSession})
		blockedTool := make(chan uint64, 1)
		go func() {
			for {
				switch next() {
				case "deliver":
					write(map[string]any{"kind": "delivery_request", "id": 91, "input_id": "inp_00000000000000000000000000", "text": acpExperimentText})
				case "protocol_failure":
					write(map[string]any{"kind": "invalid_private_frame", "id": 99})
				case "hold_exit":
					os.Exit(0)
				case "tool_complete":
					id := <-blockedTool
					write(map[string]any{"kind": "tool_response", "id": id, "result": map[string]any{}})
					event("tool_response_written", nil)
				}
			}
		}()
		scanner := bufio.NewScanner(os.Stdin)
		for scanner.Scan() {
			var frame struct {
				Kind   string `json:"kind"`
				ID     uint64 `json:"id"`
				Method string `json:"method"`
			}
			if json.Unmarshal(scanner.Bytes(), &frame) != nil {
				os.Exit(24)
			}
			switch frame.Kind {
			case "delivery_enable":
				event("delivery_enabled", nil)
			case "delivery_response":
				event("delivery_response", json.RawMessage(append([]byte(nil), scanner.Bytes()...)))
			case "tool_request":
				if frame.Method == "room_snapshot" {
					blockedTool <- frame.ID
					event("tool_blocked", nil)
					continue
				}
				result := map[string]any{}
				if frame.Method == "status" {
					result = map[string]any{"attached": true, "connected": true, "member_id": nativeMember, "native_subject": copilotFixtureSession, "channel_ids": []string{"chn_global"}, "instructions": []any{}, "delivery_methods": []any{}}
				}
				write(map[string]any{"kind": "tool_response", "id": frame.ID, "result": result})
			}
		}
		os.Exit(0)
	}
	var nativeMu sync.Mutex
	var deliveryID json.RawMessage
	terminal := false
	go func() {
		for {
			switch next() {
			case "terminal":
				nativeMu.Lock()
				id := append(json.RawMessage(nil), deliveryID...)
				terminal = true
				nativeMu.Unlock()
				write(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"stopReason": "end_turn"}})
				event("native_terminal_written", nil)
			case "inspect":
				nativeMu.Lock()
				working := len(deliveryID) != 0 && !terminal
				nativeMu.Unlock()
				event("native_task_inspected", map[string]any{"working": working})
			}
		}
	}()
	var server acp.MCPServer
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var request struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(scanner.Bytes(), &request) != nil {
			os.Exit(25)
		}
		result := func(v any) { write(map[string]any{"jsonrpc": "2.0", "id": request.ID, "result": v}) }
		switch request.Method {
		case "initialize":
			result(map[string]any{"protocolVersion": 1, "agentInfo": map[string]any{"name": "copilot", "version": "experiment"}, "agentCapabilities": map[string]any{"loadSession": true, "mcpCapabilities": map[string]bool{"http": true}}})
		case "session/new":
			var params struct {
				Servers []acp.MCPServer `json:"mcpServers"`
			}
			if json.Unmarshal(request.Params, &params) != nil || len(params.Servers) != 1 {
				os.Exit(26)
			}
			server = params.Servers[0]
			result(map[string]any{"sessionId": copilotFixtureSession})
		case "session/prompt":
			var params struct {
				Prompt []struct {
					Text string `json:"text"`
				} `json:"prompt"`
			}
			if json.Unmarshal(request.Params, &params) != nil || len(params.Prompt) != 1 {
				os.Exit(27)
			}
			if params.Prompt[0].Text == acpExperimentText {
				nativeMu.Lock()
				if len(deliveryID) != 0 {
					os.Exit(28)
				}
				deliveryID = append(json.RawMessage(nil), request.ID...)
				nativeMu.Unlock()
				event("native_delivery_started", nil)
				continue
			}
			if os.Getenv("TEAMUP_ACP_EXPERIMENT_ONBOARDING_FAULT") == "1" {
				write(map[string]any{"invalid": "ACP framing"})
				event("native_onboarding_fault", nil)
				continue
			}
			client := mcp.NewClient(&mcp.Implementation{Name: "fake-native-onboarding", Version: "1"}, nil)
			session, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: server.URL, HTTPClient: &http.Client{Transport: acpExperimentAuth{server.Headers[0].Value}}, DisableStandaloneSSE: true}, nil)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(29)
			}
			response, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "status", Arguments: map[string]any{}})
			if err != nil || response.IsError {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(30)
			}
			_ = session.Close()
			result(map[string]any{"stopReason": "end_turn"})
		}
	}
	os.Exit(0)
}
