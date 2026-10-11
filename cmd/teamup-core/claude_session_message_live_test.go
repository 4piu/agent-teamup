//go:build linux

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Run explicitly with TEAMUP_RUN_CLAUDE_SESSION_MESSAGE_LIVE=1. The gate uses
// one disposable Haiku/low background session. It deliberately does not set
// crossSessionInbound=accept: the persistent Teamup MCP child must be accepted
// through Claude's own-child socket rule and exact per-session token.
func TestLiveClaudeNativeSessionMessageDelivery(t *testing.T) {
	if os.Getenv("TEAMUP_RUN_CLAUDE_SESSION_MESSAGE_LIVE") != "1" {
		t.Skip("set TEAMUP_RUN_CLAUDE_SESSION_MESSAGE_LIVE=1 to run the authenticated Claude native-session gate")
	}
	if testing.Short() {
		t.Skip("skipping live Claude native-session gate in short mode")
	}
	claudeBinary, err := exec.LookPath("claude")
	if err != nil {
		t.Skip("claude is unavailable")
	}
	harness := newRuntimeHarness(t)
	// Claude refuses background sessions in an untrusted workspace. With
	// TEAMUP_CLAUDE_TRUSTED_DIR set (a folder the owner trusted in Claude), the
	// disposable project is an owned run-* folder inside it, removed afterwards.
	projectPath := ""
	if trusted := os.Getenv("TEAMUP_CLAUDE_TRUSTED_DIR"); trusted != "" {
		if !filepath.IsAbs(trusted) {
			t.Fatalf("TEAMUP_CLAUDE_TRUSTED_DIR must be absolute: %q", trusted)
		}
		runPath := filepath.Join(trusted, fmt.Sprintf("run-%d", time.Now().UnixNano()))
		t.Cleanup(func() {
			// Runs last: after a failure (including unknown ownership) the
			// run folder is kept as evidence instead of removed.
			if kept, err := finishOwnedRun(runPath, t.Failed()); err != nil {
				t.Errorf("remove owned trusted-folder run %s: %v", runPath, err)
			} else if kept {
				t.Logf("kept trusted-folder run %s for inspection", runPath)
			}
		})
		projectPath = harness.newProjectAt(t, runPath)
	} else {
		projectPath = harness.newProject(t, "claude-session-message-live")
	}
	claudeEnvironment := liveClaudeEnvironment(harness)
	harness.deferDown(t, projectPath)
	installClaudeConnector(t, harness, projectPath)
	settings, err := os.ReadFile(filepath.Join(projectPath, ".claude", "settings.json"))
	if err != nil || strings.Contains(string(settings), "crossSessionInbound") {
		t.Fatalf("native gate must not broaden Claude inbound settings: %v\n%s", err, settings)
	}

	debugLog := filepath.Join(harness.root, "claude-session-message-debug.log")
	name := fmt.Sprintf("teamup-native-%d", os.Getpid())
	// Owned cleanup is registered before launch and bounded; any failure to
	// stop, remove or purge is a test failure, not a silent leak.
	var handle string
	launchAttempted := false
	t.Cleanup(func() {
		commands := [][]string{{"project", "purge", "--yes", projectPath}}
		if handle != "" {
			commands = append([][]string{{"stop", handle}, {"rm", handle}}, commands...)
		}
		var steps []func() error
		for _, arguments := range commands {
			arguments := arguments
			steps = append(steps, func() error {
				output, err := runBounded(30*time.Second, "", claudeEnvironment, claudeBinary, arguments...)
				if arguments[0] == "project" && claudePurgeFoundNothing(output, err) {
					return nil // nothing was created for this project, so nothing to purge
				}
				if err != nil {
					return fmt.Errorf("Claude cleanup %v: %v\n%s", arguments, err, tailBytes(output, 4<<10))
				}
				return nil
			})
		}
		errs := runCleanupSteps(steps...)
		if launchAttempted && handle == "" {
			// A launch without a handle may still have started a session that
			// cannot be stopped by name: its ownership is unknown.
			errs = append(errs, fmt.Errorf("background launch reported no handle; a session may survive"))
		}
		if len(errs) > 0 {
			retainScratchOnCleanupFailure(t, harness, "incomplete Claude background cleanup (handle %q): %v", handle, errs)
		}
	})
	startCtx, cancelStart := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancelStart()
	start := exec.CommandContext(startCtx, claudeBinary,
		"--bg", "--name", name, "--model", "haiku", "--effort", "low",
		"--permission-mode", "dontAsk", "--no-chrome", "--setting-sources", "project",
		"--strict-mcp-config", "--mcp-config", filepath.Join(projectPath, ".mcp.json"),
		"--allowedTools", "mcp__teamup__join,mcp__teamup__status,mcp__teamup__send", "--debug-file", debugLog,
		"Call the Teamup join tool once with idempotency_key claude-native-join and session_id from the 'Teamup session_id' line in your context. Then call the Teamup status tool once with the same session_id, and reply exactly CLAUDE_NATIVE_READY. When a Teamup message later arrives, follow its instructions.",
	)
	start.Dir = projectPath
	start.Env = claudeEnvironment
	start.WaitDelay = 10 * time.Second
	launchAttempted = true
	output, err := start.CombinedOutput()
	// Take ownership of any session the launch created before judging it.
	handle = parseClaudeBackgroundHandle(output)
	if err != nil {
		t.Fatalf("start Claude native-session gate (handle %q): %v\n%s", handle, err, output)
	}
	if handle == "" {
		t.Fatalf("Claude background launch reported no session handle, so no session can be stopped by name: %q", output)
	}
	failWith := func(format string, args ...any) {
		t.Helper()
		snapshot, _ := harness.run(projectPath, nil, "chat", "snapshot", "--json")
		debug, _ := os.ReadFile(debugLog)
		t.Fatalf(format+"\nsnapshot=%s\nlogs=%s\ndebug tail=%s", append(args, snapshot,
			claudeBackgroundLogs(claudeBinary, handle, claudeEnvironment), tailBytes(debug, 8<<10))...)
	}

	// The model's own join: exactly one enrolled Claude member, with exactly
	// one recorded join intent, bound to the background session.
	var joined liveJoinedMember
	deadline := time.Now().Add(90 * time.Second)
	for {
		if members := readJoinedMembers(t, projectPath, "claude"); len(members) == 1 && members[0].Intents == 1 {
			joined = members[0]
			break
		} else if len(members) > 1 {
			failWith("more than one Claude member joined: %+v", members)
		}
		if time.Now().After(deadline) {
			failWith("the background Claude session never joined")
		}
		time.Sleep(250 * time.Millisecond)
	}
	// Consumption is proven only by an attributed reply to a message pushed
	// while the session is idle; a queue receipt alone never passes.
	if !waitForMemberIdle(t, harness, projectPath, joined.MemberID, 90*time.Second) {
		failWith("the joined Claude member %s did not become idle while attached", joined.MemberID)
	}
	channelID := claudeBYOCLiveChannel(t, harness, projectPath)
	sentJSON := harness.mustRun(t, projectPath, "chat", "send", "--channel", channelID, "--to", joined.MemberID,
		"--text", "Teamup probe: call the Teamup send tool once, with your session_id, to reply to this exact message (reply_to_message_id set to its ID) to its sender in the same channel, with text exactly CLAUDE_NATIVE_CONSUMED and idempotency_key claude-native-consumed.",
		"--priority", "normal", "--idempotency-key", "claude-native-probe", "--json")
	var sent struct {
		Message struct {
			ID             string `json:"id"`
			SenderMemberID string `json:"sender_member_id"`
		} `json:"message"`
	}
	if err := json.Unmarshal([]byte(sentJSON), &sent); err != nil || sent.Message.ID == "" {
		t.Fatalf("probe send: %v\n%s", err, sentJSON)
	}
	deadline = time.Now().Add(120 * time.Second)
	for {
		history := []byte(harness.mustRun(t, projectPath, "chat", "history", "--limit", "50", "--json"))
		if _, err := findLiveMessage(history, "CLAUDE_NATIVE_CONSUMED", joined.MemberID, channelID, []string{sent.Message.SenderMemberID}, &sent.Message.ID); err == nil {
			break
		} else if time.Now().After(deadline) {
			deliveries, _ := harness.run(projectPath, nil, "chat", "deliveries", "--recipient", joined.MemberID, "--json")
			failWith("no attributed reply to the pushed probe %s: %v\ndeliveries=%s", sent.Message.ID, err, deliveries)
		}
		time.Sleep(500 * time.Millisecond)
	}
	// This row is not a resume test: it shows only that handling the push
	// recorded no new join intent and left enrollment unchanged.
	if after := readJoinedMembers(t, projectPath, "claude"); len(after) != 1 || after[0] != joined {
		t.Fatalf("handling the pushed message changed enrollment: before=%+v after=%+v", joined, after)
	}
}

