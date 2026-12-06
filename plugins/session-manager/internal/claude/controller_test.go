package claude

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"

	"github.com/4piu/agent-teamup/internal/toolchain"
	"github.com/4piu/agent-teamup/testenv"
)

var fixtureBuild struct {
	sync.Once
	path string
	dir  string
	err  error
}

func TestSubmitAndTerminalLifecycle(t *testing.T) {
	controller := launchFixture(t, "happy", "")
	defer controller.Close(context.Background())
	pid := controller.ProcessID()
	if identity, err := nativeprocess.LocalObserver().Capture(pid); err != nil || !identity.Valid() {
		t.Fatalf("native process %d identity=%+v: %v", pid, identity, err)
	}
	first := "11111111-1111-4111-8111-111111111111"
	receipt, err := controller.Submit(testContext(t), first, "first prompt")
	if err != nil {
		t.Fatal(err)
	}
	if receipt.State != "queued" || receipt.SessionID != defaultFixtureSession {
		t.Fatalf("unexpected receipt: %+v", receipt)
	}
	started, err := controller.WaitStarted(testContext(t), first)
	if err != nil || started.State != "started" {
		t.Fatalf("started=%+v err=%v", started, err)
	}
	result, err := controller.WaitResult(testContext(t), first)
	if err != nil {
		t.Fatal(err)
	}
	if result.MessageID != first || result.LifecycleState != "completed" || result.IsError || result.Text != "fixture result" {
		t.Fatalf("unexpected result: %+v", result)
	}

	second := "22222222-2222-4222-8222-222222222222"
	if _, err = controller.Submit(testContext(t), second, "follow-up"); err != nil {
		t.Fatal(err)
	}
	if result, err = controller.WaitResult(testContext(t), second); err != nil || result.SessionID != receipt.SessionID {
		t.Fatalf("follow-up result=%+v err=%v", result, err)
	}
	capabilities := controller.Capabilities()
	if len(capabilities) != 3 {
		t.Fatalf("capabilities=%v", capabilities)
	}
}

type nativeQueuedWriter struct{ controller *Controller }

func (writer nativeQueuedWriter) Close() error { return nil }
func (writer nativeQueuedWriter) Write(data []byte) (int, error) {
	var frame streamEnvelope
	if err := json.Unmarshal(data, &frame); err != nil {
		return 0, err
	}
	err := writer.controller.accept(streamEnvelope{Type: "command_lifecycle", State: "queued", CommandUUID: frame.UUID, SessionID: defaultFixtureSession})
	return len(data), err
}

func TestNativeVersionMetadataDoesNotGateExactQueuedReceipt(t *testing.T) {
	for _, metadata := range []string{"", `,"claude_code_version":"future-version"`, `,"version":42`} {
		controller := &Controller{sessionID: defaultFixtureSession, deliveries: make(map[string]*delivery), capabilities: make(map[string]bool), notify: make(chan struct{})}
		controller.stdin = nativeQueuedWriter{controller: controller}
		var event streamEnvelope
		if err := json.Unmarshal([]byte(`{"type":"system","subtype":"init","session_id":"`+defaultFixtureSession+`"`+metadata+`}`), &event); err != nil {
			t.Fatal(err)
		}
		if err := controller.accept(event); err != nil {
			t.Fatalf("metadata=%s rejected exact init: %v", metadata, err)
		}
		receipt, err := controller.Submit(testContext(t), "11111111-1111-4111-8111-111111111111", "exact input")
		if err != nil || receipt.SessionID != defaultFixtureSession || receipt.State != "queued" {
			t.Fatalf("metadata=%s receipt=%+v err=%v", metadata, receipt, err)
		}
	}
}

func TestDuplicateMessageIDFailsBeforeEffect(t *testing.T) {
	controller := launchFixture(t, "happy", "")
	defer controller.Close(context.Background())
	id := "11111111-1111-4111-8111-111111111111"
	if _, err := controller.Submit(testContext(t), id, "first"); err != nil {
		t.Fatal(err)
	}
	_, err := controller.Submit(testContext(t), id, "duplicate")
	native, ok := AsControllerError(err)
	if !ok || !native.DefiniteNoEffect || native.OutcomeUnknown {
		t.Fatalf("duplicate classification=%+v err=%v", native, err)
	}
}

func TestWholeOutgoingInputHasNoArtificialPromptCap(t *testing.T) {
	controller := launchFixture(t, "happy", "")
	defer controller.Close(context.Background())
	text := strings.Repeat("whole original input ", 2000)
	receipt, err := controller.Submit(testContext(t), "11111111-1111-4111-8111-111111111111", text)
	if err != nil || receipt.State != "queued" {
		t.Fatalf("whole input receipt=%+v err=%v", receipt, err)
	}
}

