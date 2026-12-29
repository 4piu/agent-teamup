package claude

import (
	"context"
	cryptorand "crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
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
		Directory: workspace, CloseGrace: 2 * time.Second,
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
		Directory: workspace, CloseGrace: 2 * time.Second,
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

func TestLiveActiveTurnInput(t *testing.T) {
	if os.Getenv("TEAMUP_RUN_CLAUDE_LIVE") != "1" {
		t.Skip("set TEAMUP_RUN_CLAUDE_LIVE=1 to use the configured Claude account")
	}
	binary, err := exec.LookPath("claude")
	if err != nil {
		t.Fatal(err)
	}
	workspace := privateDir(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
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
		Directory: workspace, CloseGrace: 2 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer controller.Close(context.Background())

	first := "44444444-4444-4444-8444-444444444444"
	second := "55555555-5555-4555-8555-555555555555"
	firstReceipt, err := controller.Submit(ctx, first, "Write every integer from 1 through 50, one per line, with no other text.")
	if err != nil {
		t.Fatalf("first submit: %v (stderr=%q)", err, controller.Stderr())
	}
	secondReceipt, err := controller.Submit(ctx, second, "After finishing the prior request, reply with exactly: queued")
	if err != nil {
		t.Fatalf("active-turn submit: %v (stderr=%q)", err, controller.Stderr())
	}
	firstResult, err := controller.WaitResult(ctx, first)
	if err != nil {
		native, _ := AsControllerError(err)
		if native != nil {
			t.Fatalf("first result: %v (cause=%v stderr=%q)", err, native.Cause, controller.Stderr())
		}
		t.Fatalf("first result: %v (stderr=%q)", err, controller.Stderr())
	}
	secondResult, err := controller.WaitResult(ctx, second)
	if err != nil {
		t.Fatalf("second result: %v (stderr=%q)", err, controller.Stderr())
	}
	if firstReceipt.SessionID != secondReceipt.SessionID || firstResult.SessionID != firstReceipt.SessionID || secondResult.SessionID != firstReceipt.SessionID {
		t.Fatalf("native session changed: first=%+v second=%+v first_result=%+v second_result=%+v", firstReceipt, secondReceipt, firstResult, secondResult)
	}
	if firstResult.IsError || secondResult.IsError || strings.TrimSpace(secondResult.Text) != "queued" {
		t.Fatalf("unexpected active-turn results: first=%+v second=%+v", firstResult, secondResult)
	}
}

func TestLiveExactResume(t *testing.T) {
	if os.Getenv("TEAMUP_RUN_CLAUDE_LIVE") != "1" {
		t.Skip("set TEAMUP_RUN_CLAUDE_LIVE=1 to use the configured Claude account")
	}
	binary, err := exec.LookPath("claude")
	if err != nil {
		t.Fatal(err)
	}
	workspace := privateDir(t)
	t.Cleanup(func() {
		command := exec.Command(binary, "purge", "--yes", workspace)
		if output, purgeErr := command.CombinedOutput(); purgeErr != nil {
			t.Errorf("purge disposable Claude project: %v (%s)", purgeErr, output)
		}
	})
	sessionID := testUUID(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	baseArguments := []string{
		"--print", "--verbose",
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--replay-user-messages",
		"--model", "haiku", "--effort", "low",
		"--permission-mode", "dontAsk", "--safe-mode", "--restricted",
	}
	firstArguments := append(append([]string(nil), baseArguments...), "--session-id", sessionID)
	firstController, err := Launch(ctx, LaunchOptions{
		Executable: binary, Args: firstArguments, Directory: workspace,
		ExpectedSessionID: sessionID,
		CloseGrace:        2 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	firstMessage := testUUID(t)
	if _, err = firstController.Submit(ctx, firstMessage, "Remember the exact marker teamup-resume-marker and reply with exactly: stored"); err != nil {
		firstController.Close(context.Background())
		t.Fatalf("first submit: %v (stderr=%q)", err, firstController.Stderr())
	}
	firstResult, err := firstController.WaitResult(ctx, firstMessage)
	if err != nil || firstResult.IsError {
		firstController.Close(context.Background())
		t.Fatalf("first result=%+v err=%v stderr=%q", firstResult, err, firstController.Stderr())
	}
	if err = firstController.Close(ctx); err != nil {
		t.Fatal(err)
	}

	resumeArguments := append(append([]string(nil), baseArguments...), "--resume", sessionID)
	resumed, err := Launch(ctx, LaunchOptions{
		Executable: binary, Args: resumeArguments, Directory: workspace,
		ExpectedSessionID: sessionID,
		CloseGrace:        2 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer resumed.Close(context.Background())
	secondMessage := testUUID(t)
	receipt, err := resumed.Submit(ctx, secondMessage, "Reply with only the exact marker I asked you to remember in the prior turn.")
	if err != nil {
		t.Fatalf("resume submit: %v (stderr=%q)", err, resumed.Stderr())
	}
	result, err := resumed.WaitResult(ctx, secondMessage)
	if err != nil {
		t.Fatalf("resume result: %v (stderr=%q)", err, resumed.Stderr())
	}
	if receipt.SessionID != sessionID || result.SessionID != sessionID || result.IsError || strings.TrimSpace(result.Text) != "teamup-resume-marker" {
		t.Fatalf("unexpected resumed result: receipt=%+v result=%+v", receipt, result)
	}
}

func purgeDisposableProject(binary, directory string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, binary, "purge", "--yes", directory)
	command.WaitDelay = 5 * time.Second
	output, err := command.CombinedOutput()
	if err == nil {
		return nil
	}

	var exit *exec.ExitError
	diagnostic := strings.TrimSpace(string(output))
	if ctx.Err() == nil && errors.As(err, &exit) && exit.ExitCode() == 1 &&
		strings.HasPrefix(diagnostic, "No Claude Code project data found for "+directory+" under ") &&
		!strings.ContainsAny(diagnostic, "\r\n") {
		return nil
	}
	return fmt.Errorf("purge disposable Claude project %q: %w (%s)", directory, err, output)
}

// A persisted Claude conversation must be loaded by its exact ID after the
// room's working directory changes. Both paths are purged from native state.
func TestLiveExactResumeAfterWorkspaceMove(t *testing.T) {
	if os.Getenv("TEAMUP_RUN_CLAUDE_LIVE") != "1" {
		t.Skip("set TEAMUP_RUN_CLAUDE_LIVE=1 to use the configured Claude account")
	}
	binary, err := exec.LookPath("claude")
	if err != nil {
		t.Fatal(err)
	}
	for _, move := range []string{"whole-project", "teamup-only"} {
		t.Run(move, func(t *testing.T) {
			root := privateDir(t)
			before, after := filepath.Join(root, "before"), filepath.Join(root, "after")
			if err := os.Mkdir(before, 0o700); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				for _, directory := range []string{before, after} {
					if err := purgeDisposableProject(binary, directory); err != nil {
						t.Error(err)
					}
				}
			})
			sessionID := testUUID(t)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			defer cancel()
			baseArguments := []string{
				"--print", "--verbose", "--input-format", "stream-json",
				"--output-format", "stream-json", "--replay-user-messages",
				"--model", "haiku", "--effort", "low",
				"--permission-mode", "dontAsk", "--safe-mode", "--restricted",
			}
			first, err := Launch(ctx, LaunchOptions{
				Executable: binary, Args: append(append([]string(nil), baseArguments...), "--session-id", sessionID),
				Directory: before, ExpectedSessionID: sessionID, CloseGrace: 2 * time.Second,
			})
			if err != nil {
				t.Fatal(err)
			}
			marker := "teamup-move-" + strings.ReplaceAll(move, "-", "")
			firstMessage := testUUID(t)
			if _, err := first.Submit(ctx, firstMessage, "Remember the exact marker "+marker+" and reply with exactly: stored"); err != nil {
				_ = first.Close(context.Background())
				t.Fatal(err)
			}
			firstResult, err := first.WaitResult(ctx, firstMessage)
			if err != nil || firstResult.IsError {
				_ = first.Close(context.Background())
				t.Fatalf("first result=%+v err=%v stderr=%q", firstResult, err, first.Stderr())
			}
			if err := first.Close(ctx); err != nil {
				t.Fatal(err)
			}
			if move == "whole-project" {
				if err := os.Rename(before, after); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Mkdir(after, 0o700); err != nil {
				t.Fatal(err)
			}
			resumed, err := Launch(ctx, LaunchOptions{
				Executable: binary, Args: append(append([]string(nil), baseArguments...), "--resume", sessionID),
				Directory: after, ExpectedSessionID: sessionID, CloseGrace: 2 * time.Second,
			})
			if err != nil {
				t.Fatal(err)
			}
			defer resumed.Close(context.Background())
			secondMessage := testUUID(t)
			receipt, err := resumed.Submit(ctx, secondMessage, "Reply with only the exact marker I asked you to remember in the prior turn.")
			if err != nil {
				t.Fatalf("resume submit: %v (stderr=%q)", err, resumed.Stderr())
			}
			result, err := resumed.WaitResult(ctx, secondMessage)
			if err != nil || result.IsError || receipt.SessionID != sessionID || result.SessionID != sessionID || strings.TrimSpace(result.Text) != marker {
				t.Fatalf("resumed result: receipt=%+v result=%+v err=%v stderr=%q", receipt, result, err, resumed.Stderr())
			}
		})
	}
}

func TestLiveMCPBinding(t *testing.T) {
	if os.Getenv("TEAMUP_RUN_CLAUDE_LIVE") != "1" {
		t.Skip("set TEAMUP_RUN_CLAUDE_LIVE=1 to use the configured Claude account")
	}
	binary, err := exec.LookPath("claude")
	if err != nil {
		t.Fatal(err)
	}
	workspace := privateDir(t)
	sessionID := testUUID(t)
	evidencePath := filepath.Join(workspace, "mcp-evidence.json")
	mcpConfig, err := json.Marshal(map[string]any{"mcpServers": map[string]any{
		"teamup-probe": map[string]any{
			"type": "stdio", "command": buildMCPFixture(t),
			"args": []string{"--native-subject", sessionID, "--require-native-argument", "--evidence-file", evidencePath},
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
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
			"--permission-mode", "dontAsk", "--permission-prompts", "none", "--restricted",
			"--allowedTools", "mcp__teamup-probe__attach",
			"--setting-sources", "", "--strict-mcp-config", "--mcp-config", string(mcpConfig),
			"--session-id", sessionID, "--no-session-persistence",
		},
		Directory: workspace, ExpectedSessionID: sessionID,
		CloseGrace: 2 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer controller.Close(context.Background())
	messageID := testUUID(t)
	prompt := "Call the teamup-probe attach tool exactly once with native_subject set to " + sessionID + ". After the tool succeeds, reply with exactly: attached"
	if _, err = controller.Submit(ctx, messageID, prompt); err != nil {
		t.Fatalf("submit: %v (stderr=%q)", err, controller.Stderr())
	}
	result, err := controller.WaitResult(ctx, messageID)
	if err != nil || result.IsError {
		t.Fatalf("result=%+v err=%v stderr=%q", result, err, controller.Stderr())
	}
	evidence, err := os.ReadFile(evidencePath)
	if err != nil {
		t.Fatalf("MCP evidence missing: %v (result=%+v stderr=%q)", err, result, controller.Stderr())
	}
	var observed struct {
		Method        string `json:"method"`
		Tool          string `json:"tool"`
		NativeSubject string `json:"native_subject"`
	}
	if json.Unmarshal(evidence, &observed) != nil || observed.Method != "tools/call" || observed.Tool != "attach" || observed.NativeSubject != sessionID {
		t.Fatalf("invalid MCP evidence: %s", evidence)
	}
}

func TestLiveUnauthenticatedResult(t *testing.T) {
	if os.Getenv("TEAMUP_RUN_CLAUDE_LIVE") != "1" {
		t.Skip("set TEAMUP_RUN_CLAUDE_LIVE=1 to probe the installed Claude binary")
	}
	binary, err := exec.LookPath("claude")
	if err != nil {
		t.Fatal(err)
	}
	workspace := privateDir(t)
	isolatedConfig := privateDir(t)
	environment := append(os.Environ(), "CLAUDE_CONFIG_DIR="+isolatedConfig)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	controller, err := Launch(ctx, LaunchOptions{
		Executable: binary,
		Args: []string{
			"--print", "--verbose",
			"--input-format", "stream-json", "--output-format", "stream-json",
			"--replay-user-messages", "--model", "haiku", "--effort", "low",
			"--permission-mode", "dontAsk", "--safe-mode", "--restricted", "--no-session-persistence",
		},
		Directory: workspace, Environment: environment,
		CloseGrace: 2 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer controller.Close(context.Background())
	id := testUUID(t)
	if _, err = controller.Submit(ctx, id, "Reply with exactly: unreachable"); err != nil {
		t.Fatalf("submit: %v (stderr=%q)", err, controller.Stderr())
	}
	result, err := controller.WaitResult(ctx, id)
	if err != nil {
		t.Fatalf("result: %v (stderr=%q)", err, controller.Stderr())
	}
	if !result.IsError || result.TerminalReason != "api_error" || result.LifecycleState != "cancelled" || !strings.HasPrefix(strings.TrimSpace(result.Text), "Not logged in") {
		t.Fatalf("unexpected unauthenticated result: %+v", result)
	}
}

func testUUID(t *testing.T) string {
	t.Helper()
	var value [16]byte
	if _, err := cryptorand.Read(value[:]); err != nil {
		t.Fatal(err)
	}
	value[6] = (value[6] & 0x0f) | 0x40
	value[8] = (value[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", value[0:4], value[4:6], value[6:8], value[8:10], value[10:16])
}

func buildMCPFixture(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate MCP fixture source")
	}
	source := filepath.Clean(filepath.Join(filepath.Dir(file), "../../../../conformance/fixture-codex-mcp"))
	path := filepath.Join(t.TempDir(), "fixture-mcp")
	command := exec.Command("go", "build", "-o", path, ".")
	command.Dir = source
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("build MCP fixture: %v (%s)", err, output)
	}
	return path
}
