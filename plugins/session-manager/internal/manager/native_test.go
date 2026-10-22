package manager

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codexproxy"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/service"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

const (
	nativeThread  = "00000000-0000-7000-8000-000000000002"
	nativeThread2 = "00000000-0000-7000-8000-000000000004"
	nativeTurn    = "00000000-0000-7000-8000-000000000003"
	nativeMember  = "mem_00000000000000000000000000"
	nativeMember2 = "mem_00000000000000000000000001"
	nativeAccount = "sha256:0000000000000000000000000000000000000000000000000000000000000000"
)

type fakeNativeController struct {
	fakeProcess
	mu                sync.Mutex
	profile           config.Profile
	threadID          string
	correlation       string
	preflightErr      error
	accountErr        error
	accountContext    string
	accountContexts   []string
	accountCalls      int
	modelsErr         error
	updateErr         error
	models            []codex.ModelOption
	resolveErr        error
	resolveModel      string
	resolveEffort     string
	resolveCalls      int
	resolvedRef       string
	updateCalls       int
	startErr          error
	resumeErr         error
	readErr           error
	readStatus        string
	omitReadSettings  bool
	readStatuses      []string
	readTurns         []codex.Turn
	listTurns         []codex.NativeTurn
	listTurnsErr      error
	readCalls         int
	steerErr          error
	steerCalls        int
	steerThread       string
	steerTurn         string
	steerCorrelation  string
	steerText         string
	interruptErr      error
	interruptCalls    int
	interruptThread   string
	interruptTurn     string
	interruptReceipt  *codex.InterruptReceipt
	interruptStarted  chan struct{}
	interruptRelease  <-chan struct{}
	closed            int
	startCalls        int
	resumeCalls       int
	resumeOptions     codex.ResumeOptions
	onboardingCalls   int
	startWait         bool
	resumeWait        bool
	afterStart        func()
	afterRead         func()
	afterClose        func()
	closeErr          error
	closeStarted      chan struct{}
	closeRelease      <-chan struct{}
	done              chan struct{}
	notify            chan struct{}
	notificationSeq   uint64
	notificationWaits int
	notifications     []codex.Notification
	exitOnce          sync.Once
	threadList        func(string, *string) (codex.ThreadListPage, error)
}

func (controller *fakeNativeController) ListThreads(_ context.Context, cwd string, cursor *string) (codex.ThreadListPage, error) {
	if controller.threadList == nil {
		return codex.ThreadListPage{Threads: []codex.ThreadSummary{}}, nil
	}
	return controller.threadList(cwd, cursor)
}

func (controller *fakeNativeController) Preflight(context.Context, codex.PreflightOptions) (codex.PreflightObservation, error) {
	if controller.preflightErr != nil {
		return codex.PreflightObservation{}, controller.preflightErr
	}
	account := controller.accountContext
	if account == "" {
		account = nativeAccount
	}
	return codex.PreflightObservation{HookTrusted: true, AccountContext: account, ModelAvailable: true}, nil
}
func (controller *fakeNativeController) AccountContext(context.Context) (string, error) {
	controller.mu.Lock()
	defer controller.mu.Unlock()
	if controller.accountErr != nil {
		return "", controller.accountErr
	}
	if len(controller.accountContexts) != 0 {
		index := controller.accountCalls
		if index >= len(controller.accountContexts) {
			index = len(controller.accountContexts) - 1
		}
		controller.accountCalls++
		return controller.accountContexts[index], nil
	}
	controller.accountCalls++
	if controller.accountContext != "" {
		return controller.accountContext, nil
	}
	return nativeAccount, nil
}
func (controller *fakeNativeController) ListModels(context.Context) ([]codex.ModelOption, error) {
	if controller.modelsErr != nil {
		return nil, controller.modelsErr
	}
	if controller.models != nil {
		return append([]codex.ModelOption(nil), controller.models...), nil
	}
	return []codex.ModelOption{
		{Model: "fixture-model", DisplayName: "Fixture", DefaultReasoningEffort: "low", ReasoningEfforts: []string{"low", "medium"}},
		{Model: "luna", DisplayName: "Luna", DefaultReasoningEffort: "low", ReasoningEfforts: []string{"low", "medium"}},
		{Model: "terra", DisplayName: "Terra", DefaultReasoningEffort: "medium", ReasoningEfforts: []string{"low", "medium", "high"}},
	}, nil
}
func (controller *fakeNativeController) ResolveThreadReference(_ context.Context, cwd, reference string) (codex.Thread, error) {
	controller.resolveCalls++
	controller.resolvedRef = reference
	if controller.resolveErr != nil {
		return codex.Thread{}, controller.resolveErr
	}
	model, effort := controller.resolveModel, controller.resolveEffort
	if model == "" {
		model = "native-model"
	}
	if effort == "" {
		effort = "medium"
	}
	id := controller.expectedThread()
	return codex.Thread{ID: id, SessionID: id, CLIVersion: codex.PinnedVersion, CWD: cwd, Model: &model, ReasoningEffort: &effort, Source: "cli", Status: codex.ThreadStatus{Type: "notLoaded"}}, nil
}
func (controller *fakeNativeController) UpdateSettings(_ context.Context, threadID, model, effort string) (codex.SettingsObservation, error) {
	controller.mu.Lock()
	defer controller.mu.Unlock()
	controller.updateCalls++
	if controller.updateErr != nil {
		return codex.SettingsObservation{}, controller.updateErr
	}
	if threadID != controller.expectedThread() {
		return codex.SettingsObservation{}, errors.New("wrong thread")
	}
	controller.profile.Model = model
	controller.profile.ReasoningEffort = effort
	return codex.SettingsObservation{ThreadID: threadID, Model: model, ReasoningEffort: effort}, nil
}
func (controller *fakeNativeController) Start(ctx context.Context, options codex.StartOptions) (codex.ControllerObservation, error) {
	controller.startCalls++
	if controller.startWait {
		<-ctx.Done()
		return codex.ControllerObservation{}, &codex.ControllerError{Kind: codex.ErrorTransport, Method: "thread/start", Message: "fixture deadline", OutcomeUnknown: true, Cause: ctx.Err()}
	}
	if controller.startErr != nil {
		return codex.ControllerObservation{}, controller.startErr
	}
	controller.profile = config.Profile{Workspace: options.CWD, Model: options.Model, ReasoningEffort: options.ReasoningEffort, Sandbox: options.Sandbox}
	if controller.afterStart != nil {
		controller.afterStart()
		controller.afterStart = nil
	}
	return controller.observation(), nil
}
func (controller *fakeNativeController) Resume(ctx context.Context, options codex.ResumeOptions) (codex.ControllerObservation, error) {
	controller.resumeCalls++
	controller.resumeOptions = options
	if controller.resumeWait {
		<-ctx.Done()
		return codex.ControllerObservation{}, &codex.ControllerError{Kind: codex.ErrorTransport, Method: "thread/resume", Message: "fixture deadline", OutcomeUnknown: true, Cause: ctx.Err()}
	}
	if controller.resumeErr != nil {
		return codex.ControllerObservation{}, controller.resumeErr
	}
	if options.ThreadID != controller.expectedThread() {
		return codex.ControllerObservation{}, errors.New("wrong thread")
	}
	// Native settings persist across controller lifetimes; omitted resume
	// fields inherit that native state, not Teamup's requested profile.
	if options.Model != "" {
		controller.profile.Model = options.Model
	} else if controller.profile.Model == "" {
		controller.profile.Model = controller.resolveModel
		if controller.profile.Model == "" {
			controller.profile.Model = "native-model"
		}
	}
	if options.ReasoningEffort != "" {
		controller.profile.ReasoningEffort = options.ReasoningEffort
	} else if controller.profile.ReasoningEffort == "" {
		controller.profile.ReasoningEffort = controller.resolveEffort
		if controller.profile.ReasoningEffort == "" {
			controller.profile.ReasoningEffort = "medium"
		}
	}
	controller.profile.Workspace, controller.profile.Sandbox = options.CWD, options.Sandbox
	return controller.observation(), nil
}
func (controller *fakeNativeController) StartOnboarding(_ context.Context, threadID, correlation, _ string) (codex.Turn, error) {
	controller.onboardingCalls++
	if threadID != controller.expectedThread() {
		return codex.Turn{}, errors.New("wrong thread")
	}
	controller.mu.Lock()
	controller.correlation = correlation
	controller.mu.Unlock()
	return codex.Turn{ID: nativeTurn, Status: "inProgress"}, nil
}
func (controller *fakeNativeController) WaitTurnTerminal(context.Context, string, string) (codex.Turn, error) {
	return codex.Turn{ID: nativeTurn, Status: "completed"}, nil
}
func (controller *fakeNativeController) Read(_ context.Context, threadID string, includeTurns bool) (codex.Thread, error) {
	controller.mu.Lock()
	correlation := controller.correlation
	if controller.readErr != nil {
		err := controller.readErr
		controller.mu.Unlock()
		return codex.Thread{}, err
	}
	status := controller.readStatus
	if controller.readCalls < len(controller.readStatuses) {
		status = controller.readStatuses[controller.readCalls]
	}
	controller.readCalls++
	if status == "" {
		status = "idle"
	}
	model, effort := controller.profile.Model, controller.profile.ReasoningEffort
	if model == "" {
		model = controller.resolveModel
	}
	if model == "" {
		model = "native-model"
	}
	if effort == "" {
		effort = controller.resolveEffort
	}
	if effort == "" {
		effort = "medium"
	}
	workspace := controller.profile.Workspace
	readTurns := append([]codex.Turn(nil), controller.readTurns...)
	afterRead := controller.afterRead
	controller.afterRead = nil
	controller.mu.Unlock()
	thread := codex.Thread{ID: threadID, SessionID: threadID, CLIVersion: codex.PinnedVersion, CWD: workspace, Model: &model, ReasoningEffort: &effort, Source: "appServer", Status: codex.ThreadStatus{Type: status}}
	if controller.omitReadSettings {
		thread.Model, thread.ReasoningEffort = nil, nil
	}
	if includeTurns {
		if readTurns != nil {
			thread.Turns = readTurns
		} else {
			items, _ := json.Marshal([]map[string]any{{"type": "userMessage", "clientId": correlation}})
			thread.Turns = []codex.Turn{{ID: nativeTurn, Status: "completed", Items: items}}
		}
	}
	if afterRead != nil {
		afterRead()
	}
	return thread, nil
}

