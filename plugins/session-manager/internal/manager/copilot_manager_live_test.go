//go:build linux

package manager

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

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/copilotacp"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

// TestLiveCopilotManagedRoundTrip is the promotion gate for exact ACP
// create/release/load and persistent Teamup presence. It uses two short
// onboarding turns and stores native conversations only in an isolated home.
func TestLiveCopilotManagedRoundTrip(t *testing.T) {
	if os.Getenv("TEAMUP_RUN_COPILOT_MANAGER_LIVE") != "1" {
		t.Skip("set TEAMUP_RUN_COPILOT_MANAGER_LIVE=1 to run the disposable managed Copilot gate")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	copilotBinary, err := exec.LookPath("copilot")
	if err != nil {
		copilotBinary = filepath.Join(home, ".bun", "bin", "copilot")
	}
	if info, statErr := os.Stat(copilotBinary); statErr != nil || !info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 {
		t.Fatal("Copilot CLI is not installed")
	}
	sourceConfig := filepath.Join(home, ".copilot", "config.json")
	if _, err = os.Stat(sourceConfig); err != nil {
		t.Fatal("Copilot authentication configuration is unavailable")
	}
	root, _ := repositoryRoots(t)
	artifacts := privateLiveDirectory(t, "teamup-copilot-manager-live.")
	teamupBinary := buildLiveBinary(t, root, "./cmd/teamup-core", filepath.Join(artifacts, "teamup"))
	workspace := filepath.Join(artifacts, "workspace")
	isolatedCopilotHome := filepath.Join(artifacts, "copilot-home")
	logDirectory := filepath.Join(artifacts, "copilot-logs")
	for _, directory := range []string{workspace, isolatedCopilotHome, logDirectory, filepath.Join(artifacts, "config"), filepath.Join(artifacts, "data"), filepath.Join(artifacts, "state"), filepath.Join(artifacts, "run"), filepath.Join(artifacts, "manager-state")} {
		if err = os.Mkdir(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err = os.Symlink(sourceConfig, filepath.Join(isolatedCopilotHome, "config.json")); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{
		"XDG_CONFIG_HOME": filepath.Join(artifacts, "config"),
		"XDG_DATA_HOME":   filepath.Join(artifacts, "data"),
		"XDG_STATE_HOME":  filepath.Join(artifacts, "state"),
		"XDG_RUNTIME_DIR": filepath.Join(artifacts, "run"),
		"COPILOT_HOME":    isolatedCopilotHome,
	} {
		t.Setenv(name, value)
	}
	projectID := initializeLiveProject(t, teamupBinary, workspace)
	if output, commandErr := runLiveCommand(workspace, teamupBinary, "connector", "copilot", "install"); commandErr != nil {
		t.Fatalf("authorize managed Copilot connector: %v (%s)", commandErr, output)
	}
	t.Cleanup(func() { _, _ = runLiveCommand(workspace, teamupBinary, "server", "down", "--force") })

	statePath := filepath.Join(artifacts, "manager-state", "state.sqlite3")
	state, err := store.Open(context.Background(), statePath, projectID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	document := config.Document{
		FormatVersion: config.FormatVersion, StatePath: statePath, Workspace: workspace,
		Profiles: map[string]config.Profile{"copilot-live": {
			Adapter:   config.CopilotAdapterID,
			Workspace: workspace, CopilotBinary: copilotBinary, TeamupBinary: selectedLiveCoreBinary(workspace),
			Model: "auto", ReasoningEffort: "low", Sandbox: "danger-full-access", ApprovalPolicy: "never",
		}},
	}
	copilotRuntime := NewLocalCopilotRuntime(os.Environ())
	copilotRuntime.logDirectory = logDirectory
	manager, err := NewMultiHarnessManager(state, document, &fakeRuntime{}, nil, copilotRuntime)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = manager.CloseOwned(closeCtx)
	})

	gateCtx, cancelGate := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancelGate()
	spawnOutcome := manager.Spawn(gateCtx, SpawnRequest{
		CommandID: "cmd_copilot_live_spawn", InputDigest: testDigest("copilot-live-spawn"), Input: operations.SpawnInput{HarnessID: "copilot", ProfileID: "copilot-live"},
	})
	if spawnOutcome.Terminal != "succeeded" {
		t.Fatalf("outcome=%+v diagnostics=%s", spawnOutcome, managerCopilotDiagnostics(logDirectory))
	}
	managed := successfulProjection(t, spawnOutcome)
	if managed.AdapterVersion != "1" || managed.MemberID == nil || managed.NativeConversationID == nil {
		t.Fatalf("managed projection omitted identity: %+v", managed)
	}
	if binding, readErr := state.Get(gateCtx, managed.BindingID); readErr != nil || binding.NativeLocator != *managed.NativeConversationID {
		t.Fatalf("managed projection changed the exact native ID: binding=%+v err=%v", binding, readErr)
	}
	waitForLiveEvidence(t, gateCtx, "Copilot persistent presence", func() bool {
		output, commandErr := runLiveCommand(workspace, teamupBinary, "chat", "members", "--json")
		return commandErr == nil && liveMembersOnline(output, *managed.MemberID)
	})
	channelID := liveGlobalChannel(t, workspace, teamupBinary)
	marker := "teamup-copilot-managed-reply-41d2"
	prompt := "Use the Teamup room_snapshot tool to identify the human member, then call the Teamup send tool in the global channel to send that human exactly this text: " + marker + ". Do not merely answer this native prompt."
	if output, commandErr := runLiveCommand(workspace, teamupBinary,
		"chat", "send", "--channel", channelID, "--to", *managed.MemberID,
		"--text", prompt, "--delivery-method", "copilot/execute-prompt", "--contract-version", "1", "--delivery-arguments", "{}", "--json"); commandErr != nil {
		t.Fatalf("send managed Copilot delivery: %v (%s)", commandErr, output)
	}
	waitForLiveEvidence(t, gateCtx, "Copilot prompt delivery terminal", func() bool {
		output, commandErr := runLiveCommand(workspace, teamupBinary, "chat", "deliveries", "--recipient", *managed.MemberID, "--state", "succeeded", "--json")
		return commandErr == nil && strings.Contains(output, `"stop_reason":"end_turn"`)
	})
	waitForLiveEvidence(t, gateCtx, "Copilot Teamup reply", func() bool {
		output, commandErr := runLiveCommand(workspace, teamupBinary, "chat", "history", "--limit", "100", "--json")
		return commandErr == nil && strings.Count(output, marker) >= 2
	})
	waitForLiveEvidence(t, gateCtx, "Copilot native terminal state", func() bool {
		manager.mu.Lock()
		control := manager.copilotControls[managed.BindingID]
		manager.mu.Unlock()
		return control != nil && control.controller.Idle()
	})
	secondOutcome := manager.Spawn(gateCtx, SpawnRequest{
		CommandID: "cmd_copilot_live_second", InputDigest: testDigest("copilot-live-second"), Input: operations.SpawnInput{HarnessID: "copilot", ProfileID: "copilot-live"},
	})
	if secondOutcome.Terminal != "succeeded" {
		t.Fatalf("second outcome=%+v diagnostics=%s", secondOutcome, managerCopilotDiagnostics(logDirectory))
	}
	second := successfulProjection(t, secondOutcome)
	if second.AdapterVersion != "1" || second.MemberID == nil || second.NativeConversationID == nil || *second.MemberID == *managed.MemberID || *second.NativeConversationID == *managed.NativeConversationID {
		t.Fatalf("simultaneous bindings were not isolated: first=%+v second=%+v", managed, second)
	}
	waitForLiveEvidence(t, gateCtx, "two isolated Copilot presences", func() bool {
		output, commandErr := runLiveCommand(workspace, teamupBinary, "chat", "members", "--json")
		return commandErr == nil && liveMembersOnline(output, *managed.MemberID, *second.MemberID)
	})
	_ = successfulProjection(t, manager.Mutate(gateCtx, MutationRequest{
		CommandID: "cmd_copilot_live_second_release", InputDigest: testDigest("copilot-live-second-release"), Operation: "controller.release",
		Input: operations.MutationInput{BindingID: second.BindingID, ExpectedRevision: second.Revision},
	}))
	waitForLiveEvidence(t, gateCtx, "first Copilot presence survives peer release", func() bool {
		output, commandErr := runLiveCommand(workspace, teamupBinary, "chat", "members", "--json")
		return commandErr == nil && liveMembersOnline(output, *managed.MemberID)
	})
	released := successfulProjection(t, manager.Mutate(gateCtx, MutationRequest{
		CommandID: "cmd_copilot_live_release", InputDigest: testDigest("copilot-live-release"), Operation: "controller.release",
		Input: operations.MutationInput{BindingID: managed.BindingID, ExpectedRevision: managed.Revision},
	}))
	acquired := successfulProjection(t, manager.Mutate(gateCtx, MutationRequest{
		CommandID: "cmd_copilot_live_acquire", InputDigest: testDigest("copilot-live-acquire"), Operation: "controller.acquire",
		Input: operations.MutationInput{BindingID: managed.BindingID, ExpectedRevision: released.Revision},
	}))
	if acquired.AdapterVersion != "1" || acquired.NativeConversationID == nil || *acquired.NativeConversationID != *managed.NativeConversationID || acquired.MemberID == nil || *acquired.MemberID != *managed.MemberID {
		t.Fatalf("exact acquire changed identity: before=%+v after=%+v", managed, acquired)
	}
	_ = successfulProjection(t, manager.Mutate(gateCtx, MutationRequest{
		CommandID: "cmd_copilot_live_final_release", InputDigest: testDigest("copilot-live-final-release"), Operation: "controller.release",
		Input: operations.MutationInput{BindingID: managed.BindingID, ExpectedRevision: acquired.Revision},
	}))

	profile, err := copilotRuntime.Prepare(document.Profiles["copilot-live"])
	if err != nil {
		t.Fatal(err)
	}
	rawBridge, err := copilotRuntime.OpenBridge(context.Background(), profile)
	if err != nil {
		t.Fatal(err)
	}
	rawAcquisition := nativeAcquisition{manager: manager}
	rawController, capabilities, err := manager.launchCopilot(gateCtx, &rawAcquisition, profile)
	if err != nil {
		t.Fatal(err)
	}
	if !capabilities.ListSessions {
		t.Fatal("Copilot ACP did not advertise session listing")
	}
	rawSession, err := rawController.NewSession(gateCtx, workspace, []copilotacp.MCPServer{rawBridge.MCPServer()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = rawController.Prompt(gateCtx, rawSession.ID, "Reply with exactly READY. Do not call any tool."); err != nil {
		t.Fatal(err)
	}
	if err = rawController.Close(gateCtx); err != nil {
		t.Fatal(err)
	}
	if err = rawBridge.Close(gateCtx); err != nil {
		t.Fatal(err)
	}
	rawReference := rawSession.ID
	enrolled := successfulProjection(t, manager.Enroll(gateCtx, EnrollRequest{
		CommandID: "cmd_copilot_live_enroll", InputDigest: testDigest("copilot-live-enroll"),
		Input: operations.EnrollInput{HarnessID: "copilot", ProfileID: "copilot-live", NativeConversationID: rawReference},
	}))
	if enrolled.AdapterVersion != "1" || enrolled.NativeConversationID == nil || *enrolled.NativeConversationID != rawReference || enrolled.MemberID == nil || enrolled.ControllerState != "ready" || enrolled.AttachmentState != "online" {
		t.Fatalf("enrolled pre-existing Copilot session = %+v", enrolled)
	}
	_ = successfulProjection(t, manager.Mutate(gateCtx, MutationRequest{
		CommandID: "cmd_copilot_live_enroll_release", InputDigest: testDigest("copilot-live-enroll-release"), Operation: "controller.release",
		Input: operations.MutationInput{BindingID: enrolled.BindingID, ExpectedRevision: enrolled.Revision},
	}))
}

func liveMembersOnline(raw string, memberIDs ...string) bool {
	var page struct {
		Members []struct {
			ID     string `json:"id"`
			Online bool   `json:"online"`
		} `json:"members"`
	}
	if json.Unmarshal([]byte(raw), &page) != nil {
		return false
	}
	found := make(map[string]bool, len(memberIDs))
	for _, member := range page.Members {
		if member.Online {
			found[member.ID] = true
		}
	}
	for _, memberID := range memberIDs {
		if !found[memberID] {
			return false
		}
	}
	return true
}

func managerCopilotDiagnostics(root string) string {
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
			output.WriteString(line)
			output.WriteByte('\n')
		}
		return nil
	})
	return output.String()
}
