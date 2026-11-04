//go:build linux

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/claude"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// configTreeSnapshot renders every file under the config folder as
// "relative name, mode, content" lines in name order; a missing folder is the
// empty snapshot.
func configTreeSnapshot(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		fmt.Fprintf(&b, "%s %v %q\n", rel, info.Mode(), data)
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return b.String()
}

func TestClaudeBootstrapWithoutAdapterPermissionBlackBox(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping managed Claude authorization black box in short mode")
	}
	harness := newRuntimeHarness(t)
	// Setup files point at the absolute launcher that was invoked (install.md §9 rule 1); name it so the output does not depend on the machine.
	manager := testTeamupManager(t)
	harness.env = append(harness.env, "TEAMUP_MANAGER_EXECUTABLE="+manager)
	projectPath := harness.newProject(t, "claude-managed-authorization")
	selected, err := project.Discover(context.Background(), projectPath)
	if err != nil {
		t.Fatal(err)
	}
	// The runtime config is the whole .teamup/config folder (P2 D1); the
	// oracle compares every file in it, not one file that may be absent.
	configDir := filepath.Join(selected.Root, ".teamup", "config")
	configBefore := configTreeSnapshot(t, configDir)

	dryRun := harness.mustRun(t, projectPath, "connector", "claude", "install", "--dry-run")
	if !strings.Contains(dryRun, "Dry run only; no files were changed.") {
		t.Fatalf("dry-run output = %s", dryRun)
	}
	if configAfter := configTreeSnapshot(t, configDir); configAfter != configBefore {
		t.Fatalf("dry run changed project runtime config\nbefore=%s\nafter=%s", configBefore, configAfter)
	}
	if _, err := os.Stat(filepath.Join(projectPath, ".mcp.json")); !os.IsNotExist(err) {
		t.Fatalf("dry run created Claude MCP config: %v", err)
	}
	if _, err := os.Stat(filepath.Join(projectPath, ".claude")); !os.IsNotExist(err) {
		t.Fatalf("dry run created Claude project config: %v", err)
	}

	installed := harness.mustRun(t, projectPath, "connector", "claude", "install")
	if !strings.Contains(installed, "Claude connector installed for project "+selected.Binding.ProjectID) ||
		!strings.Contains(installed, "review them with /mcp and /hooks in Claude") {
		t.Fatalf("install output = %s", installed)
	}
	firstConfig := configTreeSnapshot(t, configDir)
	assertClaudeDiagnosticState(t, harness.mustRun(t, projectPath, "diagnostics", "--json"), "installed")
	firstMCP, err := os.ReadFile(filepath.Join(projectPath, ".mcp.json"))
	if err != nil || !bytes.Contains(firstMCP, []byte(`"TEAMUP_CLAUDE_CONNECTOR": "byoc-v1"`)) || !bytes.Contains(firstMCP, []byte(`"TEAMUP_EXPECTED_ROOM_ID": "`+selected.Binding.ProjectID+`"`)) || !bytes.Contains(firstMCP, []byte(`"command": "`+manager+`"`)) {
		t.Fatalf("Claude MCP bootstrap = %s, %v", firstMCP, err)
	}
	settingsPath := filepath.Join(projectPath, ".claude", "settings.json")
	firstSettings, err := os.ReadFile(settingsPath)
	if err != nil || !bytes.Contains(firstSettings, []byte(`"tool": "session_check"`)) ||
		!bytes.Contains(firstSettings, []byte(`"tool": "session_event"`)) ||
		!bytes.Contains(firstSettings, []byte(`"UserPromptSubmit"`)) ||
		// P4b-own: the UserPromptSubmit hook passes the whole prompt, which
		// carries the batch header that confirms a landing (interfaces/
		// p4b-own.yaml session_event_input.prompt, proven by P-B2).
		!bytes.Contains(firstSettings, []byte(`${prompt}`)) ||
		!bytes.Contains(firstSettings, []byte(`"StopFailure"`)) ||
		!bytes.Contains(firstSettings, []byte(`"PreToolUse"`)) ||
		!bytes.Contains(firstSettings, []byte(`"native_subject": "${session_id}"`)) {
		t.Fatalf("Claude hook bootstrap = %s, %v", firstSettings, err)
	}

	second := harness.mustRun(t, projectPath, "connector", "claude", "install")
	if !strings.Contains(second, "Claude connector installed for project "+selected.Binding.ProjectID) {
		t.Fatalf("second install output = %s", second)
	}
	secondConfig := configTreeSnapshot(t, configDir)
	if secondConfig != firstConfig {
		t.Fatalf("idempotent install changed runtime config\nfirst=%s\nsecond=%s", firstConfig, secondConfig)
	}
	secondMCP, err := os.ReadFile(filepath.Join(projectPath, ".mcp.json"))
	if err != nil || !bytes.Equal(secondMCP, firstMCP) {
		t.Fatalf("idempotent install changed MCP config\nfirst=%s\nsecond=%s\nerr=%v", firstMCP, secondMCP, err)
	}
	secondSettings, err := os.ReadFile(settingsPath)
	if err != nil || !bytes.Equal(secondSettings, firstSettings) {
		t.Fatalf("idempotent install changed Claude settings\nfirst=%s\nsecond=%s\nerr=%v", firstSettings, secondSettings, err)
	}
	// The --compatibility-submit on/off/preserve checks were withdrawn for
	// P4b-own: connector.md §4.3 removes the flag and compatibility.go.

	uninstalled := harness.mustRun(t, projectPath, "connector", "claude", "uninstall")
	if !strings.Contains(uninstalled, "Claude connector uninstalled for project "+selected.Binding.ProjectID) {
		t.Fatalf("uninstall output = %s", uninstalled)
	}
	assertClaudeDiagnosticState(t, harness.mustRun(t, projectPath, "diagnostics", "--json"), "not_installed")
	removedMCP, err := os.ReadFile(filepath.Join(projectPath, ".mcp.json"))
	if err != nil || bytes.Contains(removedMCP, []byte(`"teamup"`)) {
		t.Fatalf("Claude MCP uninstall = %s, %v", removedMCP, err)
	}
	removedSettings, err := os.ReadFile(settingsPath)
	if err != nil || bytes.Contains(removedSettings, []byte(`"session_check"`)) || bytes.Contains(removedSettings, []byte(`"session_event"`)) {
		t.Fatalf("Claude hook uninstall = %s, %v", removedSettings, err)
	}
}