func TestCancelledBeforeSubmitHasDefiniteNoEffect(t *testing.T) {
	controller := launchFixture(t, "happy", "")
	defer controller.Close(context.Background())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	id := "11111111-1111-4111-8111-111111111111"
	_, err := controller.Submit(ctx, id, "must not reach native")
	native, ok := AsControllerError(err)
	if !ok || !native.DefiniteNoEffect || native.OutcomeUnknown {
		t.Fatalf("prewrite classification=%+v err=%v", native, err)
	}
	controller.mu.Lock()
	_, exists := controller.deliveries[id]
	controller.mu.Unlock()
	if exists {
		t.Fatal("cancelled prewrite reserved a native input")
	}
}

func TestExitBeforeReceiptIsOutcomeUnknown(t *testing.T) {
	controller := launchFixture(t, "exit-before-queued", "")
	defer controller.Close(context.Background())
	_, err := controller.Submit(testContext(t), "11111111-1111-4111-8111-111111111111", "prompt")
	native, ok := AsControllerError(err)
	if !ok || native.Kind != ErrorTransport || !native.OutcomeUnknown || native.DefiniteNoEffect {
		t.Fatalf("classification=%+v err=%v", native, err)
	}
}

func TestLossAfterReceiptOrResultKeepsTerminalUnknown(t *testing.T) {
	for _, scenario := range []string{"exit-after-receipt", "exit-after-result"} {
		t.Run(scenario, func(t *testing.T) {
			controller := launchFixture(t, scenario, "")
			defer controller.Close(context.Background())
			id := "11111111-1111-4111-8111-111111111111"
			receipt, err := controller.Submit(testContext(t), id, "prompt")
			if err != nil || receipt.State != "queued" {
				t.Fatalf("receipt=%+v err=%v", receipt, err)
			}
			_, err = controller.WaitResult(testContext(t), id)
			native, ok := AsControllerError(err)
			if !ok || !native.OutcomeUnknown || native.DefiniteNoEffect {
				t.Fatalf("classification=%+v err=%v", native, err)
			}
		})
	}
}

func TestIdentityAndSyntaxDriftFailClosed(t *testing.T) {
	for _, scenario := range []string{"wrong-session", "malformed"} {
		t.Run(scenario, func(t *testing.T) {
			controller := launchFixture(t, scenario, defaultFixtureSession)
			defer controller.Close(context.Background())
			_, err := controller.Submit(testContext(t), "11111111-1111-4111-8111-111111111111", "prompt")
			native, ok := AsControllerError(err)
			if !ok || !native.OutcomeUnknown {
				t.Fatalf("classification=%+v err=%v", native, err)
			}
		})
	}
}

func TestFailedLifecycleIsCorrelatedResult(t *testing.T) {
	controller := launchFixture(t, "failed", "")
	defer controller.Close(context.Background())
	id := "11111111-1111-4111-8111-111111111111"
	if _, err := controller.Submit(testContext(t), id, "prompt"); err != nil {
		t.Fatal(err)
	}
	result, err := controller.WaitResult(testContext(t), id)
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError || result.LifecycleState != "failed" || result.Subtype != "error" {
		t.Fatalf("result=%+v", result)
	}
}

func TestInterruptReceiptAndTerminalResult(t *testing.T) {
	controller := launchFixture(t, "interrupt", "")
	defer controller.Close(context.Background())
	id := "11111111-1111-4111-8111-111111111111"
	if _, err := controller.Submit(testContext(t), id, "prompt"); err != nil {
		t.Fatal(err)
	}
	if err := controller.Interrupt(testContext(t), id); err != nil {
		t.Fatal(err)
	}
	result, err := controller.WaitResult(testContext(t), id)
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError || result.Subtype != "error_during_execution" || result.TerminalReason != "aborted_streaming" || result.LifecycleState != "cancelled" {
		t.Fatalf("result=%+v", result)
	}
}

func TestInterruptRefusalIsConservativelyUnknown(t *testing.T) {
	controller := launchFixture(t, "interrupt-error", "")
	defer controller.Close(context.Background())
	id := "11111111-1111-4111-8111-111111111111"
	if _, err := controller.Submit(testContext(t), id, "prompt"); err != nil {
		t.Fatal(err)
	}
	err := controller.Interrupt(testContext(t), id)
	native, ok := AsControllerError(err)
	if !ok || native.DefiniteNoEffect || !native.OutcomeUnknown || native.Message != "fixture refusal" {
		t.Fatalf("classification=%+v err=%v", native, err)
	}
}