func (controller *fakeNativeController) ListTurns(_ context.Context, _ string, _ string, _ int, _ string) (codex.TurnPage, error) {
	controller.mu.Lock()
	defer controller.mu.Unlock()
	return codex.TurnPage{Turns: append([]codex.NativeTurn(nil), controller.listTurns...)}, controller.listTurnsErr
}

func (controller *fakeNativeController) NotificationCursor() uint64 {
	controller.mu.Lock()
	defer controller.mu.Unlock()
	return controller.notificationSeq
}

func (controller *fakeNativeController) WaitNotificationAfter(ctx context.Context, cursor uint64) (codex.Notification, error) {
	controller.mu.Lock()
	controller.notificationWaits++
	controller.mu.Unlock()
	for {
		controller.mu.Lock()
		if cursor > controller.notificationSeq {
			controller.mu.Unlock()
			return codex.Notification{}, errors.New("notification cursor is ahead")
		}
		if len(controller.notifications) > 0 && controller.notifications[0].Sequence > cursor+1 {
			controller.mu.Unlock()
			return codex.Notification{}, errors.New("notification history gap")
		}
		for _, event := range controller.notifications {
			if event.Sequence > cursor {
				controller.mu.Unlock()
				return event, nil
			}
		}
		if controller.notify == nil {
			controller.notify = make(chan struct{})
		}
		if controller.done == nil {
			controller.done = make(chan struct{})
		}
		notify, done := controller.notify, controller.done
		controller.mu.Unlock()
		select {
		case <-ctx.Done():
			return codex.Notification{}, ctx.Err()
		case <-done:
			return codex.Notification{}, errors.New("controller closed")
		case <-notify:
		}
	}
}

func (controller *fakeNativeController) emitNotification(method string, params any) {
	raw, _ := json.Marshal(params)
	controller.mu.Lock()
	controller.notificationSeq++
	controller.notifications = append(controller.notifications, codex.Notification{Sequence: controller.notificationSeq, Method: method, Params: raw})
	if controller.notify != nil {
		close(controller.notify)
		controller.notify = make(chan struct{})
	}
	controller.mu.Unlock()
}

func (controller *fakeNativeController) Steer(_ context.Context, threadID, turnID, correlation, text string) (codex.SteerReceipt, error) {
	controller.steerCalls++
	controller.steerThread, controller.steerTurn = threadID, turnID
	controller.steerCorrelation, controller.steerText = correlation, text
	if controller.steerErr != nil {
		return codex.SteerReceipt{}, controller.steerErr
	}
	return codex.SteerReceipt{ThreadID: threadID, TurnID: turnID}, nil
}
func (controller *fakeNativeController) Interrupt(ctx context.Context, threadID, turnID string) (codex.InterruptReceipt, error) {
	controller.mu.Lock()
	controller.interruptCalls++
	controller.interruptThread, controller.interruptTurn = threadID, turnID
	started, release := controller.interruptStarted, controller.interruptRelease
	err := controller.interruptErr
	receipt := controller.interruptReceipt
	controller.mu.Unlock()
	if started != nil {
		close(started)
	}
	if release != nil {
		select {
		case <-release:
		case <-ctx.Done():
			return codex.InterruptReceipt{}, ctx.Err()
		}
	}
	if err != nil {
		return codex.InterruptReceipt{}, err
	}
	if receipt != nil {
		return *receipt, nil
	}
	controller.mu.Lock()
	controller.readStatus = "idle"
	controller.readTurns = []codex.Turn{{ID: turnID, Status: "interrupted"}}
	controller.mu.Unlock()
	return codex.InterruptReceipt{ThreadID: threadID, TurnID: turnID, Status: "interrupted"}, nil
}
func (controller *fakeNativeController) Done() <-chan struct{} {
	controller.mu.Lock()
	defer controller.mu.Unlock()
	if controller.done == nil {
		controller.done = make(chan struct{})
	}
	return controller.done
}
func (controller *fakeNativeController) Close(ctx context.Context) error {
	controller.mu.Lock()
	controller.closed++
	if controller.done == nil {
		controller.done = make(chan struct{})
	}
	done := controller.done
	afterClose := controller.afterClose
	controller.afterClose = nil
	closeErr := controller.closeErr
	closeStarted, closeRelease := controller.closeStarted, controller.closeRelease
	controller.closeStarted, controller.closeRelease = nil, nil
	controller.mu.Unlock()
	if closeStarted != nil {
		close(closeStarted)
	}
	if closeRelease != nil {
		select {
		case <-closeRelease:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if closeErr != nil {
		return closeErr
	}
	controller.exitOnce.Do(func() { close(done) })
	controller.processClosed()
	if afterClose != nil {
		afterClose()
	}
	return nil
}
func (controller *fakeNativeController) crash() {
	controller.mu.Lock()
	if controller.done == nil {
		controller.done = make(chan struct{})
	}
	done := controller.done
	controller.mu.Unlock()
	controller.exitOnce.Do(func() { close(done) })
}
func (controller *fakeNativeController) observation() codex.ControllerObservation {
	effort := controller.profile.ReasoningEffort
	return codex.ControllerObservation{
		Thread: codex.Thread{ID: controller.expectedThread(), SessionID: controller.expectedThread(), CLIVersion: codex.PinnedVersion, CWD: controller.profile.Workspace, Source: "appServer", Status: codex.ThreadStatus{Type: "idle"}},
		CWD:    controller.profile.Workspace, Model: controller.profile.Model, ReasoningEffort: &effort,
		Sandbox: controller.profile.Sandbox, SandboxPolicy: codex.SandboxObservation{Type: "dangerFullAccess"}, ApprovalPolicy: "never",
	}
}
func (controller *fakeNativeController) expectedThread() string {
	if controller.threadID != "" {
		return controller.threadID
	}
	return nativeThread
}

type fakeEvidence struct {
	binding, thread, member string
	drains                  int
	drainGraceful           *bool
	drainResult             *codexproxy.DrainResult
	drainErr                error
	onDrain                 func()
	drainWaitForContext     bool
	waitErr                 error
	waitForContext          bool
}

func (evidence *fakeEvidence) Path() string { return "/tmp/teamup-manager-evidence.sock" }
func (evidence *fakeEvidence) WaitConnected(ctx context.Context) error {
	if evidence.waitForContext {
		<-ctx.Done()
		return ctx.Err()
	}
	return evidence.waitErr
}
func (evidence *fakeEvidence) ArmContext(_ context.Context, thread string) error {
	evidence.thread = thread
	return nil
}
func (evidence *fakeEvidence) AwaitAttach(context.Context) (codexproxy.AttachEvidence, error) {
	return codexproxy.AttachEvidence{Version: 1, BindingID: evidence.binding, ThreadID: evidence.thread, NativeSubject: evidence.thread, MemberID: evidence.member}, nil
}
func (evidence *fakeEvidence) Drain(ctx context.Context) (codexproxy.DrainResult, error) {
	evidence.drains++
	if evidence.onDrain != nil {
		evidence.onDrain()
	}
	if evidence.drainWaitForContext {
		<-ctx.Done()
		return codexproxy.DrainResult{}, ctx.Err()
	}
	graceful := true
	if evidence.drainGraceful != nil {
		graceful = *evidence.drainGraceful
	}
	if evidence.drainResult != nil {
		return *evidence.drainResult, evidence.drainErr
	}
	return codexproxy.DrainResult{Graceful: graceful}, evidence.drainErr
}
func (evidence *fakeEvidence) Close() error { return nil }

type fakeRuntime struct {
	onLaunch         func(any)
	mu               sync.Mutex
	controllers      []*fakeNativeController
	lifecycles       []*fakeEvidence
	planes           []*fakeControlPlane
	launched         int
	lifecycleAt      int
	member           string
	publishCalls     int
	publishedBinding string
	publishErr       error
	threadList       func(string, *string) (codex.ThreadListPage, error)
}

type fakeControlPlane struct {
	managed   *teamup.ManagedContext
	lifecycle *fakeEvidence
	bound     CodexController
	threadID  string
	closed    bool
}

func (plane *fakeControlPlane) Lifecycle() ProxyLifecycle { return plane.lifecycle }
func (plane *fakeControlPlane) DriverPath() string        { return "/tmp/teamup-manager-driver.sock" }
func (plane *fakeControlPlane) Bind(controller CodexController, threadID string) error {
	if plane.bound != nil || controller == nil || threadID == "" || plane.managed == nil || plane.managed.SubjectValue != threadID {
		return errors.New("invalid fake control binding")
	}
	plane.bound, plane.threadID = controller, threadID
	return nil
}
func (plane *fakeControlPlane) Close() error { plane.closed = true; return nil }

func (runtime *fakeRuntime) Prepare(profile config.Profile) (config.Profile, error) {
	return profile, nil
}

func (runtime *fakeRuntime) Launch(context.Context, RegisteredBinding, config.Profile) (CodexController, error) {
	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	controller := &fakeNativeController{}
	if runtime.launched < len(runtime.controllers) {
		controller = runtime.controllers[runtime.launched]
	} else {
		if runtime.launched > 0 {
			controller.profile = runtime.controllers[runtime.launched-1].profile
		}
		runtime.controllers = append(runtime.controllers, controller)
	}
	runtime.launched++
	if controller.threadList == nil {
		controller.threadList = runtime.threadList
	}
	if runtime.onLaunch != nil {
		runtime.onLaunch(controller)
	}
	return controller, nil
}

func (r *fakeRuntime) LaunchProbe(ctx context.Context, p config.Profile) (CodexCatalogProbe, error) {
	c, err := r.Launch(ctx, testRegisteredBinding(), p)
	if c == nil {
		return nil, err
	}
	return &codexCatalogProbe{c}, err
}
func (runtime *fakeRuntime) OpenControl(binding string) (CodexControlPlane, error) {
	member := runtime.member
	if member == "" {
		member = nativeMember
	}
	var lifecycle *fakeEvidence
	if runtime.lifecycleAt < len(runtime.lifecycles) {
		lifecycle = runtime.lifecycles[runtime.lifecycleAt]
		lifecycle.binding = binding
		lifecycle.member = member
	} else {
		lifecycle = &fakeEvidence{binding: binding, member: member}
		runtime.lifecycles = append(runtime.lifecycles, lifecycle)
	}
	runtime.lifecycleAt++
	plane := &fakeControlPlane{lifecycle: lifecycle}
	runtime.planes = append(runtime.planes, plane)
	return plane, nil
}
func (runtime *fakeRuntime) ProxyConfig(config.Profile, string, string, string) (map[string]any, error) {
	return map[string]any{"mcp_servers": map[string]any{"teamup": map[string]any{"command": "/fixture"}}}, nil
}
func (runtime *fakeRuntime) PublishAttach(_ config.Profile, bindingID string, _ CodexController) error {
	runtime.publishCalls++
	runtime.publishedBinding = bindingID
	return runtime.publishErr
}

func TestNativeManagerSpawnReplayReleaseAndAcquireExactBinding(t *testing.T) {
	manager, state, runtime := nativeManagerFixture(t)
	spawn := SpawnRequest{CommandID: testCommand, InputDigest: testDigest("spawn"), Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"}}
	created := manager.Spawn(authorizedContext(), spawn)
	projection := successfulProjection(t, created)
	if projection.NativeConversationID == nil || projection.MemberID == nil || *projection.MemberID != nativeMember || projection.ControllerState != "ready" {
		t.Fatalf("spawn projection=%+v", projection)
	}
	if replayed := manager.Spawn(authorizedContext(), spawn); replayed.Terminal != "succeeded" || runtime.launched != 1 {
		t.Fatalf("spawn replay=%+v launches=%d", replayed, runtime.launched)
	}
	if len(runtime.planes) != 1 || runtime.planes[0].bound != runtime.controllers[0] || runtime.planes[0].threadID != nativeThread {
		t.Fatalf("spawn control plane=%+v", runtime.planes)
	}
	already := MutationRequest{CommandID: "cmd_9123456789abcdefghjkmnpqrs", InputDigest: testDigest("already"), Operation: "controller.acquire", Input: operations.MutationInput{BindingID: projection.BindingID, ExpectedRevision: projection.Revision}}
	if outcome := manager.Mutate(authorizedContext(), already); outcome.Terminal != "failed" || outcome.Code != "already_acquired" || runtime.launched != 1 {
		t.Fatalf("already acquired=%+v launches=%d", outcome, runtime.launched)
	}
	waitForCodexObserver(t, runtime.controllers[0])
	runtime.controllers[0].readStatuses = []string{"idle", "active", "idle"}
	runtime.controllers[0].readCalls = 0

	release := MutationRequest{CommandID: "cmd_1123456789abcdefghjkmnpqrs", InputDigest: testDigest("release"), Operation: "controller.release", Input: operations.MutationInput{BindingID: projection.BindingID, ExpectedRevision: projection.Revision}}
	released := successfulProjection(t, manager.Mutate(authorizedContext(), release))
	if released.ControllerState != "none" || released.AttachmentState != "unknown" || runtime.controllers[0].closed != 1 || runtime.controllers[0].readCalls < 3 || runtime.lifecycles[0].drains != 1 || !runtime.planes[0].closed {
		t.Fatalf("released=%+v controller=%+v", released, runtime.controllers[0])
	}
	if replayed := manager.Mutate(authorizedContext(), release); replayed.Terminal != "succeeded" || runtime.controllers[0].closed != 1 {
		t.Fatalf("release replay=%+v close=%d", replayed, runtime.controllers[0].closed)
	}

	acquire := MutationRequest{CommandID: "cmd_2123456789abcdefghjkmnpqrs", InputDigest: testDigest("acquire"), Operation: "controller.acquire", Input: operations.MutationInput{BindingID: projection.BindingID, ExpectedRevision: released.Revision}}
	acquired := successfulProjection(t, manager.Mutate(authorizedContext(), acquire))
	if acquired.MemberID == nil || *acquired.MemberID != nativeMember || acquired.ControllerState != "ready" || runtime.launched != 2 || runtime.controllers[1].resumeCalls != 1 {
		t.Fatalf("acquired=%+v launches=%d resume=%d", acquired, runtime.launched, runtime.controllers[1].resumeCalls)
	}
	if len(runtime.planes) != 2 || runtime.planes[1].bound != runtime.controllers[1] || runtime.planes[1].threadID != nativeThread {
		t.Fatalf("acquire control plane=%+v", runtime.planes)
	}
	stored, err := state.Get(authorizedContext(), projection.BindingID)
	if err != nil || stored.NativeLocator != nativeThread || stored.ActiveCommandID != "" {
		t.Fatalf("stored=%+v err=%v", stored, err)
	}
}

func TestCodexManagerRefusesRecognizedClaudeProfileBeforeLaunch(t *testing.T) {
	manager, _, runtime := nativeManagerFixture(t)
	profile := manager.config.Profiles["default"]
	profile.Adapter = config.ClaudeAdapterID
	profile.SupportedVersion = config.ClaudePinnedVersion
	profile.Model = "haiku"
	manager.config.Profiles["default"] = profile
	outcome := manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("claude-not-routed"),
		Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
	})
	if outcome.Terminal != "failed" || outcome.Code != "unsupported_configuration" || runtime.launched != 0 {
		t.Fatalf("outcome=%+v launches=%d", outcome, runtime.launched)
	}
}

func TestCodexManagerPublishesAttachDescriptorOnlyForOptInProfile(t *testing.T) {
	manager, _, runtime := nativeManagerFixture(t)
	profile := manager.config.Profiles["default"]
	profile.AllowExternalClients = true
	manager.config.Profiles["default"] = profile
	outcome := manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("attachable-spawn"),
		Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
	})
	projection := successfulProjection(t, outcome)
	if runtime.publishCalls != 1 || runtime.publishedBinding != projection.BindingID {
		t.Fatalf("publish calls=%d binding=%q projection=%+v", runtime.publishCalls, runtime.publishedBinding, projection)
	}
}