func assertClaudeDiagnosticState(t *testing.T, output, installState string) {
	t.Helper()
	var report struct {
		Connectors []struct {
			AdapterID      string `json:"adapter_id"`
			InstallState   string `json:"install_state"`
			EvidenceStatus string `json:"evidence_status"`
			NativeRoutes   []struct {
				Route string `json:"route"`
			} `json:"native_routes"`
		} `json:"connectors"`
	}
	if err := json.Unmarshal([]byte(output), &report); err != nil {
		t.Fatalf("decode diagnostics: %v; output=%s", err, output)
	}
	for _, connector := range report.Connectors {
		if connector.AdapterID != claude.AdapterID {
			continue
		}
		// P4f / P6-1: the diagnostic wake-route evidence is retired. The
		// profile reports landing verified and carries no native routes
		// (dev-notes b5b112c).
		if connector.InstallState != installState ||
			connector.EvidenceStatus != "landing verified (P4a-2, P6-1)" || len(connector.NativeRoutes) != 0 {
			t.Fatalf("Claude diagnostics = %+v", connector)
		}
		return
	}
	t.Fatalf("Claude diagnostics missing: %s", output)
}

func TestClaudeBYOCConnectorUsesHarnessEnvironmentAndAdvertisesNoDelivery(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Claude BYOC connector process fixture in short mode")
	}
	harness := newRuntimeHarness(t)
	projectPath := harness.newProject(t, "claude-byoc-connector")
	harness.deferDown(t, projectPath)
	harness.mustRun(t, projectPath, "connector", "claude", "install")
	// Hold the server: the mailbox checks below are reads, and reads never
	// start it or extend its short test idle timeout.
	harness.mustRun(t, projectPath, "server", "up", "-d")
	selected, err := project.Discover(context.Background(), projectPath)
	if err != nil {
		t.Fatal(err)
	}

	const sessionID = "123e4567-e89b-12d3-a456-426614174000"
	command := harness.command(projectPath, []string{
		"CLAUDE_CODE_SESSION_ID=" + sessionID,
		"CLAUDE_PROJECT_DIR=" + projectPath,
		"TEAMUP_EXPECTED_ROOM_ID=" + selected.Binding.ProjectID,
	}, "connector", "claude", "mcp")
	client := mcp.NewClient(&mcp.Implementation{Name: "claude-byoc-blackbox", Version: "1"}, nil)
	connectCtx, cancelConnect := context.WithTimeout(context.Background(), 10*time.Second)
	session, err := client.Connect(connectCtx, &mcp.CommandTransport{Command: command}, nil)
	cancelConnect()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })

	// P6: a fresh conversation is refused until it joins; every room tool
	// carries the conversation's session_id.
	refused, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "status", Arguments: map[string]any{"session_id": sessionID}})
	if err != nil || !refused.IsError || !strings.Contains(claudeToolText(refused), "has not joined") {
		t.Fatalf("unjoined status = %+v, %v", refused, err)
	}
	claudeJoinSession(t, session, sessionID)
	status, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "status", Arguments: map[string]any{"session_id": sessionID}})
	if err != nil || status.IsError {
		t.Fatalf("status = %+v, %v", status, err)
	}
	// P4b-own (connector.md §4.3, §5): with no route the status ends with
	// `Recent problems:` carrying the once-per-start no-route diagnostic; the
	// receipt before it is unchanged.
	statusText := blackboxInboxText(status, err)
	receiptText, problems, hasProblems := strings.Cut(statusText, "\nRecent problems:")
	statusJSON := blackboxReceiptJSON(t, strings.TrimSpace(receiptText))
	if !strings.Contains(statusJSON, `"native_subject":"`+sessionID+`"`) ||
		strings.Contains(statusJSON, `"delivery_method"`) {
		t.Fatalf("status = %s, %v", statusJSON, err)
	}
	if !hasProblems || !strings.Contains(problems, "Claude Code offers no way to receive mail in this session; read it with the inbox tool.") {
		t.Fatalf("with no route the status shows the no-route diagnostic under Recent problems: %s", statusText)
	}
	membersOutput := harness.mustRun(t, projectPath, "chat", "members", "--json")
	var members struct {
		Members []struct {
			ID          string `json:"id"`
			DisplayName string `json:"display_name"`
			Membership  string `json:"membership"`
			ControlMode string `json:"control_mode"`
			Presence    string `json:"presence"`
			Activity    *struct {
				Status     string          `json:"status"`
				ObservedAt json.RawMessage `json:"observed_at"`
				Historical bool            `json:"historical"`
			} `json:"activity"`
		} `json:"members"`
	}
	if err := json.Unmarshal([]byte(membersOutput), &members); err != nil {
		t.Fatal(err)
	}
	memberID := ""
	for _, member := range members.Members {
		if member.DisplayName == "Claude "+sessionID[:8] {
			// No native lifecycle event has occurred: MCP attachment proves
			// connectivity, not that this conversation is idle or working.
			if memberID != "" || member.ID == "" || member.Membership != "active" || member.ControlMode != "byoc" ||
				member.Presence != "online" || member.Activity == nil || member.Activity.Status != "unknown" ||
				string(member.Activity.ObservedAt) != "null" || member.Activity.Historical {
				t.Fatalf("BYOC attachment fabricated native activity or duplicate identity: %+v", member)
			}
			memberID = member.ID
		}
	}
	channelsOutput := harness.mustRun(t, projectPath, "chat", "channels", "--json")
	var channels struct {
		Channels []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"channels"`
	}
	if err := json.Unmarshal([]byte(channelsOutput), &channels); err != nil {
		t.Fatal(err)
	}
	channelID := ""
	for _, channel := range channels.Channels {
		if channel.Name == "global" {
			channelID = channel.ID
		}
	}
	if memberID == "" || channelID == "" {
		t.Fatalf("missing BYOC member/channel: members=%s channels=%s", membersOutput, channelsOutput)
	}
	// Without a native route the message waits in the recipient's mailbox
	// (connector.md §4.3: route none). P4b-own removed the unread summary in
	// the prompt hook's additionalContext, so the hook adds nothing.
	sent := decodeBlackboxAdmission(t, harness.mustRun(t, projectPath, "chat", "send", "--channel", channelID, "--to", memberID,
		"--text", "pull-only instruction", "--priority", "normal", "--json"), memberID)
	assertClaudePromptContext(t, session, sessionID, "")
	inbox, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "inbox", Arguments: map[string]any{"session_id": sessionID, "after_sequence": 0, "limit": 10},
	})
	inboxText := blackboxInboxText(inbox, err)
	if err != nil || inbox.IsError || !strings.Contains(inboxText, "pull-only instruction") {
		t.Fatalf("pull-only inbox = %s, %v", inboxText, err)
	}
	// A whole-body inbox read marks the message Seen (P4 R-42, P5 R-35).
	if state := waitBlackboxReadState(t, harness, projectPath, sent.Message.ID, memberID, "seen"); state != "seen" {
		t.Fatalf("pull-only read state after inbox read = %q", state)
	}

	wrongCommand := harness.command(projectPath, []string{
		"CLAUDE_CODE_SESSION_ID=not-a-uuid",
		"CLAUDE_PROJECT_DIR=" + projectPath,
		"TEAMUP_EXPECTED_ROOM_ID=" + selected.Binding.ProjectID,
	}, "connector", "claude", "mcp")
	wrongOutput, wrongErr := wrongCommand.CombinedOutput()
	if wrongErr == nil || !strings.Contains(string(wrongOutput), "CLAUDE_CODE_SESSION_ID must be a canonical Claude session UUID") {
		t.Fatalf("invalid identity err=%v output=%s", wrongErr, wrongOutput)
	}
}

// TestClaudeBYOCConnectorUsesNativeSessionSocketForWakeUps was withdrawn for
// P4b-own (system/connector.md §4.3, interfaces/p4b-own.yaml, dev-notes
// 045f1ac): it required a content-free numbered `Teamup: N unread … (wake N)`
// socket wake, no body in the prompt, and the unread summary as the prompt
// hook's additionalContext; §4.3 removes the wake loop and that context and
// lands the FMT-31 batch, accepted by the UserPromptSubmit hook. Its kept
// properties are in cmd/teamup-core/p4b_own_blackbox_test.go (tag p4bown):
// the socket auth and user frames (TestP4bOwnSocketAcceptedByHook), one
// hand-over with no repeat, and no additionalContext.

// assertClaudePromptContext runs the UserPromptSubmit hook and checks the
// unread summary it adds as context; an empty want means no context at all.
func assertClaudePromptContext(t *testing.T, session *mcp.ClientSession, sessionID, want string) {
	t.Helper()
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "session_event", Arguments: map[string]any{
		"native_subject": sessionID, "event": "user_prompt_submit", "prompt": "an ordinary prompt typed by the person",
	}})
	if err != nil || result.IsError {
		t.Fatalf("prompt hook = %+v %s, %v", result, claudeToolText(result), err)
	}
	text := claudeToolText(result)
	if want == "" {
		if strings.Contains(text, "additionalContext") {
			t.Fatalf("prompt hook added context with nothing unread: %s", text)
		}
		return
	}
	var output struct {
		HookSpecificOutput struct {
			HookEventName     string `json:"hookEventName"`
			AdditionalContext string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(text), &output); err != nil || output.HookSpecificOutput.HookEventName != "UserPromptSubmit" ||
		output.HookSpecificOutput.AdditionalContext != want {
		t.Fatalf("prompt hook context = %s, want %q (%v)", text, want, err)
	}
}

// claudeJoinSession joins a Claude BYOC conversation through its join tool.
func claudeJoinSession(t *testing.T, session *mcp.ClientSession, sessionID string) {
	t.Helper()
	joined, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "join", Arguments: map[string]any{
		"session_id": sessionID, "idempotency_key": "blackbox-join",
	}})
	if err != nil || joined == nil || joined.IsError {
		t.Fatalf("join = %+v, %v", joined, err)
	}
	text := claudeToolText(joined)
	if joined.StructuredContent != nil || len(joined.Content) != 1 || !strings.Contains(text, `"outcome":"joined_ready"`) || !strings.Contains(text, `"room_instructions":`) {
		t.Fatalf("join is not one whole text receipt: %s", text)
	}
}

func claudeToolText(result *mcp.CallToolResult) string {
	if result == nil {
		return ""
	}
	var parts []string
	for _, content := range result.Content {
		if text, ok := content.(*mcp.TextContent); ok {
			parts = append(parts, text.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// TestManagedClaudeConnectorWakeUpBlackBox and
// TestManagedClaudeConnectorDriverFailureBlackBox, with their private driver
// fixture, were withdrawn for P6-1 (system/host.md §8/§9, connector.md §1,
// dev-notes d75a42a; P6 R-38). They started the managed connector with
// --session-id/--binding-id/--driver-socket and the managed-context
// protocol, attached through the attach tool, published activity from the
// connector, rotated binding/acquisition authority, and woke through the
// driver socket. P6-1 replaces all of that: the managed start reads
// TEAMUP_MANAGED_* and attaches by subject with hello/joined on the managed
// link (acceptance/followup B13a-d, tag p6one); busy/idle come from the
// host; binding and acquisition IDs are deleted (R-38); managed landing is
// the link's land/land_result (P4b acceptance). The kept property, one
// stable member across a connector restart, is B13d.

// blackboxAdmission is what a send returns in the mailbox model: the admitted
// message with one read state per recipient, and no per-recipient delivery.
type blackboxAdmission struct {
	Message struct {
		ID               string `json:"id"`
		AcceptedSequence int64  `json:"accepted_sequence"`
		SenderMemberID   string `json:"sender_member_id"`
		ReadState        []struct {
			MemberID string  `json:"member_id"`
			SeenAt   *string `json:"seen_at"`
		} `json:"read_state"`
	} `json:"message"`
}

// decodeBlackboxAdmission checks a send returned at admission with the single
// recipient unread.
func decodeBlackboxAdmission(t *testing.T, output, recipientID string) blackboxAdmission {
	t.Helper()
	var admission blackboxAdmission
	if err := json.Unmarshal([]byte(output), &admission); err != nil || admission.Message.ID == "" ||
		admission.Message.AcceptedSequence < 1 || admission.Message.SenderMemberID == "" ||
		len(admission.Message.ReadState) != 1 || admission.Message.ReadState[0].MemberID != recipientID ||
		admission.Message.ReadState[0].SeenAt != nil ||
		strings.Contains(output, `"recipient_results"`) || strings.Contains(output, `"delivery_id"`) {
		t.Fatalf("admission = %s, %v", output, err)
	}
	return admission
}

// waitBlackboxReadState polls the recipient's state until it is want (the Seen
// mark follows the tool read asynchronously) or ten seconds pass, and returns
// the last state seen.
func waitBlackboxReadState(t *testing.T, harness *runtimeHarness, projectPath, messageID, memberID, want string) string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		state := blackboxReadState(t, harness, projectPath, messageID, memberID)
		if state == want || time.Now().After(deadline) {
			return state
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// blackboxReadState returns one recipient's mailbox state for a message.
func blackboxReadState(t *testing.T, harness *runtimeHarness, projectPath, messageID, memberID string) string {
	t.Helper()
	output := harness.mustRun(t, projectPath, "chat", "show", messageID, "--json")
	type readState struct {
		MemberID string  `json:"member_id"`
		SeenAt   *string `json:"seen_at"`
	}
	var shown struct {
		ReadState []readState `json:"read_state"`
		Message   *struct {
			ReadState []readState `json:"read_state"`
		} `json:"message"`
	}
	if err := json.Unmarshal([]byte(output), &shown); err != nil {
		t.Fatalf("show %s: %v; output=%s", messageID, err, output)
	}
	states := shown.ReadState
	if shown.Message != nil {
		states = shown.Message.ReadState
	}
	for _, state := range states {
		if state.MemberID == memberID {
			if state.SeenAt != nil {
				return "seen"
			}
			return "unseen"
		}
	}
	t.Fatalf("message %s has no read state for %s: %s", messageID, memberID, output)
	return ""
}

// blackboxUnreadSummary is the wake-up line for one unread message from the
// given sender, as connectorchat.FormatMailboxSummary renders it.
func blackboxUnreadSummary(t *testing.T, harness *runtimeHarness, projectPath, senderID string) string {
	t.Helper()
	output := harness.mustRun(t, projectPath, "chat", "members", "--json")
	var page struct {
		Members []struct {
			ID          string `json:"id"`
			DisplayName string `json:"display_name"`
		} `json:"members"`
	}
	if err := json.Unmarshal([]byte(output), &page); err != nil {
		t.Fatal(err)
	}
	for _, member := range page.Members {
		if member.ID == senderID {
			return "Teamup: 1 unread; from " + member.DisplayName + ". Read inbox."
		}
	}
	t.Fatalf("sender %s not found: %s", senderID, output)
	return ""
}

// blackboxTwoUnreadSummary is the content-free line for a batch of two unread
// messages from the sender blackboxUnreadSummary names.
func blackboxTwoUnreadSummary(oneUnread string) string {
	return strings.Replace(oneUnread, "1 unread", "2 unread", 1)
}

func expectBlackboxActivity(t *testing.T, harness *runtimeHarness, projectPath, memberID, want string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	last := ""
	for time.Now().Before(deadline) {
		var page struct {
			Members []struct {
				ID       string `json:"id"`
				Activity *struct {
					Status     string  `json:"status"`
					ObservedAt *string `json:"observed_at"`
				} `json:"activity"`
			} `json:"members"`
		}
		if err := json.Unmarshal([]byte(harness.mustRun(t, projectPath, "chat", "members", "--json")), &page); err != nil {
			t.Fatal(err)
		}
		for _, member := range page.Members {
			if member.ID == memberID && member.Activity != nil {
				last = member.Activity.Status
				if last == want && member.Activity.ObservedAt != nil {
					return
				}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("member %s activity = %q, want %q with an observation time", memberID, last, want)
}

func blackboxMemberID(t *testing.T, harness *runtimeHarness, projectPath, displayName string) string {
	t.Helper()
	output := harness.mustRun(t, projectPath, "chat", "members", "--json")
	var page struct {
		Members []struct {
			ID          string `json:"id"`
			DisplayName string `json:"display_name"`
		} `json:"members"`
	}
	if err := json.Unmarshal([]byte(output), &page); err != nil {
		t.Fatal(err)
	}
	for _, member := range page.Members {
		if member.DisplayName == displayName {
			return member.ID
		}
	}
	t.Fatalf("member %q not found: %s", displayName, output)
	return ""
}

func blackboxChannelID(t *testing.T, harness *runtimeHarness, projectPath, name string) string {
	t.Helper()
	output := harness.mustRun(t, projectPath, "chat", "channels", "--json")
	var page struct {
		Channels []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"channels"`
	}
	if err := json.Unmarshal([]byte(output), &page); err != nil {
		t.Fatal(err)
	}
	for _, channel := range page.Channels {
		if channel.Name == name {
			return channel.ID
		}
	}
	t.Fatalf("channel %q not found: %s", name, output)
	return ""
}

// blackboxInboxText is a mailbox tool's single text result; mailbox tools
// return no structured content.
func blackboxInboxText(result *mcp.CallToolResult, err error) string {
	if err != nil || result == nil {
		return ""
	}
	if result.StructuredContent != nil {
		return "unexpected structured content"
	}
	return claudeToolText(result)
}
