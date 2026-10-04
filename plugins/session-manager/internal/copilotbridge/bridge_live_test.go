//go:build linux

package copilotbridge

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/copilotacp"
)

func TestLiveCopilotACPHTTPBridgeExactLoad(t *testing.T) {
	if os.Getenv("TEAMUP_RUN_COPILOT_ACP_LIVE") != "1" {
		t.Skip("set TEAMUP_RUN_COPILOT_ACP_LIVE=1 to run the real Copilot ACP HTTP bridge gate")
	}
	if testing.Short() {
		t.Skip("skipping live Copilot ACP gate in short mode")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	copilot, err := exec.LookPath("copilot")
	if err != nil {
		copilot = filepath.Join(home, ".bun", "bin", "copilot")
		if info, statErr := os.Stat(copilot); statErr != nil || !info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 {
			t.Skip("Copilot CLI is not installed")
		}
	}
	sourceConfig := filepath.Join(home, ".copilot", "config.json")
	if _, err = os.Stat(sourceConfig); err != nil {
		t.Skip("Copilot authentication configuration is unavailable")
	}
	isolatedHome := filepath.Join(t.TempDir(), "copilot-home")
	if err = os.Mkdir(isolatedHome, 0o700); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(sourceConfig, filepath.Join(isolatedHome, "config.json")); err != nil {
		t.Fatal(err)
	}
	project := t.TempDir()
	if output, err := exec.Command("git", "-C", project, "init", "--quiet").CombinedOutput(); err != nil {
		t.Fatalf("initialize disposable repository: %v: %s", err, output)
	}
	environment := replaceEnvironment(os.Environ(), "COPILOT_HOME", isolatedHome)
	environment = replaceEnvironment(environment, "PWD", project)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	bridge, err := Listen(ctx, Options{TeamupExecutable: fakeTeamup(t), Directory: project, Environment: environment})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer closeCancel()
		_ = bridge.Close(closeCtx)
	})

	first := launchLiveCopilot(t, copilot, project, isolatedHome, environment)
	capabilities, err := first.Initialize(liveContext(t))
	if err != nil {
		t.Fatal(err)
	}
	if !capabilities.LoadSession || !capabilities.HTTPMCP {
		t.Fatalf("Copilot ACP capabilities = %#v", capabilities)
	}
	mcpServer := bridge.MCPServer()
	session, err := first.NewSession(liveContext(t), project, []copilotacp.MCPServer{mcpServer})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("Copilot ACP config options: %#v", session.ConfigOptions)
	if err = bridge.Bind(session.ID, first); err != nil {
		t.Fatal(err)
	}
	firstResult, err := first.Prompt(liveContext(t), session.ID, "You must call the status tool from the teamup MCP server exactly once. After the tool succeeds, respond with DONE. Do not call any other tool.")
	if err != nil {
		t.Fatal(err)
	}
	evidence, err := bridge.AwaitAttach(liveAttachContext(t))
	if err != nil || evidence.SessionID != session.ID {
		t.Fatalf("first attachment = %#v, %v; prompt=%#v updates=%q stderr=%s diagnostics=%s", evidence, err, firstResult, first.Updates(), first.Stderr(), copilotDiagnostics(filepath.Join(isolatedHome, "logs"), mcpServer.Headers[0].Value))
	}
	closeController(t, first)

	second := launchLiveCopilot(t, copilot, project, isolatedHome, environment)
	if _, err = second.Initialize(liveContext(t)); err != nil {
		t.Fatal(err)
	}
	listed, err := second.ListSessions(liveContext(t), project)
	if err != nil || len(listed) == 0 {
		t.Fatalf("session list = %#v, %v", listed, err)
	}
	loaded, err := second.LoadSession(liveContext(t), project, session.ID, []copilotacp.MCPServer{mcpServer})
	if err != nil || loaded.ID != session.ID {
		t.Fatalf("exact load = %#v, %v", loaded, err)
	}
	secondResult, err := second.Prompt(liveContext(t), session.ID, "You must call the status tool from the teamup MCP server exactly once. After the tool succeeds, respond with DONE. Do not call any other tool.")
	if err != nil {
		t.Fatal(err)
	}
	evidence, err = bridge.AwaitAttach(liveAttachContext(t))
	if err != nil || evidence.SessionID != session.ID {
		t.Fatalf("resumed attachment = %#v, %v; prompt=%#v updates=%q stderr=%s diagnostics=%s", evidence, err, secondResult, second.Updates(), second.Stderr(), copilotDiagnostics(filepath.Join(isolatedHome, "logs"), mcpServer.Headers[0].Value))
	}
	type promptOutcome struct {
		result copilotacp.PromptResult
		err    error
	}
	cancelledPrompt := make(chan promptOutcome, 1)
	cancelPromptCtx := liveContext(t)
	go func() {
		result, promptErr := second.Prompt(cancelPromptCtx, session.ID, "Use the shell tool to run exactly `sleep 30`. After it completes, respond with DONE.")
		cancelledPrompt <- promptOutcome{result: result, err: promptErr}
	}()
	toolDeadline := time.Now().Add(20 * time.Second)
	for !updatesContain(second.Updates(), "sleep 30") {
		select {
		case outcome := <-cancelledPrompt:
			t.Fatalf("prompt completed before cancellation: %#v, %v", outcome.result, outcome.err)
		default:
		}
		if time.Now().After(toolDeadline) {
			t.Fatalf("Copilot did not begin the cancellation fixture; updates=%q", second.Updates())
		}
		time.Sleep(50 * time.Millisecond)
	}
	if _, err = second.Cancel(liveContext(t), session.ID); err != nil {
		t.Fatal(err)
	}
	cancelledAt := time.Now()
	select {
	case outcome := <-cancelledPrompt:
		// Copilot 1.0.86 interrupts the pending native tool but reports
		// end_turn rather than the ACP cancelled reason. This is pinned
		// negative evidence: no truthful cancel receipt is advertised.
		if outcome.err != nil || outcome.result.SessionID != session.ID || outcome.result.StopReason != "end_turn" || time.Since(cancelledAt) > 5*time.Second {
			t.Fatalf("cancelled prompt = %#v, %v; updates=%q", outcome.result, outcome.err, second.Updates())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Copilot did not return a terminal cancellation result")
	}
	if capabilities.CloseSession {
		if err = second.CloseSession(liveContext(t), session.ID); err != nil {
			t.Fatal(err)
		}
	}
	closeController(t, second)
}