func TestCodexManagerFailsClosedWhenAttachDescriptorCannotPublish(t *testing.T) {
	manager, _, runtime := nativeManagerFixture(t)
	profile := manager.config.Profiles["default"]
	profile.AllowExternalClients = true
	manager.config.Profiles["default"] = profile
	runtime.publishErr = errors.New("fixture publish failure")
	outcome := manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("attachable-publish-failure"),
		Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
	})
	if outcome.Terminal != "failed" || outcome.Code != "provider_unavailable" || runtime.publishCalls != 1 ||
		len(runtime.controllers) != 1 || runtime.controllers[0].closed != 1 {
		t.Fatalf("outcome=%+v publish=%d controllers=%+v", outcome, runtime.publishCalls, runtime.controllers)
	}
}

func TestAttachableCodexObserverReconcilesExternalSettingsAndTurnState(t *testing.T) {
	manager, state, runtime := nativeManagerFixture(t)
	profile := manager.config.Profiles["default"]
	profile.AllowExternalClients = true
	manager.config.Profiles["default"] = profile
	created := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("attachable-observer"), Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
	}))
	controller := runtime.controllers[0]
	waitForStoredBinding(t, state, created.BindingID, func(binding store.Binding) bool {
		controller.mu.Lock()
		waits := controller.notificationWaits
		controller.mu.Unlock()
		return waits > 0 && binding.Revision == created.Revision
	})

	controller.mu.Lock()
	controller.profile.Model = "terra"
	controller.profile.ReasoningEffort = "medium"
	controller.readStatus = "active"
	controller.mu.Unlock()
	controller.emitNotification("thread/settings/updated", map[string]any{"threadId": nativeThread})
	working := waitForStoredBinding(t, state, created.BindingID, func(binding store.Binding) bool {
		return binding.Revision > created.Revision && binding.TurnState == "working" && binding.EffectiveSettings.Model != nil && *binding.EffectiveSettings.Model == "terra"
	})
	if working.AvailabilityCode != "busy" || working.RequestedSettings.Model == nil || *working.RequestedSettings.Model != "fixture-model" ||
		working.MemberID != nativeMember || working.NativeLocator != nativeThread || working.EffectiveSettings.ReasoningEffort == nil || *working.EffectiveSettings.ReasoningEffort != "medium" {
		t.Fatalf("external drift projection=%+v", working)
	}

	controller.mu.Lock()
	controller.readStatus = "idle"
	controller.mu.Unlock()
	controller.emitNotification("turn/completed", map[string]any{"threadId": nativeThread, "turn": map[string]any{"id": nativeTurn, "status": "completed"}})
	idle := waitForStoredBinding(t, state, created.BindingID, func(binding store.Binding) bool {
		return binding.Revision > working.Revision && binding.TurnState == "idle"
	})
	if idle.AvailabilityCode != "ready" || idle.EffectiveSettings.Model == nil || *idle.EffectiveSettings.Model != "terra" {
		t.Fatalf("idle reconciliation=%+v", idle)
	}
}

