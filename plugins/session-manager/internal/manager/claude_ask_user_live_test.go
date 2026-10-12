package manager

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

// TestLiveClaudeManagedAsksUserByMessage pins UC-M7 end to end: a managed
// worker that needs the user's decision asks the human through a Teamup
// message (not a native ask tool), and the human's ordinary reply reaches it
// and completes the work.
func TestLiveClaudeManagedAsksUserByMessage(t *testing.T) {
	if os.Getenv("TEAMUP_RUN_CLAUDE_MANAGER_LIVE") != "1" {
		t.Skip("set TEAMUP_RUN_CLAUDE_MANAGER_LIVE=1 to run the disposable managed Claude gate")
	}
	claudeBinary, err := exec.LookPath("claude")
	if err != nil {
		t.Fatal(err)
	}
	originalEnvironment := os.Environ()
	root, pluginRoot := repositoryRoots(t)
	evidence := newRetainableLiveDirectory(t, "teamup-claude-ask-user-live.")
	artifacts := evidence.path
	teamupBinary := buildLiveBinary(t, root, "./cmd/teamup-core", filepath.Join(artifacts, "teamup"))
	managerBinary := buildLiveBinary(t, pluginRoot, "./cmd/teamup-session-manager", filepath.Join(artifacts, "teamup-session-manager"))

	workspace := filepath.Join(artifacts, "workspace")
	for _, directory := range []string{workspace, filepath.Join(artifacts, "config"), filepath.Join(artifacts, "data"), filepath.Join(artifacts, "state"), filepath.Join(artifacts, "run"), filepath.Join(artifacts, "manager-state")} {
		if err = os.Mkdir(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for name, value := range map[string]string{
		"XDG_CONFIG_HOME": filepath.Join(artifacts, "config"),
		"XDG_DATA_HOME":   filepath.Join(artifacts, "data"),
		"XDG_STATE_HOME":  filepath.Join(artifacts, "state"),
		"XDG_RUNTIME_DIR": filepath.Join(artifacts, "run"),
	} {
		t.Setenv(name, value)
	}

	projectID, serviceClient := initializeAuthenticatedLiveProject(t, teamupBinary, workspace)
	t.Cleanup(serviceClient.Close)
	if output, commandErr := runLiveCommand(workspace, teamupBinary, "connector", "claude", "install"); commandErr != nil {
		t.Fatalf("authorize managed Claude connector: %v (%s)", commandErr, output)
	}
	t.Cleanup(func() {
		if t.Failed() {
			evidence.retain("test failed")
		}
		if _, downErr := runLiveCommand(workspace, teamupBinary, "server", "down", "--force"); downErr != nil {
			evidence.retain("Teamup server teardown failed")
			t.Errorf("stop disposable Claude project server; retained %s: %v", artifacts, downErr)
		}
		cleanupCtx, cancelCleanup := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancelCleanup()
		command := exec.CommandContext(cleanupCtx, claudeBinary, "project", "purge", "--yes", workspace)
		command.Env = originalEnvironment
		if purgeErr := command.Run(); purgeErr != nil {
			evidence.retain("Claude project purge failed")
			t.Errorf("purge disposable Claude project; retained %s: %v", artifacts, purgeErr)
		}
	})

	statePath := filepath.Join(artifacts, "manager-state", "state.sqlite3")
	state, err := store.Open(context.Background(), statePath, projectID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	document := config.Document{
		FormatVersion: config.FormatVersion, StatePath: statePath, Workspace: workspace,
		Profiles: map[string]config.Profile{"claude-live": {
			Adapter:   config.ClaudeAdapterID,
			Workspace: workspace, ClaudeBinary: claudeBinary, TeamupBinary: selectedLiveCoreBinary(workspace),
			Model: "haiku", ReasoningEffort: "low", Sandbox: "danger-full-access", ApprovalPolicy: "never",
		}},
	}
	claudeRuntime, err := NewLocalClaudeManagerRuntime(managerBinary, nil)
	if err != nil {
		t.Fatal(err)
	}
	manager, err := NewMultiHarnessManager(state, document, &fakeRuntime{}, claudeRuntime)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = manager.CloseOwned(closeCtx)
	})

	gateCtx, cancelGate := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancelGate()
	manager.SetControlOwnerClient(serviceClient)
	manager.SetPauseFenceClient(serviceClient)
	manager.SetServiceContextClient(serviceClient)
	if err = manager.InitializeServiceContext(gateCtx); err != nil {
		t.Fatal(err)
	}
	managed := successfulProjection(t, manager.Spawn(gateCtx, SpawnRequest{
		CommandID: "cmd_8123456789abcdefghjkmnpqrs", InputDigest: testDigest("claude-ask-user-spawn"),
		Input: operations.SpawnInput{HarnessID: "claude", ProfileID: "claude-live"},
	}))
	if managed.MemberID == nil {
		t.Fatalf("managed projection omitted the member: %+v", managed)
	}
	member := *managed.MemberID
	channelID := liveGlobalChannel(t, workspace, teamupBinary)

	// The task cannot be finished without the user's decision, and it gives
	// no hint about how to ask: the managed instruction must carry that.
	task := "Create a file named colour.txt in your working directory containing only the name of my favourite colour. You do not know my favourite colour."
	sendLiveMessage(t, workspace, teamupBinary, channelID, member, task, "claude-ask-user-task")
	var question string
	waitForLiveEvidence(t, gateCtx, "worker question as a Teamup message", func() bool {
		question = liveMessageFrom(workspace, teamupBinary, member)
		return question != ""
	})
	t.Logf("worker asked through Teamup: %q", question)
	if _, statErr := os.Stat(filepath.Join(workspace, "colour.txt")); statErr == nil {
		t.Fatal("worker wrote colour.txt before the user answered")
	}

	sendLiveMessage(t, workspace, teamupBinary, channelID, member, "Teal.", "claude-ask-user-answer")
	waitForLiveEvidence(t, gateCtx, "worker used the user's answer", func() bool {
		data, readErr := os.ReadFile(filepath.Join(workspace, "colour.txt"))
		return readErr == nil && strings.Contains(strings.ToLower(string(data)), "teal")
	})
}

// liveMessageFrom returns the text of the latest room message the member
// sent, or "" when it has sent none.
func liveMessageFrom(workspace, teamupBinary, memberID string) string {
	output, err := runLiveCommand(workspace, teamupBinary, "chat", "history", "--sender", memberID, "--limit", "20", "--json")
	if err != nil {
		return ""
	}
	var document struct {
		Messages []struct {
			Sender  string `json:"sender_member_id"`
			Content struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"messages"`
	}
	if json.Unmarshal([]byte(output), &document) != nil {
		return ""
	}
	for index := len(document.Messages) - 1; index >= 0; index-- {
		if message := document.Messages[index]; message.Sender == memberID && message.Content.Text != "" {
			return message.Content.Text
		}
	}
	return ""
}
