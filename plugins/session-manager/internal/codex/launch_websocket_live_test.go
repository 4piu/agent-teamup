//go:build linux

package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

const codexCrashOwnerHelperEnvironment = "TEAMUP_TEST_CODEX_CRASH_OWNER_HELPER"

// TestLiveCodexUnixWebSocketLaunch is an opt-in, model-free gate for the exact
// experimental transport. It proves the real CLI argument, initialization,
// owned process shutdown, and endpoint cleanup without creating a thread.
func TestLiveCodexUnixWebSocketLaunch(t *testing.T) {
	if os.Getenv("TEAMUP_RUN_CODEX_WEBSOCKET_LIVE") != "1" {
		t.Skip("set TEAMUP_RUN_CODEX_WEBSOCKET_LIVE=1 to run the model-free Codex Unix-WebSocket launch gate")
	}
	binaryName := os.Getenv("TEAMUP_CODEX_WEBSOCKET_BINARY")
	if binaryName == "" {
		binaryName = "codex"
	}
	expectedVersion := os.Getenv("TEAMUP_CODEX_WEBSOCKET_VERSION")
	if expectedVersion == "" {
		expectedVersion = PinnedVersion
	}
	binary, err := exec.LookPath(binaryName)
	if err != nil {
		t.Fatal(err)
	}
	binary, err = filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	gateCtx, cancelGate := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancelGate()
	controller, err := LaunchUnix(gateCtx, LaunchOptions{
		Executable: binary, Args: []string{"app-server"}, Directory: privateDir(t),
		Environment: os.Environ(), ExpectedVersion: expectedVersion,
		ConnectTimeout: 5 * time.Second, CloseGrace: 3 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	socketPath := controller.UnixSocketPath()
	if socketPath == "" {
		t.Fatal("real attachable controller omitted its private endpoint")
	}
	registry, err := NewAttachRegistry(filepath.Join(privateDir(t), "manager.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	lease, err := registry.Publish(attachTestBinding, socketPath, binary, expectedVersion, controller.cmd.Dir, controller.Done())
	if err != nil {
		t.Fatal(err)
	}
	if descriptor, loadErr := registry.Load(attachTestBinding); loadErr != nil || descriptor.SocketPath != socketPath || descriptor.CodexBinary != binary {
		t.Fatalf("live descriptor=%+v err=%v", descriptor, loadErr)
	}
	if err = controller.Close(gateCtx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-controller.Done():
	case <-gateCtx.Done():
		t.Fatal("real attachable App Server did not exit")
	}
	if _, err = os.Lstat(filepath.Dir(socketPath)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("real attachable runtime directory survived shutdown: %v", err)
	}
	if !waitForAttachCondition(time.Second, func() bool {
		_, loadErr := registry.Load(attachTestBinding)
		return loadErr != nil
	}) {
		t.Fatal("live attach descriptor survived controller shutdown")
	}
	if err = lease.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestLiveCodexExternalTUI is an opt-in, account-backed gate for the actual
// Codex TUI. It creates a disposable thread with one minimal Luna/low turn,
// resumes that exact thread through a second native client, and proves both
// ownership directions:
//
//   - terminating the TUI leaves Teamup's controller usable; and
//   - terminating Teamup's owned App Server visibly disconnects the attached
//     TUI without claiming ownership of that user process.
//
// A real pseudo-terminal matters here. A pipe can make the TUI exit before it
// opens the remote thread and would turn this into a false-positive transport
// test. Codex 0.153.4 cannot TUI-resume a persisted zero-turn thread, so this
// gate deletes its one-turn native conversation after the lifecycle checks.
func TestLiveCodexExternalTUI(t *testing.T) {
	if os.Getenv("TEAMUP_RUN_CODEX_EXTERNAL_TUI_LIVE") != "1" {
		t.Skip("set TEAMUP_RUN_CODEX_EXTERNAL_TUI_LIVE=1 to run the account-backed external Codex TUI gate")
	}
	binaryName := os.Getenv("TEAMUP_CODEX_EXTERNAL_TUI_BINARY")
	if binaryName == "" {
		binaryName = "codex"
	}
	expectedVersion := os.Getenv("TEAMUP_CODEX_EXTERNAL_TUI_VERSION")
	if expectedVersion == "" {
		expectedVersion = PinnedVersion
	}
	binary, err := exec.LookPath(binaryName)
	if err != nil {
		t.Fatal(err)
	}
	binary, err = filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}

	gateCtx, cancelGate := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancelGate()
	workspace := privateDir(t)
	controller, err := LaunchUnix(gateCtx, LaunchOptions{
		Executable: binary, Args: []string{"app-server"}, Directory: workspace,
		Environment: os.Environ(), ExpectedVersion: expectedVersion,
		ConnectTimeout: 5 * time.Second, CloseGrace: 3 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	closed := false
	defer func() {
		if !closed {
			_ = controller.Close(context.Background())
		}
	}()

	model, effort, err := cheapestLiveModel(gateCtx, controller)
	if err != nil {
		t.Fatal(err)
	}
	started, err := controller.Start(gateCtx, StartOptions{
		CWD: workspace, Model: model, ReasoningEffort: effort,
		Sandbox: "danger-full-access", Ephemeral: false,
		BaseInstructions: "Follow the user's test instruction literally and reply briefly.",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := deleteLiveThread(binary, workspace, expectedVersion, started.Thread.ID, controller, closed); err != nil {
			t.Errorf("delete disposable live thread: %v", err)
		}
	}()
	turn, err := controller.StartOnboarding(gateCtx, started.Thread.ID, "teamup-live-tui-bootstrap", "Reply exactly READY.")
	if err != nil {
		t.Fatal(err)
	}
	if terminal, waitErr := controller.WaitTurnTerminal(gateCtx, started.Thread.ID, turn.ID); waitErr != nil || terminal.Status != "completed" {
		t.Fatalf("persist disposable TUI thread=%+v err=%v", terminal, waitErr)
	}

	first, firstOutput, err := startCodexRemoteTUI(binary, workspace, controller.UnixSocketPath(), started.Thread.ID)
	if err != nil {
		t.Fatal(err)
	}
	firstStopped := false
	defer func() {
		if !firstStopped {
			_ = first.stop(2 * time.Second)
		}
	}()
	if err = first.mustRemainRunning(1500 * time.Millisecond); err != nil {
		t.Fatalf("external TUI did not attach: %v; output=%q", err, firstOutput.redactedTail(controller.UnixSocketPath()))
	}
	read, err := controller.Read(gateCtx, started.Thread.ID, false)
	if err != nil || read.ID != started.Thread.ID || read.Status.Type != "idle" {
		t.Fatalf("manager controller while TUI attached=%+v err=%v", read, err)
	}
	if err = first.stop(3 * time.Second); err != nil {
		t.Fatalf("stop external TUI: %v; output=%q", err, firstOutput.redactedTail(controller.UnixSocketPath()))
	}
	firstStopped = true
	read, err = controller.Read(gateCtx, started.Thread.ID, false)
	if err != nil || read.ID != started.Thread.ID || read.Status.Type != "idle" {
		t.Fatalf("manager controller after TUI exit=%+v err=%v", read, err)
	}

	second, secondOutput, err := startCodexRemoteTUI(binary, workspace, controller.UnixSocketPath(), started.Thread.ID)
	if err != nil {
		t.Fatal(err)
	}
	secondStopped := false
	defer func() {
		if !secondStopped {
			_ = second.stop(2 * time.Second)
		}
	}()
	if err = second.mustRemainRunning(1500 * time.Millisecond); err != nil {
		t.Fatalf("second external TUI did not attach: %v; output=%q", err, secondOutput.redactedTail(controller.UnixSocketPath()))
	}
	if err = controller.Close(gateCtx); err != nil {
		t.Fatal(err)
	}
	closed = true
	if !secondOutput.waitFor(5*time.Second, "Connection lost", "Reconnecting to app-server") {
		t.Fatalf("external TUI did not expose manager-owned server loss; output=%q", secondOutput.redactedTail(controller.UnixSocketPath()))
	}
	// Current Codex deliberately retries the private endpoint. The TUI belongs
	// to the user, so Teamup must not kill it as part of controller release.
	if err = second.mustRemainRunning(250 * time.Millisecond); err != nil {
		t.Fatalf("external TUI did not retain user control after disconnect: %v", err)
	}
	if err = second.stop(3 * time.Second); err != nil {
		t.Fatalf("stop disconnected external TUI: %v", err)
	}
	secondStopped = true
}

// TestLiveCodexExternalTUIPermissionOverrideIsolated proves that resume-time
// TUI flags cannot silently replace the managed thread's persisted permission
// policy. A compatible version must either load the persisted policy or reject
// the override before attaching.
func TestLiveCodexExternalTUIPermissionOverrideIsolated(t *testing.T) {
	if os.Getenv("TEAMUP_RUN_CODEX_APPROVAL_ROUTING_LIVE") != "1" {
		t.Skip("set TEAMUP_RUN_CODEX_APPROVAL_ROUTING_LIVE=1 to run the account-backed Codex approval-policy gate")
	}
	binaryName := os.Getenv("TEAMUP_CODEX_APPROVAL_ROUTING_BINARY")
	if binaryName == "" {
		binaryName = "codex"
	}
	expectedVersion := os.Getenv("TEAMUP_CODEX_APPROVAL_ROUTING_VERSION")
	if expectedVersion == "" {
		expectedVersion = PinnedVersion
	}
	binary, err := exec.LookPath(binaryName)
	if err != nil {
		t.Fatal(err)
	}
	binary, err = filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	gateCtx, cancelGate := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancelGate()
	workspace := privateDir(t)
	controller, err := LaunchUnix(gateCtx, LaunchOptions{
		Executable: binary, Args: []string{"app-server"}, Directory: workspace,
		Environment: os.Environ(), ExpectedVersion: expectedVersion,
		ConnectTimeout: 5 * time.Second, CloseGrace: 3 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer controller.Close(context.Background())
	model, effort, err := cheapestLiveModel(gateCtx, controller)
	if err != nil {
		t.Fatal(err)
	}
	started, err := controller.Start(gateCtx, StartOptions{
		CWD: workspace, Model: model, ReasoningEffort: effort,
		Sandbox: "danger-full-access", BaseInstructions: "Follow the user's test instruction literally and briefly.",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := deleteLiveThread(binary, workspace, expectedVersion, started.Thread.ID, controller, false); err != nil {
			t.Errorf("delete approval-routing thread: %v", err)
		}
	}()
	bootstrap, err := controller.StartOnboarding(gateCtx, started.Thread.ID, "teamup-live-approval-bootstrap", "Reply exactly READY.")
	if err != nil {
		t.Fatal(err)
	}
	if terminal, waitErr := controller.WaitTurnTerminal(gateCtx, started.Thread.ID, bootstrap.ID); waitErr != nil || terminal.Status != "completed" {
		t.Fatalf("approval bootstrap=%+v err=%v", terminal, waitErr)
	}

	tui, output, err := startCodexRemoteTUI(binary, workspace, controller.UnixSocketPath(), started.Thread.ID,
		"--sandbox", "read-only", "--ask-for-approval", "on-request")
	if err != nil {
		t.Fatal(err)
	}
	stopped := false
	defer func() {
		if !stopped {
			_ = tui.stop(3 * time.Second)
		}
	}()
	if !output.waitFor(5*time.Second, "YOLO mode", "Permission overrides are not supported when resuming a remote task") {
		t.Fatalf("external TUI neither retained nor definitely rejected the managed permission policy; output=%q", output.redactedTail(controller.UnixSocketPath()))
	}
	overrideRejected := output.contains("Permission overrides are not supported when resuming a remote task")
	select {
	case <-controller.Done():
		t.Fatal("Teamup controller failed while the external TUI loaded the pinned permission policy")
	default:
	}
	if overrideRejected {
		if err = tui.wait(3 * time.Second); err != nil {
			t.Fatalf("permission-override rejection did not exit the TUI: %v", err)
		}
		stopped = true
	} else {
		if err = tui.mustRemainRunning(250 * time.Millisecond); err != nil {
			t.Fatalf("TUI exited after loading the persisted permission policy: %v", err)
		}
		if err = tui.stop(3 * time.Second); err != nil {
			t.Fatal(err)
		}
		stopped = true
	}
	thread, err := controller.Read(gateCtx, started.Thread.ID, false)
	if err != nil || thread.Status.Type != "idle" {
		t.Fatalf("post-approval cleanup thread=%+v err=%v", thread, err)
	}
}

// TestLiveCodexExternalRequestUserInputRouting proves the ownership rule for
// the one ordinary attachable turn shape that can create a server request
// without changing the managed worker's permission policy. A second client
// starts a Plan-mode turn that asks for request_user_input. The real App Server
// broadcasts that request: the initiating client's fail-closed controller
// proves receipt, while Teamup validates but does not answer its copy, stays
// usable, and interrupts the exact blocked turn.
func TestLiveCodexExternalRequestUserInputRouting(t *testing.T) {
	if os.Getenv("TEAMUP_RUN_CODEX_REQUEST_ROUTING_LIVE") != "1" {
		t.Skip("set TEAMUP_RUN_CODEX_REQUEST_ROUTING_LIVE=1 to run the account-backed Codex request-routing gate")
	}
	binaryName := os.Getenv("TEAMUP_CODEX_REQUEST_ROUTING_BINARY")
	if binaryName == "" {
		binaryName = "codex"
	}
	expectedVersion := os.Getenv("TEAMUP_CODEX_REQUEST_ROUTING_VERSION")
	if expectedVersion == "" {
		expectedVersion = PinnedVersion
	}
	binary, err := exec.LookPath(binaryName)
	if err != nil {
		t.Fatal(err)
	}
	binary, err = filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}

	gateCtx, cancelGate := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancelGate()
	workspace := privateDir(t)
	controller, err := LaunchUnix(gateCtx, LaunchOptions{
		Executable: binary, Args: []string{"app-server"}, Directory: workspace,
		Environment: os.Environ(), ExpectedVersion: expectedVersion,
		ConnectTimeout: 5 * time.Second, CloseGrace: 3 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer controller.Close(context.Background())
	model, effort, err := cheapestLiveModel(gateCtx, controller)
	if err != nil {
		t.Fatal(err)
	}
	started, err := controller.Start(gateCtx, StartOptions{
		CWD: workspace, Model: model, ReasoningEffort: effort,
		Sandbox: "danger-full-access", BaseInstructions: "Follow the user's test instruction literally and briefly.",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		controllerClosed := false
		select {
		case <-controller.Done():
			controllerClosed = true
		default:
		}
		if err := deleteLiveThread(binary, workspace, expectedVersion, started.Thread.ID, controller, controllerClosed); err != nil {
			t.Errorf("delete request-routing thread: %v", err)
		}
	}()
	bootstrap, err := controller.StartOnboarding(gateCtx, started.Thread.ID, "teamup-live-routing-bootstrap", "Reply exactly READY.")
	if err != nil {
		t.Fatal(err)
	}
	if terminal, waitErr := controller.WaitTurnTerminal(gateCtx, started.Thread.ID, bootstrap.ID); waitErr != nil || terminal.Status != "completed" {
		t.Fatalf("routing bootstrap=%+v err=%v", terminal, waitErr)
	}

	external, err := connectUnixController(gateCtx, controller.UnixSocketPath(), expectedVersion, 5*time.Second, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer external.Close(context.Background())
	if _, err = external.Resume(gateCtx, ResumeOptions{
		ThreadID: started.Thread.ID, CWD: workspace, Model: model,
		ReasoningEffort: effort, Sandbox: "danger-full-access",
	}); err != nil {
		t.Fatal(err)
	}
	var envelope struct {
		Turn Turn `json:"turn"`
	}
	params := map[string]any{
		"threadId":            started.Thread.ID,
		"clientUserMessageId": "teamup-live-request-routing",
		"input": []map[string]any{{
			"type": "text",
			"text": "Use request_user_input now. Ask one required multiple-choice question with two short options. Do not call any other tool and do not answer the question yourself.",
		}},
		"approvalPolicy": "never",
		"sandboxPolicy":  started.SandboxPolicy,
		"collaborationMode": map[string]any{
			"mode": "plan",
			"settings": map[string]any{
				"model": model, "reasoning_effort": effort,
				"developer_instructions": nil,
			},
		},
	}
	if err = external.call(gateCtx, "turn/start", params, &envelope, true); err != nil {
		t.Fatal(err)
	}
	if err = validateTurn(envelope.Turn); err != nil {
		t.Fatal(err)
	}
	select {
	case <-external.Done():
	case <-controller.Done():
		t.Fatal("Codex routed the external client's request_user_input to Teamup")
	case <-time.After(45 * time.Second):
		t.Fatal("external Plan-mode turn did not produce request_user_input")
	}
	external.mu.Lock()
	externalTerminal := external.terminalErr
	external.mu.Unlock()
	native, ok := AsControllerError(externalTerminal)
	if !ok || native.Kind != ErrorProtocol || native.Message != "unexpected server request" {
		t.Fatalf("external request owner terminal=%+v err=%v", native, externalTerminal)
	}
	select {
	case <-controller.Done():
		t.Fatal("Teamup controller failed with the request-owning external client")
	default:
	}
	read, err := controller.Read(gateCtx, started.Thread.ID, false)
	if err != nil || read.ID != started.Thread.ID || read.Status.Type != "active" {
		controller.mu.Lock()
		terminal := controller.terminalErr
		controller.mu.Unlock()
		native, _ := AsControllerError(terminal)
		var cause error
		if native != nil {
			cause = native.Cause
		}
		t.Fatalf("Teamup controller after external request=%+v err=%v terminal=%v cause=%v stderr=%q", read, err, terminal, cause, controller.Stderr())
	}
	if _, err = controller.Interrupt(gateCtx, started.Thread.ID, envelope.Turn.ID); err != nil {
		t.Fatalf("interrupt external request turn: %v", err)
	}
	terminal, err := controller.WaitTurnTerminal(gateCtx, started.Thread.ID, envelope.Turn.ID)
	if err != nil || terminal.Status != "interrupted" {
		t.Fatalf("request-routing cleanup turn=%+v err=%v", terminal, err)
	}
}

// TestLiveCodexManagerCrash is a model-free real-process gate for the hard
// ownership boundary. A helper process owns Codex and its descriptor; killing
// that helper must kill Codex via Pdeathsig and make stale discovery fail.
func TestLiveCodexManagerCrash(t *testing.T) {
	if os.Getenv("TEAMUP_RUN_CODEX_MANAGER_CRASH_LIVE") != "1" {
		t.Skip("set TEAMUP_RUN_CODEX_MANAGER_CRASH_LIVE=1 to run the model-free Codex manager-crash gate")
	}
	binaryName := os.Getenv("TEAMUP_CODEX_MANAGER_CRASH_BINARY")
	if binaryName == "" {
		binaryName = "codex"
	}
	expectedVersion := os.Getenv("TEAMUP_CODEX_MANAGER_CRASH_VERSION")
	if expectedVersion == "" {
		expectedVersion = PinnedVersion
	}
	binary, err := exec.LookPath(binaryName)
	if err != nil {
		t.Fatal(err)
	}
	binary, err = filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	workspace := privateDir(t)
	statePath := filepath.Join(privateDir(t), "manager.sqlite3")
	command := exec.Command(os.Args[0], "-test.run=^TestCodexCrashOwnerHelper$")
	command.Env = append(os.Environ(),
		codexCrashOwnerHelperEnvironment+"=1",
		"TEAMUP_TEST_CODEX_CRASH_BINARY="+binary,
		"TEAMUP_TEST_CODEX_CRASH_WORKSPACE="+workspace,
		"TEAMUP_TEST_CODEX_CRASH_STATE="+statePath,
		"TEAMUP_TEST_CODEX_CRASH_VERSION="+expectedVersion,
	)
	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr, err := command.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = command.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if command.ProcessState == nil && command.Process != nil {
			_ = command.Process.Kill()
		}
	}()
	var diagnostics boundedLiveOutput
	diagnostics.limit = 16 << 10
	go func() { _, _ = io.Copy(&diagnostics, stderr) }()
	type crashIdentity struct {
		SocketPath string `json:"socket_path"`
		CodexPID   int    `json:"codex_pid"`
	}
	identityResult := make(chan struct {
		identity crashIdentity
		err      error
	}, 1)
	go func() {
		var identity crashIdentity
		decodeErr := json.NewDecoder(stdout).Decode(&identity)
		identityResult <- struct {
			identity crashIdentity
			err      error
		}{identity, decodeErr}
	}()
	waitResult := make(chan error, 1)
	go func() { waitResult <- command.Wait() }()
	var identity crashIdentity
	select {
	case result := <-identityResult:
		if result.err != nil {
			t.Fatalf("read crash helper identity: %v; stderr=%q", result.err, diagnostics.redactedTail("<no-private-socket>"))
		}
		identity = result.identity
	case waitErr := <-waitResult:
		t.Fatalf("crash helper exited before readiness: %v; stderr=%q", waitErr, diagnostics.redactedTail("<no-private-socket>"))
	case <-time.After(15 * time.Second):
		_ = command.Process.Kill()
		t.Fatal("timed out waiting for crash helper readiness")
	}
	if identity.CodexPID <= 1 || identity.SocketPath == "" {
		t.Fatalf("invalid crash helper identity: %+v", identity)
	}
	defer func() {
		_ = os.Remove(identity.SocketPath)
		_ = os.Remove(filepath.Dir(identity.SocketPath))
	}()
	registry, err := NewAttachRegistry(statePath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = os.Remove(registry.descriptorPath(attachTestBinding))
		_ = os.Remove(registry.root)
	}()
	if _, err = registry.Load(attachTestBinding); err != nil {
		t.Fatalf("live crash descriptor was unavailable: %v", err)
	}
	if err = command.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-waitResult:
	case <-time.After(5 * time.Second):
		t.Fatal("killed crash helper did not exit")
	}
	if !waitForAttachCondition(5*time.Second, func() bool {
		return syscall.Kill(identity.CodexPID, 0) != nil
	}) {
		t.Fatal("Codex App Server survived manager SIGKILL")
	}
	if _, err = registry.Load(attachTestBinding); err == nil {
		t.Fatal("stale attach descriptor remained usable after manager crash")
	}
	dialCtx, cancelDial := context.WithTimeout(context.Background(), time.Second)
	defer cancelDial()
	if transport, dialErr := dialUnixWebSocket(dialCtx, identity.SocketPath, time.Second); dialErr == nil {
		_ = transport.Close()
		t.Fatal("stale App Server endpoint accepted a connection")
	}
}

// TestCodexCrashOwnerHelper is re-executed by TestLiveCodexManagerCrash. It is
// inert during ordinary package tests.
func TestCodexCrashOwnerHelper(t *testing.T) {
	if os.Getenv(codexCrashOwnerHelperEnvironment) != "1" {
		return
	}
	workspace := os.Getenv("TEAMUP_TEST_CODEX_CRASH_WORKSPACE")
	statePath := os.Getenv("TEAMUP_TEST_CODEX_CRASH_STATE")
	binary := os.Getenv("TEAMUP_TEST_CODEX_CRASH_BINARY")
	expectedVersion := os.Getenv("TEAMUP_TEST_CODEX_CRASH_VERSION")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	controller, err := LaunchUnix(ctx, LaunchOptions{
		Executable: binary, Args: []string{"app-server"}, Directory: workspace,
		Environment: os.Environ(), ExpectedVersion: expectedVersion,
		ConnectTimeout: 5 * time.Second, CloseGrace: 3 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	registry, err := NewAttachRegistry(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = registry.Publish(attachTestBinding, controller.UnixSocketPath(), binary, expectedVersion, workspace, controller.Done()); err != nil {
		t.Fatal(err)
	}
	if err = json.NewEncoder(os.Stdout).Encode(map[string]any{
		"socket_path": controller.UnixSocketPath(), "codex_pid": controller.cmd.Process.Pid,
	}); err != nil {
		t.Fatal(err)
	}
	select {}
}

func deleteLiveThread(binary, workspace, expectedVersion, threadID string, existing *Controller, existingClosed bool) error {
	cleanupCtx, cancelCleanup := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancelCleanup()
	controller := existing
	if existingClosed {
		var err error
		controller, err = Launch(cleanupCtx, LaunchOptions{
			Executable: binary, Args: []string{"app-server"}, Directory: workspace,
			Environment: os.Environ(), ExpectedVersion: expectedVersion, CloseGrace: 3 * time.Second,
		})
		if err != nil {
			return err
		}
		defer controller.Close(context.Background())
		thread, err := controller.Read(cleanupCtx, threadID, false)
		if err != nil {
			return fmt.Errorf("read persisted thread after owned server exit: %w", err)
		}
		if thread.ID != threadID || thread.Status.Type != "notLoaded" {
			return fmt.Errorf("persisted thread after owned server exit has id=%s status=%s", thread.ID, thread.Status.Type)
		}
	}
	var response struct{}
	return controller.call(cleanupCtx, "thread/delete", map[string]any{"threadId": threadID}, &response, true)
}

func cheapestLiveModel(ctx context.Context, controller *Controller) (string, string, error) {
	models, err := controller.ListModels(ctx)
	if err != nil {
		return "", "", err
	}
	for _, preferred := range []string{"gpt-5.6-luna", "gpt-5.1-codex-mini"} {
		for _, model := range models {
			if model.Model != preferred {
				continue
			}
			for _, effort := range model.ReasoningEfforts {
				if effort == "low" {
					return model.Model, effort, nil
				}
			}
		}
	}
	for _, model := range models {
		if model.Hidden || len(model.ReasoningEfforts) == 0 {
			continue
		}
		return model.Model, model.DefaultReasoningEffort, nil
	}
	return "", "", errors.New("live account exposes no usable Codex model")
}

type liveTUIProcess struct {
	command *exec.Cmd
	done    chan error
	master  *os.File
	once    sync.Once
}

func startCodexRemoteTUI(binary, workspace, socketPath, threadID string, options ...string) (*liveTUIProcess, *boundedLiveOutput, error) {
	masterFD, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("open PTY master: %w", err)
	}
	master := os.NewFile(uintptr(masterFD), "teamup-codex-tui-master")
	cleanupMaster := true
	defer func() {
		if cleanupMaster {
			_ = master.Close()
		}
	}()
	if err = unix.IoctlSetPointerInt(masterFD, unix.TIOCSPTLCK, 0); err != nil {
		return nil, nil, fmt.Errorf("unlock PTY: %w", err)
	}
	ptyNumber, err := unix.IoctlGetInt(masterFD, unix.TIOCGPTN)
	if err != nil {
		return nil, nil, fmt.Errorf("read PTY number: %w", err)
	}
	if err = unix.IoctlSetWinsize(masterFD, unix.TIOCSWINSZ, &unix.Winsize{Row: 40, Col: 120}); err != nil {
		return nil, nil, fmt.Errorf("size PTY: %w", err)
	}
	slave, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", ptyNumber), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("open PTY slave: %w", err)
	}
	defer slave.Close()

	arguments := []string{"resume", "--remote", "unix://" + socketPath, "--no-alt-screen"}
	arguments = append(arguments, options...)
	arguments = append(arguments, threadID)
	command := exec.Command(binary, arguments...)
	command.Dir = workspace
	command.Env = append(os.Environ(), "TERM=xterm-256color")
	command.Stdin, command.Stdout, command.Stderr = slave, slave, slave
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0, Pdeathsig: syscall.SIGKILL}
	if err = command.Start(); err != nil {
		return nil, nil, fmt.Errorf("start external Codex TUI: %w", err)
	}
	cleanupMaster = false
	output := &boundedLiveOutput{limit: 32 << 10}
	process := &liveTUIProcess{command: command, done: make(chan error, 1), master: master}
	go func() { _, _ = io.Copy(output, master) }()
	go func() {
		process.done <- command.Wait()
		close(process.done)
		_ = master.Close()
	}()
	return process, output, nil
}

func (process *liveTUIProcess) mustRemainRunning(duration time.Duration) error {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case err := <-process.done:
		if err == nil {
			return errors.New("TUI exited before the attachment observation window")
		}
		return err
	case <-timer.C:
		return nil
	}
}

func (process *liveTUIProcess) wait(timeout time.Duration) error {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-process.done:
		return nil
	case <-timer.C:
		return errors.New("timed out waiting for TUI exit")
	}
}

func (process *liveTUIProcess) stop(timeout time.Duration) error {
	var signalErr error
	process.once.Do(func() {
		if process.command.Process != nil {
			signalErr = process.command.Process.Signal(syscall.SIGTERM)
		}
	})
	if signalErr != nil && !errors.Is(signalErr, os.ErrProcessDone) {
		return signalErr
	}
	if err := process.wait(timeout); err == nil {
		return nil
	}
	if process.command.Process != nil {
		_ = process.command.Process.Kill()
	}
	if err := process.wait(time.Second); err != nil {
		return errors.New("TUI did not exit after SIGKILL")
	}
	return nil
}

type boundedLiveOutput struct {
	mu    sync.Mutex
	limit int
	data  []byte
}

func (output *boundedLiveOutput) Write(data []byte) (int, error) {
	output.mu.Lock()
	defer output.mu.Unlock()
	output.data = append(output.data, data...)
	if len(output.data) > output.limit {
		output.data = append([]byte(nil), output.data[len(output.data)-output.limit:]...)
	}
	return len(data), nil
}

func (output *boundedLiveOutput) redactedTail(socketPath string) string {
	output.mu.Lock()
	defer output.mu.Unlock()
	return strings.ReplaceAll(string(output.data), socketPath, "<private-socket>")
}

func (output *boundedLiveOutput) waitFor(timeout time.Duration, fragments ...string) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		output.mu.Lock()
		data := string(output.data)
		output.mu.Unlock()
		for _, fragment := range fragments {
			if strings.Contains(data, fragment) {
				return true
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

func (output *boundedLiveOutput) contains(fragment string) bool {
	output.mu.Lock()
	defer output.mu.Unlock()
	return strings.Contains(string(output.data), fragment)
}