func TestAttachableCodexObserverFailsUnknownThenRecoversFromStructuredRead(t *testing.T) {
	manager, state, runtime := nativeManagerFixture(t)
	profile := manager.config.Profiles["default"]
	profile.AllowExternalClients = true
	manager.config.Profiles["default"] = profile
	created := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("attachable-observer-unknown"), Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
	}))
	controller := runtime.controllers[0]
	waitForStoredBinding(t, state, created.BindingID, func(binding store.Binding) bool {
		controller.mu.Lock()
		waits := controller.notificationWaits
		controller.mu.Unlock()
		return waits > 0 && binding.Revision == created.Revision
	})

	controller.mu.Lock()
	controller.readErr = errors.New("fixture read unavailable")
	controller.mu.Unlock()
	controller.emitNotification("thread/status/changed", map[string]any{})
	unknown := waitForStoredBinding(t, state, created.BindingID, func(binding store.Binding) bool {
		return binding.Revision > created.Revision && binding.TurnState == "unknown" && binding.EffectiveSettings.Model == nil
	})
	if unknown.AvailabilityCode != "unknown" || unknown.RequestedSettings.Model == nil || *unknown.RequestedSettings.Model != "fixture-model" {
		t.Fatalf("unknown observation=%+v", unknown)
	}

	controller.mu.Lock()
	controller.readErr = nil
	controller.readStatus = "idle"
	controller.listTurns = []codex.NativeTurn{{ID: nativeTurn, Status: "completed"}}
	controller.mu.Unlock()
	controller.emitNotification("thread/status/changed", map[string]any{"threadId": nativeThread})
	recovered := waitForStoredBinding(t, state, created.BindingID, func(binding store.Binding) bool {
		return binding.Revision > unknown.Revision && binding.TurnState == "idle" && binding.EffectiveSettings.Model != nil
	})
	if recovered.AvailabilityCode != "ready" || recovered.EffectiveSettings.Model == nil || *recovered.EffectiveSettings.Model != "fixture-model" {
		t.Fatalf("recovered observation=%+v", recovered)
	}
}

func TestAttachableCodexObserverRetriesAfterConcurrentCommandReservation(t *testing.T) {
	manager, state, runtime := nativeManagerFixture(t)
	profile := manager.config.Profiles["default"]
	profile.AllowExternalClients = true
	manager.config.Profiles["default"] = profile
	created := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("attachable-observer-reservation"), Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
	}))
	controller := runtime.controllers[0]
	waitForStoredBinding(t, state, created.BindingID, func(binding store.Binding) bool {
		controller.mu.Lock()
		waits := controller.notificationWaits
		controller.mu.Unlock()
		return waits > 0 && binding.Revision == created.Revision
	})
	current, err := state.Get(authorizedContext(), created.BindingID)
	if err != nil {
		t.Fatal(err)
	}
	reserved, _, _, err := state.Reserve(authorizedContext(), store.MutationRequest{
		CommandID: "cmd_attachable_observer_reserved", InputDigest: testDigest("attachable-observer-reserved"), BindingID: created.BindingID,
		Operation: "worker.configure", ExpectedRevision: current.Revision, TargetSettings: &current.RequestedSettings,
	})
	if err != nil {
		t.Fatal(err)
	}
	controller.mu.Lock()
	controller.profile.Model = "terra"
	controller.profile.ReasoningEffort = "medium"
	controller.readStatus = "active"
	controller.mu.Unlock()
	controller.emitNotification("turn/started", map[string]any{"threadId": nativeThread, "turn": map[string]any{"id": nativeTurn, "status": "inProgress"}})
	time.Sleep(30 * time.Millisecond)
	stillReserved, err := state.Get(authorizedContext(), created.BindingID)
	if err != nil || stillReserved.ActiveCommandID != "cmd_attachable_observer_reserved" || stillReserved.Revision != reserved.Revision {
		t.Fatalf("observer disturbed reservation: %+v err=%v", stillReserved, err)
	}
	failed, err := state.Complete(authorizedContext(), "cmd_attachable_observer_reserved", "failed", store.Patch{
		FailureCode: "provider_unavailable", FailureSummary: "fixture definite no effect",
	})
	if err != nil {
		t.Fatal(err)
	}
	reconciled := waitForStoredBinding(t, state, created.BindingID, func(binding store.Binding) bool {
		return binding.Revision > failed.Revision && binding.ActiveCommandID == "" && binding.TurnState == "working" &&
			binding.EffectiveSettings.Model != nil && *binding.EffectiveSettings.Model == "terra"
	})
	if reconciled.AvailabilityCode != "busy" || reconciled.RequestedSettings.Model == nil || *reconciled.RequestedSettings.Model != "fixture-model" {
		t.Fatalf("post-reservation reconciliation=%+v", reconciled)
	}
}

func TestAttachableCodexReleaseRefusesExternalTurnAfterDrain(t *testing.T) {
	manager, state, runtime := nativeManagerFixture(t)
	profile := manager.config.Profiles["default"]
	profile.AllowExternalClients = true
	manager.config.Profiles["default"] = profile
	created := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("attachable-release-active"), Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
	}))
	controller := runtime.controllers[0]
	waitForStoredBinding(t, state, created.BindingID, func(binding store.Binding) bool {
		controller.mu.Lock()
		waits := controller.notificationWaits
		controller.mu.Unlock()
		return waits > 0 && binding.Revision == created.Revision
	})
	controller.mu.Lock()
	reads := controller.readCalls
	controller.readStatuses = append(make([]string, reads), "idle", "active")
	controller.readCalls = reads
	controller.mu.Unlock()

	outcome := manager.Mutate(authorizedContext(), MutationRequest{
		CommandID: "cmd_attachable_release_active", InputDigest: testDigest("attachable-release-active-command"), Operation: "controller.release",
		Input: operations.MutationInput{BindingID: created.BindingID, ExpectedRevision: created.Revision},
	})
	if outcome.Terminal != "failed" || outcome.Code != "turn_active" {
		t.Fatalf("release outcome=%+v", outcome)
	}
	controller.mu.Lock()
	closed := controller.closed
	controller.mu.Unlock()
	if closed != 0 || runtime.lifecycles[0].drains != 1 || runtime.planes[0].closed {
		t.Fatalf("active external turn was disturbed: closed=%d drains=%d plane_closed=%v", closed, runtime.lifecycles[0].drains, runtime.planes[0].closed)
	}
	stored, err := state.Get(authorizedContext(), created.BindingID)
	if err != nil || stored.ControllerState != "ready" || stored.ActiveCommandID != "" {
		t.Fatalf("retained binding=%+v err=%v", stored, err)
	}
}

func TestEnrollAdoptsExactConversationSettingsAndReusesLifecycle(t *testing.T) {
	manager, state, runtime := nativeManagerFixture(t)
	reference := nativeThread
	request := EnrollRequest{CommandID: testCommand, InputDigest: testDigest("enroll-success"), Input: operations.EnrollInput{HarnessID: "codex", ProfileID: "default", NativeConversationID: reference}}
	managed := successfulProjection(t, manager.Enroll(authorizedContext(), request))
	if managed.MemberID == nil || *managed.MemberID != nativeMember || managed.NativeConversationID == nil || *managed.NativeConversationID != reference || managed.ControllerState != "ready" || managed.AttachmentState != "online" {
		t.Fatalf("managed enrollment=%+v", managed)
	}
	if managed.RequestedSettings.Model == nil || *managed.RequestedSettings.Model != "native-model" || managed.RequestedSettings.ReasoningEffort == nil || *managed.RequestedSettings.ReasoningEffort != "medium" || managed.EffectiveSettings.Model == nil || *managed.EffectiveSettings.Model != "native-model" {
		t.Fatalf("native settings were not adopted: requested=%+v effective=%+v", managed.RequestedSettings, managed.EffectiveSettings)
	}
	controller := runtime.controllers[0]
	if controller.resolveCalls != 0 || controller.readCalls < 1 || controller.startCalls != 0 || controller.resumeCalls != 1 || controller.onboardingCalls != 1 {
		t.Fatalf("controller calls read=%d resolve=%d start=%d resume=%d onboarding=%d", controller.readCalls, controller.resolveCalls, controller.startCalls, controller.resumeCalls, controller.onboardingCalls)
	}
	stored, err := state.Get(authorizedContext(), managed.BindingID)
	if err != nil || stored.NativeLocator != nativeThread || stored.OriginCommandID != testCommand {
		t.Fatalf("stored enrollment=%+v err=%v", stored, err)
	}
	if replay := successfulProjection(t, manager.Enroll(authorizedContext(), request)); replay.BindingID != managed.BindingID || runtime.launched != 1 {
		t.Fatalf("replay=%+v launches=%d", replay, runtime.launched)
	}

	released := successfulProjection(t, manager.Mutate(authorizedContext(), MutationRequest{
		CommandID: "cmd_1123456789abcdefghjkmnpqrs", InputDigest: testDigest("enroll-release"), Operation: "controller.release",
		Input: operations.MutationInput{BindingID: managed.BindingID, ExpectedRevision: managed.Revision},
	}))
	reacquired := successfulProjection(t, manager.Mutate(authorizedContext(), MutationRequest{
		CommandID: "cmd_2123456789abcdefghjkmnpqrs", InputDigest: testDigest("enroll-acquire"), Operation: "controller.acquire",
		Input: operations.MutationInput{BindingID: managed.BindingID, ExpectedRevision: released.Revision},
	}))
	if reacquired.BindingID != managed.BindingID || reacquired.MemberID == nil || *reacquired.MemberID != nativeMember || runtime.controllers[1].profile.Model != "native-model" || runtime.controllers[1].profile.ReasoningEffort != "medium" {
		t.Fatalf("reacquired=%+v controller=%+v", reacquired, runtime.controllers[1].profile)
	}
}

func TestEnrollBusyReleasesReservationForExplicitRetry(t *testing.T) {
	manager, state, runtime := nativeManagerFixture(t)
	reference := nativeThread
	runtime.controllers = []*fakeNativeController{{resumeErr: &codex.ControllerError{
		Kind: codex.ErrorBusy, Method: "thread/resume", Message: "thread already has an active writer", DefiniteNoEffect: true,
	}}}
	first := EnrollRequest{CommandID: testCommand, InputDigest: testDigest("enroll-busy"), Input: operations.EnrollInput{HarnessID: "codex", ProfileID: "default", NativeConversationID: reference}}
	outcome := manager.Enroll(authorizedContext(), first)
	if outcome.Terminal != "failed" || outcome.Code != "busy" {
		t.Fatalf("busy enrollment=%+v", outcome)
	}
	failed, err := state.GetByOrigin(authorizedContext(), testCommand)
	if err != nil || failed.NativeLocator != "" || failed.Projection().NativeConversationID != nil {
		t.Fatalf("failed reservation retained identity: binding=%+v err=%v", failed, err)
	}

	second := EnrollRequest{CommandID: "cmd_3123456789abcdefghjkmnpqrs", InputDigest: testDigest("enroll-retry"), Input: operations.EnrollInput{HarnessID: "codex", ProfileID: "default", NativeConversationID: reference}}
	managed := successfulProjection(t, manager.Enroll(authorizedContext(), second))
	if managed.NativeConversationID == nil || *managed.NativeConversationID != reference || runtime.launched != 2 {
		t.Fatalf("retry=%+v launches=%d", managed, runtime.launched)
	}
}

