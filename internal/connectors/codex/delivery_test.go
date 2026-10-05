package codex

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

func TestNativeQueueOutcomeBoundaries(t *testing.T) {
	root := t.TempDir()
	subject := testThreadID
	writeQueueScript := func(name, script string) string {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		return path
	}

	success := writeQueueScript("success", `printf 'Queued message submission-123 for thread %s.\n' "$3"`)
	outcome := runNativeQueue(context.Background(), success, subject, "hello")
	if outcome.state != "succeeded" || outcome.submissionID != "submission-123" {
		t.Fatalf("success outcome = %+v", outcome)
	}

	for name, script := range map[string]string{
		"nonzero":   `exit 7`,
		"malformed": `printf 'accepted maybe\n'`,
		"oversized": `head -c 9000 /dev/zero | tr '\000' x`,
	} {
		t.Run(name, func(t *testing.T) {
			binary := writeQueueScript(name, script)
			result := runNativeQueue(context.Background(), binary, subject, "hello")
			if result.state != "outcome_unknown" || result.submissionID != "" {
				t.Fatalf("outcome = %+v", result)
			}
		})
	}

	missing := runNativeQueue(context.Background(), filepath.Join(root, "missing"), subject, "hello")
	if missing.state != "failed" || missing.code != "native_not_started" {
		t.Fatalf("missing outcome = %+v", missing)
	}

	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	cancelled := runNativeQueue(cancelledCtx, success, subject, "hello")
	if cancelled.state != "failed" && cancelled.state != "outcome_unknown" {
		t.Fatalf("cancelled outcome = %+v", cancelled)
	}
}

func TestQueueReceiptParserIsExact(t *testing.T) {
	valid := "Queued message sub_123 for thread " + testThreadID + ".\n"
	if identifier, ok := parseQueueSuccess(valid, testThreadID); !ok || identifier != "sub_123" {
		t.Fatalf("valid receipt = %q %t", identifier, ok)
	}
	for _, output := range []string{
		strings.TrimSuffix(valid, "\n"),
		"warning\n" + valid,
		"Queued message two words for thread " + testThreadID + ".\n",
		"Queued message sub_123 for thread 223e4567-e89b-12d3-a456-426614174000.\n",
	} {
		if _, ok := parseQueueSuccess(output, testThreadID); ok {
			t.Fatalf("invalid receipt accepted: %q", output)
		}
	}
}

func TestRenderQueueMessageAndArguments(t *testing.T) {
	message := messageDocument{ID: "msg_test", SenderMemberID: "mem_sender", ChannelID: "chn_global", Priority: "priority", CreatedAt: time.Now().UTC(), RecipientIDs: []string{"mem_receiver"}}
	message.Content.Format, message.Content.Text = "text/markdown", "Please review **this**."
	rendered, err := connectorchat.RenderDeliveryInput(connectorchat.DeliveryInput{ID: testInputID, DeliveryCount: 1}, []connectorchat.InputMessage{{Index: 1, DeliveryID: "del_test", Message: message}})
	if err != nil || !strings.Contains(rendered, "Teamup message msg_test") || !strings.Contains(rendered, message.Content.Text) {
		t.Fatalf("rendered = %q, err %v", rendered, err)
	}
	if !strings.Contains(rendered, "does not itself require an acknowledgement or reply") ||
		!strings.Contains(rendered, "results, questions, or blockers") ||
		!strings.Contains(rendered, "explicit recipients") {
		t.Fatalf("native prompt can induce an acknowledgement loop: %q", rendered)
	}
	message.Content.Format = "text/html"
	if _, err := connectorchat.RenderDeliveryMessage(message, connectorchat.InputNames{}); err == nil {
		t.Fatal("unsupported format rendered")
	}
}

func TestNativeQueueCancellationAfterStartIsUnknown(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "wait")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexec sleep 5\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	outcome := runNativeQueue(ctx, path, testThreadID, "hello")
	if outcome.state != "outcome_unknown" {
		t.Fatalf("cancelled started process outcome = %+v", outcome)
	}
}

func TestNativeSteerOutcomeBoundaries(t *testing.T) {
	success := fakeManagedDriver{response: ManagedDriverResponse{
		Version: managedDriverProtocolVersion, InputID: testInputID, NativeThreadID: testThreadID,
		ActiveTurnID: testTurnID, Outcome: "succeeded", ReceiptState: "steered",
	}}
	outcome := runNativeManaged(context.Background(), success, SteerMethodID, testInputID, "message")
	if outcome.state != "succeeded" || outcome.code != "native_turn_steered" || outcome.activeTurnID != testTurnID || outcome.nativeThreadID != testThreadID {
		t.Fatalf("success=%+v", outcome)
	}
	definite := fakeManagedDriver{err: &ManagedDriverError{Operation: "connect", DefiniteNoEffect: true}}
	outcome = runNativeManaged(context.Background(), definite, SteerMethodID, testInputID, "message")
	if outcome.state != "failed" || outcome.code != "native_not_executed" {
		t.Fatalf("definite=%+v", outcome)
	}
	unknown := fakeManagedDriver{err: &ManagedDriverError{Operation: "read", OutcomeUnknown: true}}
	outcome = runNativeManaged(context.Background(), unknown, SteerMethodID, testInputID, "message")
	if outcome.state != "outcome_unknown" || outcome.code != "native_result_unknown" {
		t.Fatalf("unknown=%+v", outcome)
	}
}

func TestNativeStartTurnOutcomeBoundary(t *testing.T) {
	success := fakeManagedDriver{response: ManagedDriverResponse{
		Version: managedDriverProtocolVersion, InputID: testInputID, NativeThreadID: testThreadID,
		ActiveTurnID: testTurnID, Outcome: "succeeded", ReceiptState: "turn_started",
	}}
	outcome := runNativeManaged(context.Background(), success, StartTurnMethodID, testInputID, "message")
	if outcome.state != "succeeded" || outcome.code != "native_turn_started" || outcome.nativeTurnID != testTurnID || outcome.nativeThreadID != testThreadID {
		t.Fatalf("start turn=%+v", outcome)
	}
	wrong := fakeManagedDriver{response: ManagedDriverResponse{
		Version: managedDriverProtocolVersion, InputID: testInputID, NativeThreadID: testThreadID,
		ActiveTurnID: testTurnID, Outcome: "succeeded", ReceiptState: "steered",
	}}
	outcome = runNativeManaged(context.Background(), wrong, StartTurnMethodID, testInputID, "message")
	if outcome.state != "outcome_unknown" {
		t.Fatalf("wrong method receipt=%+v", outcome)
	}
}
