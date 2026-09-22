package claude

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// TestLiveTwoPromptContinuity is intentionally opt-in: it uses the caller's
// existing Claude subscription. It writes only inside a private temporary
// directory and selects the cheapest configured Claude alias.
func TestLiveTwoPromptContinuity(t *testing.T) {
	if os.Getenv("TEAMUP_RUN_CLAUDE_LIVE") != "1" {
		t.Skip("set TEAMUP_RUN_CLAUDE_LIVE=1 to use the configured Claude account")
	}
	binary, err := exec.LookPath("claude")
	if err != nil {
		t.Fatal(err)
	}
	workspace := privateDir(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	controller, err := Launch(ctx, LaunchOptions{
		Executable: binary,
		Args: []string{
			"--print", "--verbose",
			"--input-format", "stream-json",
			"--output-format", "stream-json",
			"--replay-user-messages",
			"--model", "haiku", "--effort", "low",
			"--permission-mode", "dontAsk", "--safe-mode", "--restricted",
			"--no-session-persistence",
		},
		Directory: workspace, ExpectedVersion: PinnedVersion, CloseGrace: 2 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer controller.Close(context.Background())

	tests := []struct {
		id   string
		word string
	}{
		{"11111111-1111-4111-8111-111111111111", "one"},
		{"22222222-2222-4222-8222-222222222222", "two"},
	}
	var sessionID string
	for _, test := range tests {
		receipt, submitErr := controller.Submit(ctx, test.id, "Reply with exactly this lowercase word and nothing else: "+test.word)
		if submitErr != nil {
			t.Fatalf("submit %s: %v (stderr=%q)", test.word, submitErr, controller.Stderr())
		}
		result, resultErr := controller.WaitResult(ctx, test.id)
		if resultErr != nil {
			native, _ := AsControllerError(resultErr)
			if native != nil {
				t.Fatalf("result %s: %v (cause=%v kind=%s unknown=%t stderr=%q)", test.word, resultErr, native.Cause, native.Kind, native.OutcomeUnknown, controller.Stderr())
			}
			t.Fatalf("result %s: %v (stderr=%q)", test.word, resultErr, controller.Stderr())
		}
		if result.IsError || strings.TrimSpace(result.Text) != test.word {
			t.Fatalf("unexpected %s result: %+v", test.word, result)
		}
		if sessionID == "" {
			sessionID = receipt.SessionID
		} else if receipt.SessionID != sessionID || result.SessionID != sessionID {
			t.Fatalf("native session changed: first=%s receipt=%s result=%s", sessionID, receipt.SessionID, result.SessionID)
		}
	}
}

func TestLiveInterruptReceipt(t *testing.T) {
	if os.Getenv("TEAMUP_RUN_CLAUDE_LIVE") != "1" {
		t.Skip("set TEAMUP_RUN_CLAUDE_LIVE=1 to use the configured Claude account")
	}
	binary, err := exec.LookPath("claude")
	if err != nil {
		t.Fatal(err)
	}
	workspace := privateDir(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	controller, err := Launch(ctx, LaunchOptions{
		Executable: binary,
		Args: []string{
			"--print", "--verbose",
			"--input-format", "stream-json",
			"--output-format", "stream-json",
			"--replay-user-messages",
			"--model", "haiku", "--effort", "low",
			"--permission-mode", "dontAsk", "--safe-mode", "--restricted",
			"--no-session-persistence",
		},
		Directory: workspace, ExpectedVersion: PinnedVersion, CloseGrace: 2 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer controller.Close(context.Background())

	id := "33333333-3333-4333-8333-333333333333"
	if _, err = controller.Submit(ctx, id, "Write every integer from 1 through 10000, one per line, with no other text."); err != nil {
		t.Fatalf("submit: %v (stderr=%q)", err, controller.Stderr())
	}
	if err = controller.Interrupt(ctx, id); err != nil {
		t.Fatalf("interrupt: %v (stderr=%q)", err, controller.Stderr())
	}
	result, err := controller.WaitResult(ctx, id)
	if err != nil {
		t.Fatalf("result: %v (stderr=%q)", err, controller.Stderr())
	}
	if !result.IsError || result.Subtype != "error_during_execution" || result.TerminalReason != "aborted_streaming" || result.LifecycleState != "cancelled" {
		t.Fatalf("unexpected interrupt result: %+v", result)
	}
}