func TestActiveQueueKeepsDistinctCorrelations(t *testing.T) {
	controller := launchFixture(t, "active-queue", "")
	defer controller.Close(context.Background())
	first := "11111111-1111-4111-8111-111111111111"
	second := "22222222-2222-4222-8222-222222222222"
	firstReceipt, err := controller.Submit(testContext(t), first, "first")
	if err != nil {
		t.Fatal(err)
	}
	secondReceipt, err := controller.Submit(testContext(t), second, "second")
	if err != nil {
		t.Fatal(err)
	}
	firstResult, err := controller.WaitResult(testContext(t), first)
	if err != nil {
		t.Fatal(err)
	}
	secondResult, err := controller.WaitResult(testContext(t), second)
	if err != nil {
		t.Fatal(err)
	}
	if firstReceipt.SessionID != secondReceipt.SessionID || firstResult.MessageID != first || firstResult.Text != "first result" || secondResult.MessageID != second || secondResult.Text != "second result" {
		t.Fatalf("receipts=%+v/%+v results=%+v/%+v", firstReceipt, secondReceipt, firstResult, secondResult)
	}
}

func TestValidationAndClosedTransport(t *testing.T) {
	workspace := privateDir(t)
	if _, err := Launch(context.Background(), LaunchOptions{Executable: fixtureBinary(t), Directory: "relative"}); err == nil {
		t.Fatal("relative directory accepted")
	}
	controller := launchFixture(t, "happy", "")
	if _, err := controller.Submit(context.Background(), "bad", "prompt"); err == nil {
		t.Fatal("invalid UUID accepted")
	}
	if err := controller.Close(testContext(t)); err != nil {
		t.Fatal(err)
	}
	_, err := controller.Submit(context.Background(), "11111111-1111-4111-8111-111111111111", "prompt")
	native, ok := AsControllerError(err)
	if !ok || !native.DefiniteNoEffect {
		t.Fatalf("closed classification=%+v err=%v workspace=%s", native, err, workspace)
	}
}

func TestFailureCodeUsesOnlyPinnedAuthenticationEvidence(t *testing.T) {
	if code := (Result{}).FailureCode(); code != FailureNone {
		t.Fatalf("success code=%q", code)
	}
	auth := Result{IsError: true, TerminalReason: "api_error", LifecycleState: "cancelled", Text: "Not logged in · Please run /login"}
	if code := auth.FailureCode(); code != FailureAuthRequired {
		t.Fatalf("auth code=%q", code)
	}
	for _, result := range []Result{
		{IsError: true, TerminalReason: "api_error", LifecycleState: "cancelled", Text: "quota exceeded"},
		{IsError: true, TerminalReason: "api_error", LifecycleState: "failed", Text: "Not logged in"},
		{IsError: true, TerminalReason: "aborted_streaming", LifecycleState: "cancelled"},
	} {
		if code := result.FailureCode(); code != FailureProviderUnavailable {
			t.Fatalf("unproven failure %+v classified as %q", result, code)
		}
	}
}