// One low-effort turn makes the disposable native session durable. Exact load
// after a move proves ID reachability with a new CWD, not prior-history use.
func TestLiveCopilotACPExactLoadAfterWorkspaceMove(t *testing.T) {
	if os.Getenv("TEAMUP_RUN_COPILOT_ACP_LIVE") != "1" {
		t.Skip("set TEAMUP_RUN_COPILOT_ACP_LIVE=1 to run the real Copilot ACP gate")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	copilot, err := exec.LookPath("copilot")
	if err != nil {
		copilot = filepath.Join(home, ".bun", "bin", "copilot")
		if _, err := os.Stat(copilot); err != nil {
			t.Skip("Copilot CLI is not installed")
		}
	}
	sourceConfig := filepath.Join(home, ".copilot", "config.json")
	if _, err := os.Stat(sourceConfig); err != nil {
		t.Skip("Copilot authentication configuration is unavailable")
	}
	for _, move := range []string{"whole-project", "teamup-only"} {
		t.Run(move, func(t *testing.T) {
			root := t.TempDir()
			isolatedHome := filepath.Join(root, "copilot-home")
			if err := os.Mkdir(isolatedHome, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(sourceConfig, filepath.Join(isolatedHome, "config.json")); err != nil {
				t.Fatal(err)
			}
			before, after := filepath.Join(root, "before"), filepath.Join(root, "after")
			if err := os.Mkdir(before, 0o700); err != nil {
				t.Fatal(err)
			}
			if output, err := exec.Command("git", "-C", before, "init", "--quiet").CombinedOutput(); err != nil {
				t.Fatalf("initialize disposable repository: %v: %s", err, output)
			}
			environment := replaceEnvironment(os.Environ(), "COPILOT_HOME", isolatedHome)
			bridgeCtx, cancelBridge := context.WithCancel(context.Background())
			defer cancelBridge()
			bridge, err := Listen(bridgeCtx, Options{
				TeamupExecutable: fakeTeamup(t), Directory: before,
				Environment: replaceEnvironment(environment, "PWD", before),
			})
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				closeCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				_ = bridge.Close(closeCtx)
			}()
			servers := []copilotacp.MCPServer{bridge.MCPServer()}
			first := launchLiveCopilot(t, copilot, before, isolatedHome, replaceEnvironment(environment, "PWD", before))
			if _, err := first.Initialize(liveContext(t)); err != nil {
				closeController(t, first)
				t.Fatal(err)
			}
			session, err := first.NewSession(liveContext(t), before, servers)
			if err != nil {
				closeController(t, first)
				t.Fatal(err)
			}
			marker := "teamup-copilot-" + strings.ReplaceAll(move, "-", "")
			result, err := first.Prompt(liveContext(t), session.ID, "Remember the exact marker "+marker+" and reply with exactly: stored")
			if err != nil || result.SessionID != session.ID || result.StopReason != "end_turn" {
				closeController(t, first)
				t.Fatalf("durable first turn: result=%+v err=%v", result, err)
			}
			closeController(t, first)
			if move == "whole-project" {
				if err := os.Rename(before, after); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Mkdir(after, 0o700); err != nil {
				t.Fatal(err)
			}
			second := launchLiveCopilot(t, copilot, after, isolatedHome, replaceEnvironment(environment, "PWD", after))
			defer closeController(t, second)
			if _, err := second.Initialize(liveContext(t)); err != nil {
				t.Fatal(err)
			}
			loaded, err := second.LoadSession(liveContext(t), after, session.ID, servers)
			if err != nil || loaded.ID != session.ID {
				t.Fatalf("exact load after %s: session=%q loaded=%+v err=%v", move, session.ID, loaded, err)
			}
			listed, err := second.ListSessions(liveContext(t), after)
			if err != nil {
				t.Fatalf("list after exact load: %v", err)
			}
			for _, candidate := range listed {
				if candidate.ID == session.ID {
					t.Logf("loaded exact Copilot session %q with native cwd %q (requested %q)", candidate.ID, candidate.CWD, after)
				}
			}
			beforePromptUpdates := len(second.Updates())
			continued, err := second.Prompt(liveContext(t), session.ID, "Use the shell tool to run exactly `pwd`, report its output, then recall the exact marker from my previous message.")
			if err != nil || continued.SessionID != session.ID || continued.StopReason != "end_turn" {
				t.Fatalf("prompt after exact load: result=%+v err=%v", continued, err)
			}
			updates := second.Updates()
			var observed strings.Builder
			var assistantText strings.Builder
			for _, update := range updates[beforePromptUpdates:] {
				observed.Write(update)
				var envelope struct {
					Update struct {
						Kind    string `json:"sessionUpdate"`
						Content struct {
							Text string `json:"text"`
						} `json:"content"`
					} `json:"update"`
				}
				if json.Unmarshal(update, &envelope) == nil && envelope.Update.Kind == "agent_message_chunk" {
					assistantText.WriteString(envelope.Update.Content.Text)
				}
			}
			if !updatesContain(updates[beforePromptUpdates:], "pwd") || !strings.Contains(observed.String(), after) || strings.Contains(observed.String(), before) || !strings.Contains(assistantText.String(), marker) {
				t.Fatalf("continued session did not prove history and new working directory: called pwd=%t new=%t old=%t marker=%t", updatesContain(updates[beforePromptUpdates:], "pwd"), strings.Contains(observed.String(), after), strings.Contains(observed.String(), before), strings.Contains(assistantText.String(), marker))
			}
		})
	}
}

func updatesContain(updates []json.RawMessage, value string) bool {
	for _, update := range updates {
		var envelope struct {
			Update struct {
				Kind string `json:"sessionUpdate"`
			} `json:"update"`
		}
		if json.Unmarshal(update, &envelope) == nil && envelope.Update.Kind == "tool_call" && strings.Contains(string(update), value) {
			return true
		}
	}
	return false
}

func launchLiveCopilot(t *testing.T, executable, project, isolatedHome string, environment []string) *copilotacp.Controller {
	t.Helper()
	controller, err := copilotacp.Launch(context.Background(), copilotacp.LaunchOptions{
		Executable: executable, Directory: project, Environment: environment, CloseGrace: 3 * time.Second,
		Args: []string{"--acp", "--allow-all", "--model", "auto", "--reasoning-effort", "low", "--disable-builtin-mcps", "--no-custom-instructions", "--no-auto-update", "--no-color", "--log-level", "debug", "--log-dir", filepath.Join(isolatedHome, "logs"), "-C", project},
	})
	if err != nil {
		t.Fatal(err)
	}
	return controller
}

func closeController(t *testing.T, controller *copilotacp.Controller) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := controller.Close(ctx); err != nil {
		t.Fatal(err)
	}
}

func liveContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func liveAttachContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func copilotDiagnostics(root, secret string) string {
	var output strings.Builder
	_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil || entry.IsDir() || output.Len() >= 8<<10 {
			return nil
		}
		file, err := os.Open(path)
		if err != nil {
			return nil
		}
		defer file.Close()
		scanner := bufio.NewScanner(file)
		for scanner.Scan() && output.Len() < 8<<10 {
			line := scanner.Text()
			lower := strings.ToLower(line)
			if !strings.Contains(lower, "mcp") && !strings.Contains(lower, "teamup") && !strings.Contains(lower, "error") && !strings.Contains(lower, "warn") {
				continue
			}
			if strings.Contains(lower, "authorization") || strings.Contains(lower, "bearer") || strings.Contains(lower, "token") {
				output.WriteString("[redacted credential-bearing diagnostic]\n")
				continue
			}
			output.WriteString(strings.ReplaceAll(line, secret, "[redacted]"))
			output.WriteByte('\n')
		}
		return nil
	})
	return output.String()
}
