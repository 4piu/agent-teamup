package copilotacp

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"
)

func TestControllerCancellationGraceDefaultAndPositiveOverride(t *testing.T) {
	controller := launchFixture(t, "normal")
	if controller.cancellationGrace != 10*time.Second {
		t.Fatalf("default grace=%s", controller.cancellationGrace)
	}
	fixture := newControlledACPFixture(t, LaunchOptions{CancellationGrace: time.Hour})
	if fixture.controller.cancellationGrace != time.Hour {
		t.Fatalf("positive override=%s", fixture.controller.cancellationGrace)
	}
}

func TestPromptTaskGraceStopsNativeThatIgnoresCancellation(t *testing.T) {
	fixture := newControlledACPFixture(t, LaunchOptions{CancellationGrace: 40 * time.Millisecond, CloseGrace: 20 * time.Millisecond})
	fixture.command(t, "ignore_close")
	task, err := fixture.controller.StartPrompt(testContext(t), fixtureSessionID, "ignored cancellation", PromptOptions{})
	if err != nil {
		t.Fatal(err)
	}
	fixture.readState(t, "prompt_received")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := task.Cancel(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("expired cancel wait=%v", err)
	}
	state := fixture.readState(t, "cancel_received")
	if !state.Working || state.Cancels != 1 {
		t.Fatalf("cancel unexpectedly acknowledged: %+v", state)
	}
	result, err := task.Wait(testContext(t))
	failure, ok := AsControllerError(err)
	if !ok || failure.Kind != ErrorTransport || !failure.OutcomeUnknown || result != (PromptResult{}) {
		t.Fatalf("forced-stop result=%+v,%v", result, err)
	}
	select {
	case <-fixture.controller.Done():
	default:
		t.Fatal("task settled without actual process exit")
	}
	if fixture.controller.Idle() {
		t.Fatal("forced process stop claimed ready")
	}
}

func TestPromptTaskCooperativeNativeReceiptAndNextTurn(t *testing.T) {
	fixture := newControlledACPFixture(t)
	task, err := fixture.controller.StartPrompt(testContext(t), fixtureSessionID, "cooperative fixture", PromptOptions{})
	if err != nil {
		t.Fatal(err)
	}
	fixture.readState(t, "prompt_received")
	task.requestCancel("explicit")
	fixture.readState(t, "cancel_received")
	fixture.command(t, "complete_cancelled")
	result, err := task.Wait(testContext(t))
	if err != nil || result.StopReason != "cancelled" || result.CancellationReason != "explicit" {
		t.Fatalf("native receipt=%+v,%v", result, err)
	}
	waitTaskRetired(t, task)
	next, err := fixture.controller.StartPrompt(testContext(t), fixtureSessionID, "next exact session turn", PromptOptions{})
	if err != nil {
		t.Fatal(err)
	}
	fixture.readState(t, "prompt_received")
	if _, err := task.Cancel(testContext(t)); err != nil {
		t.Fatal(err)
	}
	fixture.command(t, "complete_valid")
	if result, err := next.Wait(testContext(t)); err != nil || result.StopReason != "end_turn" || result.CancellationReason != "" {
		t.Fatalf("next result=%+v,%v", result, err)
	}
	if state := fixture.command(t, "inspect"); state.Cancels != 1 || state.Prompts != 2 {
		t.Fatalf("stale cancel=%+v", state)
	}
}

func TestPromptTaskLiveTransportFaultTriggersOwnedExit(t *testing.T) {
	fixture := newControlledACPFixture(t, LaunchOptions{CloseGrace: 20 * time.Millisecond})
	fixture.command(t, "ignore_close")
	task, err := fixture.controller.StartPrompt(testContext(t), fixtureSessionID, "protocol fault", PromptOptions{})
	if err != nil {
		t.Fatal(err)
	}
	fixture.readState(t, "prompt_received")
	state := fixture.command(t, "fault_live")
	if !state.Working {
		t.Fatal("fixture fault did not occur with native task alive")
	}
	select {
	case <-fixture.controller.Faulted():
	case <-time.After(time.Second):
		t.Fatal("missing fault signal")
	}
	if _, err := task.Wait(testContext(t)); err == nil {
		t.Fatal("faulted turn succeeded")
	}
	select {
	case <-fixture.controller.Done():
	default:
		t.Fatal("live protocol fault did not reach actual owned exit")
	}
	if fixture.controller.Idle() || fixture.controller.WaitIdle(testContext(t)) == nil {
		t.Fatal("transport fault fabricated ready state")
	}
}

type blockedTaskPipe struct {
	pipe    io.WriteCloser
	gate    <-chan struct{}
	entered chan struct{}
}

func (pipe *blockedTaskPipe) Write(data []byte) (int, error) {
	close(pipe.entered)
	<-pipe.gate
	return pipe.pipe.Write(data)
}
func (pipe *blockedTaskPipe) Close() error {
	<-pipe.gate
	return pipe.pipe.Close()
}

func TestPromptTaskBlockedCancellationWriteCannotBlockOwnedCleanup(t *testing.T) {
	fixture := newControlledACPFixture(t, LaunchOptions{CancellationGrace: 40 * time.Millisecond, CloseGrace: 20 * time.Millisecond})
	fixture.command(t, "ignore_close")
	task, err := fixture.controller.StartPrompt(testContext(t), fixtureSessionID, "block cancellation pipe", PromptOptions{})
	if err != nil {
		t.Fatal(err)
	}
	fixture.readState(t, "prompt_received")
	gate := make(chan struct{})
	blocked := &blockedTaskPipe{pipe: fixture.controller.stdin, gate: gate, entered: make(chan struct{})}
	fixture.controller.writeMu.Lock()
	fixture.controller.stdin = blocked
	fixture.controller.writeMu.Unlock()
	t.Cleanup(func() { close(gate) })
	task.requestCancel("explicit")
	select {
	case <-blocked.entered:
	case <-time.After(time.Second):
		t.Fatal("cancel write did not block")
	}
	if _, err := task.Wait(testContext(t)); err == nil {
		t.Fatal("blocked cancel fabricated successful terminal")
	}
	select {
	case <-fixture.controller.Done():
	default:
		t.Fatal("blocked write or pipe close prevented verified exit")
	}
}