func waitForClaudeWorkState(harness *runtimeHarness, projectPath, state string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		snapshot, err := harness.run(projectPath, nil, "chat", "snapshot", "--json")
		if err == nil && strings.Contains(snapshot, state) {
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return false
}

func waitForClaudeConnectedMember(t *testing.T, harness *runtimeHarness, projectPath string, timeout time.Duration) string {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		membersOutput, err := harness.run(projectPath, nil, "chat", "members", "--json")
		if err == nil {
			var page struct {
				Members []struct {
					ID          string `json:"id"`
					DisplayName string `json:"display_name"`
				} `json:"members"`
			}
			if json.Unmarshal([]byte(membersOutput), &page) == nil {
				for _, member := range page.Members {
					if !strings.HasPrefix(member.DisplayName, "Claude ") {
						continue
					}
					snapshot, snapshotErr := harness.run(projectPath, nil, "chat", "snapshot", "--json")
					if snapshotErr == nil && strings.Contains(snapshot, member.ID) && strings.Contains(snapshot, `"membership":"active"`) && !strings.Contains(snapshot, `"methods"`) {
						return member.ID
					}
				}
			}
		}
		time.Sleep(250 * time.Millisecond)
	}
	return ""
}

func claudeBackgroundLogs(claudeBinary, handle string, environment []string) string {
	output, _ := runBounded(15*time.Second, "", environment, claudeBinary, "logs", handle)
	return string(tailBytes(output, 8<<10))
}

// waitForMemberIdle waits for this exact member to be idle while attached:
// active membership and a non-offline live status of "idle".
func waitForMemberIdle(t *testing.T, harness *runtimeHarness, projectPath, memberID string, timeout time.Duration) bool {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		snapshot, err := harness.run(projectPath, nil, "chat", "snapshot", "--json")
		if err == nil {
			var document struct {
				Live struct {
					Members []struct {
						ID       string `json:"id"`
						Presence string `json:"presence"`
						Activity *struct {
							Status     string `json:"status"`
							Historical bool   `json:"historical"`
						} `json:"activity"`
						Membership string `json:"membership"`
					} `json:"members"`
				} `json:"live"`
			}
			if json.Unmarshal([]byte(snapshot), &document) == nil {
				for _, member := range document.Live.Members {
					if member.ID == memberID && member.Membership == "active" && member.Presence == "online" &&
						member.Activity != nil && !member.Activity.Historical && member.Activity.Status == "idle" {
						return true
					}
				}
			}
		}
		time.Sleep(250 * time.Millisecond)
	}
	return false
}