func TestEnrollUncertainResumeRetainsIdentityAndDoesNotRetry(t *testing.T) {
	manager, state, runtime := nativeManagerFixture(t)
	reference := nativeThread
	runtime.controllers = []*fakeNativeController{{resumeErr: &codex.ControllerError{
		Kind: codex.ErrorTransport, Method: "thread/resume", Message: "response was lost", OutcomeUnknown: true,
	}}}
	request := EnrollRequest{CommandID: testCommand, InputDigest: testDigest("enroll-uncertain-resume"), Input: operations.EnrollInput{HarnessID: "codex", ProfileID: "default", NativeConversationID: reference}}
	first := manager.Enroll(authorizedContext(), request)
	if first.Terminal != "outcome_unknown" || first.Code != "state_unknown" || runtime.controllers[0].resumeCalls != 1 || runtime.controllers[0].onboardingCalls != 0 {
		t.Fatalf("uncertain enrollment=%+v controller=%+v", first, runtime.controllers[0])
	}
	binding, err := state.GetByOrigin(authorizedContext(), testCommand)
	if err != nil || binding.NativeLocator != nativeThread || binding.Projection().NativeConversationID == nil || *binding.Projection().NativeConversationID != reference || binding.ControllerState != "unknown" {
		t.Fatalf("uncertain binding=%+v err=%v", binding, err)
	}
	if replay := manager.Enroll(authorizedContext(), request); replay.Terminal != "outcome_unknown" || runtime.launched != 1 {
		t.Fatalf("same-command replay=%+v launches=%d", replay, runtime.launched)
	}

	other := EnrollRequest{CommandID: "cmd_4123456789abcdefghjkmnpqrs", InputDigest: testDigest("enroll-uncertain-conflict"), Input: operations.EnrollInput{HarnessID: "codex", ProfileID: "default", NativeConversationID: reference}}
	conflict := manager.Enroll(authorizedContext(), other)
	if conflict.Terminal != "failed" || conflict.Code != "context_mismatch" || runtime.launched != 1 {
		t.Fatalf("conflicting enrollment=%+v launches=%d", conflict, runtime.launched)
	}
}

func TestEnrollMissingReferenceHasNoBindingOrNativeEffect(t *testing.T) {
	manager, state, runtime := nativeManagerFixture(t)
	reference := nativeThread
	runtime.controllers = []*fakeNativeController{{readErr: &codex.ControllerError{Kind: codex.ErrorRPC, Method: "thread/read", Code: -32600, Message: "thread not found", DefiniteNoEffect: true}}}
	request := EnrollRequest{CommandID: testCommand, InputDigest: testDigest("enroll-missing"), Input: operations.EnrollInput{HarnessID: "codex", ProfileID: "default", NativeConversationID: reference}}
	outcome := manager.Enroll(authorizedContext(), request)
	if outcome.Terminal != "failed" || outcome.Code != "context_mismatch" || runtime.controllers[0].resumeCalls != 0 || runtime.controllers[0].onboardingCalls != 0 {
		t.Fatalf("missing enrollment=%+v controller=%+v", outcome, runtime.controllers[0])
	}
	if _, err := state.GetByOrigin(authorizedContext(), testCommand); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("pre-effect failure created binding: %v", err)
	}
}

func TestEnrollMalformedCodexIDFailsBeforeNativeLaunch(t *testing.T) {
	manager, state, runtime := nativeManagerFixture(t)
	request := EnrollRequest{CommandID: testCommand, InputDigest: testDigest("enroll-malformed"), Input: operations.EnrollInput{HarnessID: "codex", ProfileID: "default", NativeConversationID: "not-a-codex-thread"}}
	outcome := manager.Enroll(authorizedContext(), request)
	if outcome.Terminal != "failed" || outcome.Code != "context_mismatch" || runtime.launched != 0 {
		t.Fatalf("malformed enrollment=%+v launches=%d", outcome, runtime.launched)
	}
	if _, err := state.GetByOrigin(authorizedContext(), testCommand); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("malformed enrollment created binding: %v", err)
	}
}