func TestIdleRequiresEveryKnownDeliveryToBeTerminal(t *testing.T) {
	controller := &Controller{
		deliveries: map[string]*delivery{"message": {state: "queued", queued: true}},
		notify:     make(chan struct{}),
	}
	if controller.Idle() {
		t.Fatal("queued delivery reported idle")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := controller.WaitIdle(ctx)
	native, ok := AsControllerError(err)
	if !ok || !native.OutcomeUnknown || native.DefiniteNoEffect {
		t.Fatalf("active wait classification=%+v err=%v", native, err)
	}
	controller.mu.Lock()
	controller.deliveries["message"].state = "completed"
	controller.mu.Unlock()
	if !controller.Idle() {
		t.Fatal("terminal delivery did not report idle")
	}
	if err := controller.WaitIdle(context.Background()); err != nil {
		t.Fatal(err)
	}
}

const defaultFixtureSession = "00000000-0000-4000-8000-000000000001"

func TestMain(m *testing.M) {
	testenv.ScrubHostHarness()
	if mode := os.Getenv("TEAMUP_CLAUDE_LIMIT_FIXTURE"); mode != "" {
		os.Exit(runClaudeLimitFixture(mode))
	}
	code := m.Run()
	if fixtureBuild.dir != "" {
		_ = os.RemoveAll(fixtureBuild.dir)
	}
	os.Exit(code)
}

func launchFixture(t *testing.T, scenario, expectedSession string) *Controller {
	t.Helper()
	workspace := privateDir(t)
	var executable string
	var args, environment []string
	if runtime.GOOS == "windows" && strings.HasPrefix(scenario, "malformed-alive") {
		executable, environment = limitFixture(t, "malformed-alive", "", "")
	} else {
		executable, args = fixtureBinary(t), []string{"--scenario", scenario}
	}
	controller, err := Launch(testContext(t), LaunchOptions{
		Executable: executable, Args: args, Environment: environment,
		Directory: workspace, ExpectedSessionID: expectedSession,
		CloseGrace: 500 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	return controller
}

func fixtureBinary(t *testing.T) string {
	t.Helper()
	fixtureBuild.Do(func() {
		fixtureBuild.dir, fixtureBuild.err = os.MkdirTemp("", "teamup-claude-controller-test.")
		if fixtureBuild.err != nil {
			return
		}
		_, file, _, ok := runtime.Caller(0)
		if !ok {
			fixtureBuild.err = errors.New("cannot locate fixture source")
			return
		}
		source := filepath.Clean(filepath.Join(filepath.Dir(file), "../../../../conformance/fixture-claude-stream"))
		fixtureBuild.path = filepath.Join(fixtureBuild.dir, toolchain.ProgramName("fixture-claude-stream"))
		command := exec.Command("go", "build", "-o", fixtureBuild.path, ".")
		command.Dir = source
		if output, err := command.CombinedOutput(); err != nil {
			fixtureBuild.err = errors.New(err.Error() + ": " + string(output))
		}
	})
	if fixtureBuild.err != nil {
		t.Fatal(fixtureBuild.err)
	}
	return fixtureBuild.path
}

func privateDir(t *testing.T) string {
	t.Helper()
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	return directory
}

func testContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// Activity reports controller state for room status (owner, 2026-10-14:
// managed Claude showed no activity). It is unknown before init and after the
// stream ends, busy while any delivery is not terminal, idle otherwise.
func TestActivityFollowsInitAndEveryDelivery(t *testing.T) {
	const first, second = "11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222"
	controller := &Controller{deliveries: map[string]*delivery{}, capabilities: map[string]bool{}, notify: make(chan struct{}), done: make(chan struct{})}
	if got := controller.Activity(); got != ActivityUnknown {
		t.Fatalf("before init activity=%q (Idle is %v for no deliveries)", got, controller.Idle())
	}
	step := func(event streamEnvelope, want string) {
		t.Helper()
		if err := controller.accept(event); err != nil {
			t.Fatal(err)
		}
		if got := controller.Activity(); got != want {
			t.Fatalf("after %s/%s %s activity=%q, want %q", event.Type, event.State, event.CommandUUID, got, want)
		}
	}
	step(streamEnvelope{Type: "system", Subtype: "init", SessionID: defaultFixtureSession}, ActivityIdle)
	controller.mu.Lock()
	controller.deliveries[first], controller.deliveries[second] = &delivery{}, &delivery{}
	controller.mu.Unlock()
	if got := controller.Activity(); got != ActivityBusy {
		t.Fatalf("submitted deliveries activity=%q", got)
	}
	step(streamEnvelope{Type: "command_lifecycle", State: "queued", CommandUUID: first, SessionID: defaultFixtureSession}, ActivityBusy)
	step(streamEnvelope{Type: "command_lifecycle", State: "queued", CommandUUID: second, SessionID: defaultFixtureSession}, ActivityBusy)
	step(streamEnvelope{Type: "command_lifecycle", State: "started", CommandUUID: first, SessionID: defaultFixtureSession}, ActivityBusy)
	// A result before its terminal lifecycle is not completion.
	step(streamEnvelope{Type: "result", Subtype: "success", TerminalReason: "completed", UserMessageUUID: messageID(first), SessionID: defaultFixtureSession}, ActivityBusy)
	step(streamEnvelope{Type: "command_lifecycle", State: "completed", CommandUUID: first, SessionID: defaultFixtureSession}, ActivityBusy)
	step(streamEnvelope{Type: "command_lifecycle", State: "interrupted", CommandUUID: second, SessionID: defaultFixtureSession}, ActivityIdle)
	controller.fail(errors.New("stream ended"))
	if got := controller.Activity(); got != ActivityUnknown {
		t.Fatalf("after stream failure activity=%q", got)
	}
}

func TestActivityOfALaunchedController(t *testing.T) {
	controller := launchFixture(t, "happy", "")
	// Claude's stream sends system/init with the first message, so a launched
	// controller has no observation before its first (onboarding) turn.
	if got := controller.Activity(); got != ActivityUnknown {
		t.Fatalf("before the first turn activity=%q", got)
	}
	message := "33333333-3333-4333-8333-333333333333"
	if _, err := controller.Submit(testContext(t), message, "prompt"); err != nil {
		t.Fatal(err)
	}
	if _, err := controller.WaitResult(testContext(t), message); err != nil {
		t.Fatal(err)
	}
	if got := controller.Activity(); got != ActivityIdle {
		t.Fatalf("after the turn activity=%q", got)
	}
	if err := controller.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := controller.Activity(); got != ActivityUnknown {
		t.Fatalf("after close activity=%q", got)
	}
}

func messageID(value string) messageIDField { return messageIDField{present: true, value: &value} }