func TestNativeManagerDoesNotReplayUncertainThreadStart(t *testing.T) {
	uncertain := &codex.ControllerError{Kind: codex.ErrorTransport, Method: "thread/start", Message: "lost response", OutcomeUnknown: true}
	manager, state, runtime := nativeManagerFixture(t)
	runtime.controllers = []*fakeNativeController{{startErr: uncertain}}
	request := SpawnRequest{CommandID: testCommand, InputDigest: testDigest("unknown"), Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"}}
	first := manager.Spawn(authorizedContext(), request)
	if first.Terminal != "outcome_unknown" || first.Code != "state_unknown" || runtime.launched != 1 {
		t.Fatalf("first=%+v launches=%d", first, runtime.launched)
	}
	second := manager.Spawn(authorizedContext(), request)
	if second.Terminal != "outcome_unknown" || runtime.launched != 1 {
		t.Fatalf("replay=%+v launches=%d", second, runtime.launched)
	}
	binding, err := state.GetByOrigin(authorizedContext(), request.CommandID)
	if err != nil || binding.ControllerState != "unknown" || binding.ActiveCommandID != "" {
		t.Fatalf("binding=%+v err=%v", binding, err)
	}
}

func TestSpawnPersistsNativeIdentityBeforeProxyConnection(t *testing.T) {
	manager, state, runtime := nativeManagerFixture(t)
	runtime.lifecycles = []*fakeEvidence{{waitErr: errors.New("proxy did not connect")}}
	request := SpawnRequest{CommandID: testCommand, InputDigest: testDigest("proxy-failure"), Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"}}
	outcome := manager.Spawn(authorizedContext(), request)
	if outcome.Terminal != "failed" || outcome.Code != "provider_unavailable" {
		t.Fatalf("outcome=%+v", outcome)
	}
	binding, err := state.GetByOrigin(authorizedContext(), request.CommandID)
	if err != nil || binding.NativeLocator != nativeThread || binding.SubjectNamespace != codexSubjectNamespace {
		t.Fatalf("binding=%+v err=%v", binding, err)
	}
	journal, found, err := state.Journal(authorizedContext(), request.CommandID)
	if err != nil || !found || journal.Phase != "terminal" || journal.Terminal != "failed" {
		t.Fatalf("journal=%+v found=%v err=%v", journal, found, err)
	}
}

func TestSpawnPersistsReturnedIdentityAfterCallerCancellation(t *testing.T) {
	manager, state, runtime := nativeManagerFixture(t)
	ctx, cancel := context.WithCancel(authorizedContext())
	runtime.controllers = []*fakeNativeController{{afterStart: cancel}}
	runtime.lifecycles = []*fakeEvidence{{waitForContext: true}}
	request := SpawnRequest{CommandID: testCommand, InputDigest: testDigest("cancel-after-start"), Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"}}
	outcome := manager.Spawn(ctx, request)
	if outcome.Terminal != "failed" || outcome.Code != "provider_unavailable" {
		t.Fatalf("outcome=%+v", outcome)
	}
	binding, err := state.GetByOrigin(authorizedContext(), request.CommandID)
	if err != nil || binding.NativeLocator != nativeThread || binding.SubjectNamespace != codexSubjectNamespace {
		t.Fatalf("cancelled locator persistence: binding=%+v err=%v", binding, err)
	}
}

func TestSpawnTerminalCommitSurvivesCallerCancellation(t *testing.T) {
	manager, state, runtime := nativeManagerFixture(t)
	ctx, cancel := context.WithCancel(authorizedContext())
	runtime.controllers = []*fakeNativeController{{afterRead: cancel}}
	request := SpawnRequest{CommandID: testCommand, InputDigest: testDigest("cancel-before-complete"), Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"}}
	outcome := manager.Spawn(ctx, request)
	projection := successfulProjection(t, outcome)
	stored, err := state.Get(authorizedContext(), projection.BindingID)
	journal, found, journalErr := state.Journal(authorizedContext(), request.CommandID)
	if err != nil || journalErr != nil || !found || stored.ControllerState != "ready" || journal.Terminal != "succeeded" || !journal.ReportPending {
		t.Fatalf("detached terminal commit: stored=%+v journal=%+v found=%v errors=(%v,%v)", stored, journal, found, err, journalErr)
	}
}

func TestAcquireTerminalCommitSurvivesCallerCancellation(t *testing.T) {
	manager, state, runtime := nativeManagerFixture(t)
	managed := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{CommandID: testCommand, InputDigest: testDigest("acquire-cancel-spawn"), Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"}}))
	released := successfulProjection(t, manager.Mutate(authorizedContext(), MutationRequest{CommandID: "cmd_acquire_cancel_release_12345", InputDigest: testDigest("acquire-cancel-release"), Operation: "controller.release", Input: operations.MutationInput{BindingID: managed.BindingID, ExpectedRevision: managed.Revision}}))
	ctx, cancel := context.WithCancel(authorizedContext())
	runtime.controllers = append(runtime.controllers, &fakeNativeController{afterRead: cancel})
	commandID := "cmd_acquire_cancel_commit_123456"
	outcome := manager.Mutate(ctx, MutationRequest{CommandID: commandID, InputDigest: testDigest("acquire-cancel-commit"), Operation: "controller.acquire", Input: operations.MutationInput{BindingID: managed.BindingID, ExpectedRevision: released.Revision}})
	projection := successfulProjection(t, outcome)
	journal, found, err := state.Journal(authorizedContext(), commandID)
	if err != nil || !found || projection.BindingID != managed.BindingID || projection.MemberID == nil || *projection.MemberID != nativeMember || journal.Terminal != "succeeded" || !journal.ReportPending {
		t.Fatalf("detached acquire commit: projection=%+v journal=%+v found=%v err=%v", projection, journal, found, err)
	}
}

func TestReleaseTerminalCommitSurvivesCallerCancellation(t *testing.T) {
	manager, state, runtime := nativeManagerFixture(t)
	managed := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{CommandID: testCommand, InputDigest: testDigest("release-cancel-spawn"), Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"}}))
	ctx, cancel := context.WithCancel(authorizedContext())
	runtime.controllers[0].afterClose = cancel
	commandID := "cmd_release_cancel_commit_123456"
	outcome := manager.Mutate(ctx, MutationRequest{CommandID: commandID, InputDigest: testDigest("release-cancel-commit"), Operation: "controller.release", Input: operations.MutationInput{BindingID: managed.BindingID, ExpectedRevision: managed.Revision}})
	projection := successfulProjection(t, outcome)
	journal, found, err := state.Journal(authorizedContext(), commandID)
	if err != nil || !found || projection.ControllerState != "none" || journal.Terminal != "succeeded" || !journal.ReportPending {
		t.Fatalf("detached release commit: projection=%+v journal=%+v found=%v err=%v", projection, journal, found, err)
	}
}

func TestNativeStartAndResumeHonorCallerDeadline(t *testing.T) {
	t.Run("start", func(t *testing.T) {
		manager, _, runtime := nativeManagerFixture(t)
		runtime.controllers = []*fakeNativeController{{startWait: true}}
		ctx, cancel := context.WithTimeout(authorizedContext(), 250*time.Millisecond)
		defer cancel()
		started := time.Now()
		outcome := manager.Spawn(ctx, SpawnRequest{CommandID: testCommand, InputDigest: testDigest("start-deadline"), Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"}})
		if time.Since(started) > time.Second || outcome.Terminal != "outcome_unknown" || outcome.Code != "state_unknown" {
			t.Fatalf("duration=%s outcome=%+v", time.Since(started), outcome)
		}
	})
	t.Run("resume", func(t *testing.T) {
		manager, _, runtime := nativeManagerFixture(t)
		managed := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{CommandID: testCommand, InputDigest: testDigest("resume-deadline-spawn"), Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"}}))
		released := successfulProjection(t, manager.Mutate(authorizedContext(), MutationRequest{CommandID: "cmd_resume_deadline_release_12345", InputDigest: testDigest("resume-deadline-release"), Operation: "controller.release", Input: operations.MutationInput{BindingID: managed.BindingID, ExpectedRevision: managed.Revision}}))
		runtime.controllers = append(runtime.controllers, &fakeNativeController{resumeWait: true})
		ctx, cancel := context.WithTimeout(authorizedContext(), 250*time.Millisecond)
		defer cancel()
		started := time.Now()
		outcome := manager.Mutate(ctx, MutationRequest{CommandID: "cmd_resume_deadline_acquire_12345", InputDigest: testDigest("resume-deadline-acquire"), Operation: "controller.acquire", Input: operations.MutationInput{BindingID: managed.BindingID, ExpectedRevision: released.Revision}})
		if time.Since(started) > time.Second || outcome.Terminal != "outcome_unknown" || outcome.Code != "state_unknown" {
			t.Fatalf("duration=%s outcome=%+v", time.Since(started), outcome)
		}
	})
}

func TestSpawnProxyWaitHonorsCallerDeadline(t *testing.T) {
	manager, state, runtime := nativeManagerFixture(t)
	runtime.lifecycles = []*fakeEvidence{{waitForContext: true}}
	request := SpawnRequest{CommandID: testCommand, InputDigest: testDigest("proxy-timeout"), Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"}}
	ctx, cancel := context.WithTimeout(authorizedContext(), 250*time.Millisecond)
	defer cancel()
	started := time.Now()
	outcome := manager.Spawn(ctx, request)
	if time.Since(started) > time.Second || outcome.Terminal != "failed" || outcome.Code != "provider_unavailable" {
		t.Fatalf("duration=%s outcome=%+v", time.Since(started), outcome)
	}
	binding, err := state.GetByOrigin(authorizedContext(), request.CommandID)
	if err != nil || binding.NativeLocator != nativeThread {
		t.Fatalf("binding=%+v err=%v", binding, err)
	}
}

func TestAcquireMapsOnlyPinnedActiveWriterToBusy(t *testing.T) {
	manager, state, runtime := nativeManagerFixture(t)
	spawn := SpawnRequest{CommandID: testCommand, InputDigest: testDigest("busy-spawn"), Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"}}
	managed := successfulProjection(t, manager.Spawn(authorizedContext(), spawn))
	release := MutationRequest{CommandID: "cmd_5123456789abcdefghjkmnpqrs", InputDigest: testDigest("busy-release"), Operation: "controller.release", Input: operations.MutationInput{BindingID: managed.BindingID, ExpectedRevision: managed.Revision}}
	released := successfulProjection(t, manager.Mutate(authorizedContext(), release))
	runtime.controllers = append(runtime.controllers, &fakeNativeController{resumeErr: &codex.ControllerError{
		Kind: codex.ErrorBusy, Method: "thread/resume", Message: "thread already has an active writer", DefiniteNoEffect: true,
	}})
	request := MutationRequest{CommandID: "cmd_6123456789abcdefghjkmnpqrs", InputDigest: testDigest("busy-acquire"), Operation: "controller.acquire", Input: operations.MutationInput{BindingID: managed.BindingID, ExpectedRevision: released.Revision}}
	outcome := manager.Mutate(authorizedContext(), request)
	if outcome.Terminal != "failed" || outcome.Code != "busy" || runtime.launched != 2 {
		t.Fatalf("busy outcome=%+v launches=%d", outcome, runtime.launched)
	}
	if replay := manager.Mutate(authorizedContext(), request); replay.Terminal != "failed" || replay.Code != "busy" || runtime.launched != 2 {
		t.Fatalf("busy replay=%+v launches=%d", replay, runtime.launched)
	}
	stored, err := state.Get(authorizedContext(), managed.BindingID)
	if err != nil || stored.AvailabilityCode != "busy" || stored.ConversationState != "available" {
		t.Fatalf("busy projection=%+v err=%v", stored, err)
	}
}

func TestAcquireProjectsAuthenticationFailureWithoutReplacingIdentity(t *testing.T) {
	manager, state, runtime := nativeManagerFixture(t)
	spawn := SpawnRequest{CommandID: testCommand, InputDigest: testDigest("auth-spawn"), Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"}}
	managed := successfulProjection(t, manager.Spawn(authorizedContext(), spawn))
	release := MutationRequest{CommandID: "cmd_auth_release_123456789abcdefgh", InputDigest: testDigest("auth-release"), Operation: "controller.release", Input: operations.MutationInput{BindingID: managed.BindingID, ExpectedRevision: managed.Revision}}
	released := successfulProjection(t, manager.Mutate(authorizedContext(), release))
	runtime.controllers = append(runtime.controllers, &fakeNativeController{preflightErr: &codex.PreflightError{Code: codex.PreflightAuthRequired, Summary: "login required"}})
	acquire := MutationRequest{CommandID: "cmd_auth_acquire_123456789abcdefgh", InputDigest: testDigest("auth-acquire"), Operation: "controller.acquire", Input: operations.MutationInput{BindingID: managed.BindingID, ExpectedRevision: released.Revision}}
	outcome := manager.Mutate(authorizedContext(), acquire)
	if outcome.Terminal != "failed" || outcome.Code != "auth_required" {
		t.Fatalf("auth outcome=%+v", outcome)
	}
	stored, err := state.Get(authorizedContext(), managed.BindingID)
	if err != nil || stored.AvailabilityCode != "auth_required" || stored.ConversationState != "unavailable" || stored.NativeLocator != nativeThread || stored.MemberID != nativeMember {
		t.Fatalf("auth projection=%+v err=%v", stored, err)
	}
	retry := MutationRequest{CommandID: "cmd_auth_retry_123456789abcdefghjk", InputDigest: testDigest("auth-retry"), Operation: "controller.acquire", Input: operations.MutationInput{BindingID: managed.BindingID, ExpectedRevision: stored.Revision}}
	recovered := successfulProjection(t, manager.Mutate(authorizedContext(), retry))
	if recovered.BindingID != managed.BindingID || recovered.MemberID == nil || *recovered.MemberID != nativeMember || recovered.ConversationState != "available" {
		t.Fatalf("auth recovery=%+v", recovered)
	}
}

func TestUnexpectedControllerExitBecomesExplicitlyAcquirable(t *testing.T) {
	manager, state, runtime := nativeManagerFixture(t)
	spawn := SpawnRequest{CommandID: testCommand, InputDigest: testDigest("exit-spawn"), Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"}}
	managed := successfulProjection(t, manager.Spawn(authorizedContext(), spawn))
	runtime.controllers[0].crash()
	deadline := time.Now().Add(time.Second)
	var exited store.Binding
	for time.Now().Before(deadline) {
		var err error
		exited, err = state.Get(authorizedContext(), managed.BindingID)
		if err != nil {
			t.Fatal(err)
		}
		if exited.ControllerState == "none" {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if exited.ControllerState != "none" || exited.TurnState != "idle" || exited.AttachmentState != "unknown" || exited.AvailabilityCode != "unknown" || exited.MemberID != nativeMember || exited.NativeLocator != nativeThread || exited.LastFailure == nil || exited.LastFailure.Code != "controller_exited" {
		t.Fatalf("exit projection=%+v", exited)
	}
	acquire := MutationRequest{CommandID: "cmd_exit_acquire_123456789abcdef", InputDigest: testDigest("exit-acquire"), Operation: "controller.acquire", Input: operations.MutationInput{BindingID: managed.BindingID, ExpectedRevision: exited.Revision}}
	recovered := successfulProjection(t, manager.Mutate(authorizedContext(), acquire))
	if recovered.BindingID != managed.BindingID || recovered.MemberID == nil || *recovered.MemberID != nativeMember || recovered.ControllerState != "ready" || runtime.launched != 2 {
		t.Fatalf("recovered=%+v launches=%d", recovered, runtime.launched)
	}
}

func TestUnexpectedControllerExitReconcilesLatestRevisionAfterRetainingMutation(t *testing.T) {
	manager, state, runtime := nativeManagerFixture(t)
	spawn := SpawnRequest{CommandID: testCommand, InputDigest: testDigest("exit-reserved-spawn"), Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"}}
	managed := successfulProjection(t, manager.Spawn(authorizedContext(), spawn))
	reserved, _, _, err := state.Reserve(authorizedContext(), store.MutationRequest{
		CommandID: "cmd_exit_reserved_release", InputDigest: testDigest("exit-reserved-release"),
		BindingID: managed.BindingID, Operation: "controller.release", ExpectedRevision: managed.Revision,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Done may race any point in a retaining operation. The observer must not
	// overwrite its reservation, and it must not give up on the stale revision.
	runtime.controllers[0].crash()
	time.Sleep(20 * time.Millisecond)
	during, err := state.Get(authorizedContext(), managed.BindingID)
	if err != nil || during.ActiveCommandID != "cmd_exit_reserved_release" || during.Revision != reserved.Revision {
		t.Fatalf("reserved state overwritten: %+v err=%v", during, err)
	}
	terminal, err := state.Complete(authorizedContext(), "cmd_exit_reserved_release", "failed", store.Patch{FailureCode: "turn_active", FailureSummary: "definite no effect"})
	if err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(time.Second)
	var exited store.Binding
	for time.Now().Before(deadline) {
		exited, err = state.Get(authorizedContext(), managed.BindingID)
		if err != nil {
			t.Fatal(err)
		}
		if exited.ControllerState == "none" {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if exited.ControllerState != "none" || exited.Revision != terminal.Revision+1 || exited.ActiveCommandID != "" || exited.LastFailure == nil || exited.LastFailure.Code != "controller_exited" {
		t.Fatalf("latest revision was not reconciled: terminal=%+v exited=%+v", terminal, exited)
	}
}

func TestRegularReleaseDoesNotTreatNoPeerAsGracefulDrain(t *testing.T) {
	manager, state, runtime := nativeManagerFixture(t)
	spawn := SpawnRequest{CommandID: testCommand, InputDigest: testDigest("drain-spawn"), Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"}}
	managed := successfulProjection(t, manager.Spawn(authorizedContext(), spawn))
	runtime.lifecycles[0].drainResult = &codexproxy.DrainResult{Outcome: codexproxy.DrainOutcomeNoPeer}
	release := MutationRequest{CommandID: "cmd_7123456789abcdefghjkmnpqrs", InputDigest: testDigest("drain-release"), Operation: "controller.release", Input: operations.MutationInput{BindingID: managed.BindingID, ExpectedRevision: managed.Revision}}
	outcome := manager.Mutate(authorizedContext(), release)
	if outcome.Terminal != "outcome_unknown" || outcome.Code != "state_unknown" || runtime.controllers[0].closed != 0 {
		t.Fatalf("release=%+v closed=%d", outcome, runtime.controllers[0].closed)
	}
	manager.mu.Lock()
	control := manager.controls[managed.BindingID]
	manager.mu.Unlock()
	stored, err := state.Get(authorizedContext(), managed.BindingID)
	if control == nil || err != nil || stored.ControllerState != "unknown" || stored.ActiveCommandID != "" {
		t.Fatalf("control=%v stored=%+v err=%v", control != nil, stored, err)
	}
}

func TestReleaseDrainHonorsDeadlineAndRetainsController(t *testing.T) {
	manager, state, runtime := nativeManagerFixture(t)
	spawn := SpawnRequest{CommandID: testCommand, InputDigest: testDigest("drain-timeout-spawn"), Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"}}
	managed := successfulProjection(t, manager.Spawn(authorizedContext(), spawn))
	runtime.lifecycles[0].drainWaitForContext = true
	release := MutationRequest{CommandID: "cmd_drain_timeout_123456789abcdef", InputDigest: testDigest("drain-timeout"), Operation: "controller.release", Input: operations.MutationInput{BindingID: managed.BindingID, ExpectedRevision: managed.Revision}}
	// Leave enough budget for the race-instrumented SQLite reservation and
	// drain-boundary write. The timeout is meant to expire inside Drain, not
	// before the operation reaches that boundary.
	ctx, cancel := context.WithTimeout(authorizedContext(), 250*time.Millisecond)
	defer cancel()
	started := time.Now()
	outcome := manager.Mutate(ctx, release)
	if time.Since(started) > time.Second || outcome.Terminal != "outcome_unknown" || outcome.Code != "state_unknown" || runtime.controllers[0].closed != 0 || runtime.lifecycles[0].drains != 1 {
		t.Fatalf("duration=%s outcome=%+v closed=%d", time.Since(started), outcome, runtime.controllers[0].closed)
	}
	stored, err := state.Get(authorizedContext(), managed.BindingID)
	manager.mu.Lock()
	control := manager.controls[managed.BindingID]
	manager.mu.Unlock()
	if err != nil || control == nil || stored.ControllerState != "unknown" || stored.AvailabilityCode != "unknown" {
		t.Fatalf("stored=%+v control=%v err=%v", stored, control != nil, err)
	}
}

func TestRestartReconciliationNeverPromptsAndUsesRecordedEvidence(t *testing.T) {
	manager, state, runtime := nativeManagerFixture(t)
	spawn := SpawnRequest{CommandID: testCommand, InputDigest: testDigest("restart-spawn"), Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"}}
	managed := successfulProjection(t, manager.Spawn(authorizedContext(), spawn))
	if _, _, _, err := state.Reserve(authorizedContext(), store.MutationRequest{
		CommandID: "cmd_3123456789abcdefghjkmnpqrs", InputDigest: testDigest("restart-release"),
		BindingID: managed.BindingID, Operation: "controller.release", ExpectedRevision: managed.Revision,
	}); err != nil {
		t.Fatal(err)
	}
	if err := manager.CloseOwned(authorizedContext()); err != nil {
		t.Fatal(err)
	}
	profile := manager.config.Profiles["default"]
	snapshot, err := encodeProfileSnapshot(profile, nativeAccount)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err = state.CreateSpawn(authorizedContext(), store.SpawnRequest{
		CommandID: "cmd_4123456789abcdefghjkmnpqrs", InputDigest: testDigest("restart-reserved"),
		ProfileID: "default", AdapterID: config.CodexAdapterID, AdapterVersion: config.CodexPinnedVersion,
		SubjectNamespace: codexSubjectNamespace, ProfileSnapshot: snapshot,
	}); err != nil {
		t.Fatal(err)
	}
	recoveredCommand := "cmd_8123456789abcdefghjkmnpqrs"
	recoveredBinding, _, _, err := state.CreateSpawn(authorizedContext(), store.SpawnRequest{
		CommandID: recoveredCommand, InputDigest: testDigest("restart-recovered"),
		ProfileID: "default", AdapterID: config.CodexAdapterID, AdapterVersion: config.CodexPinnedVersion,
		SubjectNamespace: codexSubjectNamespace, ProfileSnapshot: snapshot,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = state.Advance(authorizedContext(), recoveredCommand, "reserved", "thread_start_requested"); err != nil {
		t.Fatal(err)
	}
	if err = state.SetNativeIdentity(authorizedContext(), recoveredCommand, codexSubjectNamespace, nativeThread2); err != nil {
		t.Fatal(err)
	}
	correlation := "teamup-onboarding:" + recoveredCommand
	if err = state.RecordCorrelation(authorizedContext(), recoveredCommand, "native_identity_recorded", "onboarding_requested", correlation); err != nil {
		t.Fatal(err)
	}
	if err = state.RecordMemberEvidence(authorizedContext(), recoveredCommand, nativeMember2); err != nil {
		t.Fatal(err)
	}
	runtime.controllers = append(runtime.controllers, &fakeNativeController{threadID: nativeThread2, correlation: correlation})
	if err = manager.ReconcileRestart(authorizedContext()); err != nil {
		t.Fatal(err)
	}
	if runtime.launched != 2 || runtime.controllers[1].resumeCalls != 0 || runtime.controllers[1].readCalls != 1 || runtime.controllers[1].onboardingCalls != 0 || runtime.controllers[1].closed != 1 {
		t.Fatalf("restart reconciliation launches=%d controller=%+v", runtime.launched, runtime.controllers[1])
	}
	released, err := state.Get(authorizedContext(), managed.BindingID)
	// The fake's exact process record proves exit independently of handback.
	if err != nil || released.ControllerState != "none" || released.TurnState != "idle" {
		t.Fatalf("released=%+v err=%v", released, err)
	}
	failed, err := state.GetByOrigin(authorizedContext(), "cmd_4123456789abcdefghjkmnpqrs")
	if err != nil || failed.BindingState != "failed" || failed.ControllerState != "none" {
		t.Fatalf("pre-effect spawn=%+v err=%v", failed, err)
	}
	recovered, err := state.Get(authorizedContext(), recoveredBinding.ID)
	if err != nil || recovered.BindingState != "managed" || recovered.ConversationState != "available" || recovered.ControllerState != "none" || recovered.TurnState != "idle" || recovered.AttachmentState != "unknown" || recovered.MemberID != nativeMember2 || recovered.NativeLocator != nativeThread2 {
		t.Fatalf("recovered spawn=%+v err=%v", recovered, err)
	}
	recoveredJournal, found, err := state.Journal(authorizedContext(), recoveredCommand)
	if err != nil || !found || recoveredJournal.Terminal != "succeeded" || !recoveredJournal.ReportPending {
		t.Fatalf("recovered journal=%+v found=%v err=%v", recoveredJournal, found, err)
	}
}

func TestRestartReconcilesAttachedEnrollmentAndReleasesReservedIdentity(t *testing.T) {
	manager, state, runtime := nativeManagerFixture(t)
	profile := manager.config.Profiles["default"]
	profile.Model = "native-model"
	profile.ReasoningEffort = "medium"
	snapshot, err := encodeProfileSnapshot(profile, nativeAccount)
	if err != nil {
		t.Fatal(err)
	}
	settings := requestedSettings(profile, nativeAccount)
	attachedCommand := "cmd_4123456789abcdefghjkmnpqrs"
	attached, _, _, err := state.CreateEnroll(authorizedContext(), store.EnrollRequest{
		CommandID: attachedCommand, InputDigest: testDigest("restart-attached-enroll"), ProfileID: "default",
		AdapterID: codex.AdapterID, AdapterVersion: config.CodexPinnedVersion, SubjectNamespace: codex.SubjectNamespace,
		ProfileSnapshot: snapshot, NativeLocator: nativeThread, RequestedSettings: settings,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = state.Advance(authorizedContext(), attachedCommand, "reserved", "resume_requested"); err != nil {
		t.Fatal(err)
	}
	if err = state.Advance(authorizedContext(), attachedCommand, "resume_requested", "resume_observed"); err != nil {
		t.Fatal(err)
	}
	correlation := "teamup-onboarding:" + attachedCommand
	if err = state.RecordCorrelation(authorizedContext(), attachedCommand, "resume_observed", "onboarding_requested", correlation); err != nil {
		t.Fatal(err)
	}
	if err = state.RecordMemberEvidence(authorizedContext(), attachedCommand, nativeMember); err != nil {
		t.Fatal(err)
	}
	reservedCommand := "cmd_5123456789abcdefghjkmnpqrs"
	_, _, _, err = state.CreateEnroll(authorizedContext(), store.EnrollRequest{
		CommandID: reservedCommand, InputDigest: testDigest("restart-reserved-enroll"), ProfileID: "default",
		AdapterID: codex.AdapterID, AdapterVersion: config.CodexPinnedVersion, SubjectNamespace: codex.SubjectNamespace,
		ProfileSnapshot: snapshot, NativeLocator: nativeThread2, RequestedSettings: settings,
	})
	if err != nil {
		t.Fatal(err)
	}
	runtime.controllers = []*fakeNativeController{{threadID: nativeThread, correlation: correlation}}
	if err = manager.ReconcileRestart(authorizedContext()); err != nil {
		t.Fatal(err)
	}
	recovered, err := state.Get(authorizedContext(), attached.ID)
	if err != nil || recovered.BindingState != "managed" || recovered.NativeLocator != nativeThread || recovered.MemberID != nativeMember || recovered.ControllerState != "none" || recovered.AttachmentState != "unknown" {
		t.Fatalf("recovered enrollment=%+v err=%v", recovered, err)
	}
	reserved, err := state.GetByOrigin(authorizedContext(), reservedCommand)
	if err != nil || reserved.BindingState != "failed" || reserved.NativeLocator != "" || reserved.Projection().NativeConversationID != nil {
		t.Fatalf("reserved enrollment=%+v err=%v", reserved, err)
	}
	retry := store.EnrollRequest{
		CommandID: "cmd_6123456789abcdefghjkmnpqrs", InputDigest: testDigest("restart-reserved-retry"), ProfileID: "default",
		AdapterID: codex.AdapterID, AdapterVersion: config.CodexPinnedVersion, SubjectNamespace: codex.SubjectNamespace,
		ProfileSnapshot: snapshot, NativeLocator: nativeThread2, RequestedSettings: settings,
	}
	if _, _, replay, retryErr := state.CreateEnroll(authorizedContext(), retry); retryErr != nil || replay {
		t.Fatalf("reserved identity retry replay=%v err=%v", replay, retryErr)
	}
}

func nativeManagerFixture(t *testing.T) (*NativeManager, *store.Store, *fakeRuntime) {
	t.Helper()
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	state, err := store.Open(authorizedContext(), filepath.Join(directory, "state.sqlite3"), "prj_0123456789abcdefghjkmnpqrs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { state.Close() })
	workspace := t.TempDir()
	document := config.Document{FormatVersion: config.FormatVersion, StatePath: filepath.Join(directory, "state.sqlite3"), Profiles: map[string]config.Profile{
		"default": {Adapter: config.CodexAdapterID, SupportedVersion: config.CodexPinnedVersion, Workspace: workspace, Model: "fixture-model", ReasoningEffort: "low", Sandbox: "danger-full-access", ApprovalPolicy: "never"},
	}}
	runtime := &fakeRuntime{}
	manager, err := NewNativeManager(state, document, runtime)
	if err != nil {
		t.Fatal(err)
	}
	manager.SetControlOwnerClient(newFakeControlOwnerClient())
	manager.processObserver = processObserverFixture(t)
	runtime.onLaunch = fakeProcessLauncher(t, manager)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(authorizedContext(), time.Second)
		defer cancel()
		_ = manager.CloseOwned(ctx)
	})
	return manager, state, runtime
}

func successfulProjection(t *testing.T, outcome service.Outcome) store.PublicBinding {
	t.Helper()
	if outcome.Terminal != "succeeded" {
		t.Fatalf("outcome=%+v", outcome)
	}
	projection, ok := outcome.Result.(store.PublicBinding)
	if !ok {
		t.Fatalf("result type=%T value=%+v", outcome.Result, outcome.Result)
	}
	return projection
}

func waitForStoredBinding(t *testing.T, state *store.Store, bindingID string, predicate func(store.Binding) bool) store.Binding {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		binding, err := state.Get(authorizedContext(), bindingID)
		if err == nil && predicate(binding) {
			return binding
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for binding %s: binding=%+v err=%v", bindingID, binding, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func testDigest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

// Every room effect of a spawn carries the dispatch authority of the spawn
// itself: the registration, its confirmation, the ownership claim and the
// managed context the connector later presents.
func TestSpawnCarriesItsDispatchAuthorityOnEveryRoomEffect(t *testing.T) {
	manager, _, runtime := nativeManagerFixture(t)
	owners := manager.owners.(*fakeControlOwnerClient)
	outcome := manager.Spawn(store.WithCoreAuthority(context.Background(), 7), SpawnRequest{CommandID: testCommand, InputDigest: testDigest("authority-everywhere"),
		Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"}})
	successfulProjection(t, outcome)
	want := teamup.EffectAuthority{CommandID: testCommand, Epoch: 7}
	if len(owners.registerRequests) < 2 {
		t.Fatalf("registrations = %+v", owners.registerRequests)
	}
	modes := map[string]bool{}
	for _, request := range owners.registerRequests {
		modes[request.Mode] = true
		if request.EffectAuthority != want {
			t.Fatalf("%s registration carried %+v, want %+v", request.Mode, request.EffectAuthority, want)
		}
	}
	if !modes["new"] || !modes["confirm"] {
		t.Fatalf("registration modes = %v", modes)
	}
	if len(owners.claimRequests) != 1 || owners.claimRequests[0].EffectAuthority != want {
		t.Fatalf("claims = %+v", owners.claimRequests)
	}
	if len(runtime.planes) != 1 || runtime.planes[0].managed == nil || runtime.planes[0].managed.Owner.EffectAuthority != want {
		t.Fatalf("the connector's managed context did not carry the acquiring authority: %+v", runtime.planes)
	}
}

// A spawn dispatched without an epoch cannot register: nothing is launched and
// the command fails with a named code.
func TestSpawnWithoutDispatchAuthorityNeverReachesTheCoreOrNative(t *testing.T) {
	manager, _, runtime := nativeManagerFixture(t)
	owners := manager.owners.(*fakeControlOwnerClient)
	outcome := manager.Spawn(context.Background(), SpawnRequest{CommandID: testCommand, InputDigest: testDigest("no-authority"),
		Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"}})
	if outcome.Terminal != "failed" || outcome.Code != "effect_authority_missing" {
		t.Fatalf("outcome = %+v", outcome)
	}
	if len(owners.registerRequests) != 0 || len(owners.claimRequests) != 0 || runtime.launched != 0 {
		t.Fatalf("registrations=%+v claims=%+v launches=%d", owners.registerRequests, owners.claimRequests, runtime.launched)
	}
}

// An explicit acquire is its own effect creator: its confirmation and claim
// carry the acquire command's tuple, never the originating spawn's.
func TestAcquireCarriesItsOwnAuthorityNotTheSpawns(t *testing.T) {
	manager, _, _ := nativeManagerFixture(t)
	owners := manager.owners.(*fakeControlOwnerClient)
	managed := successfulProjection(t, manager.Spawn(store.WithCoreAuthority(context.Background(), 7), SpawnRequest{CommandID: testCommand, InputDigest: testDigest("acquire-authority-spawn"),
		Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"}}))
	released := successfulProjection(t, manager.Mutate(authorizedContext(), MutationRequest{CommandID: "cmd_acquire_authority_release_1", InputDigest: testDigest("acquire-authority-release"),
		Operation: "controller.release", Input: operations.MutationInput{BindingID: managed.BindingID, ExpectedRevision: managed.Revision}}))
	registrationsBefore, claimsBefore := len(owners.registerRequests), len(owners.claimRequests)
	const acquire = "cmd_acquire_authority_acquire"
	successfulProjection(t, manager.Mutate(store.WithCoreAuthority(context.Background(), 9), MutationRequest{CommandID: acquire, InputDigest: testDigest("acquire-authority-acquire"),
		Operation: "controller.acquire", Input: operations.MutationInput{BindingID: managed.BindingID, ExpectedRevision: released.Revision}}))
	want := teamup.EffectAuthority{CommandID: acquire, Epoch: 9}
	confirmations := owners.registerRequests[registrationsBefore:]
	if len(confirmations) == 0 {
		t.Fatal("the acquire never confirmed its binding")
	}
	for _, request := range confirmations {
		if request.Mode != "confirm" || request.EffectAuthority != want {
			t.Fatalf("acquire confirmation = %+v, want authority %+v", request, want)
		}
	}
	claims := owners.claimRequests[claimsBefore:]
	if len(claims) != 1 || claims[0].EffectAuthority != want {
		t.Fatalf("acquire claims = %+v, want authority %+v", claims, want)
	}
}
