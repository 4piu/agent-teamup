package manager

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

// TestLiveClaudeManagedRoundTrip is the promotion gate for the complete local
// topology. It is opt-in because it performs three short turns through the
// caller's configured Claude subscription. All Teamup state, native sessions,
// processes, and build outputs are scoped to disposable private directories.
func TestLiveClaudeManagedRoundTrip(t *testing.T) {
	if os.Getenv("TEAMUP_RUN_CLAUDE_MANAGER_LIVE") != "1" {
		t.Skip("set TEAMUP_RUN_CLAUDE_MANAGER_LIVE=1 to run the disposable managed Claude gate")
	}
	claudeBinary, err := exec.LookPath("claude")
	if err != nil {
		t.Fatal(err)
	}
	root, pluginRoot := repositoryRoots(t)
	artifacts := privateLiveDirectory(t, "teamup-claude-manager-live.")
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

	projectID := initializeLiveProject(t, teamupBinary, workspace)
	if output, commandErr := runLiveCommand(workspace, teamupBinary, "connector", "claude", "install"); commandErr != nil {
		t.Fatalf("authorize managed Claude connector: %v (%s)", commandErr, output)
	}
	t.Cleanup(func() {
		_, _ = runLiveCommand(workspace, teamupBinary, "server", "down", "--force")
		command := exec.Command(claudeBinary, "project", "purge", "--yes", workspace)
		if output, purgeErr := command.CombinedOutput(); purgeErr != nil {
			t.Errorf("purge disposable Claude project: %v (%s)", purgeErr, output)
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

	gateCtx, cancelGate := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancelGate()
	spawn := SpawnRequest{
		CommandID: "cmd_4123456789abcdefghjkmnpqrs", InputDigest: testDigest("claude-live-spawn"),
		Input: operations.SpawnInput{HarnessID: "claude", ProfileID: "claude-live"},
	}
	managed := successfulProjection(t, manager.Spawn(gateCtx, spawn))
	if managed.AdapterVersion != "1" || managed.MemberID == nil || managed.NativeConversationID == nil {
		t.Fatalf("managed projection omitted identity: %+v", managed)
	}
	if binding, readErr := state.Get(gateCtx, managed.BindingID); readErr != nil || binding.NativeLocator != *managed.NativeConversationID {
		t.Fatalf("managed projection changed the exact native ID: binding=%+v err=%v", binding, readErr)
	}

	channelID := liveGlobalChannel(t, workspace, teamupBinary)
	marker := "teamup-managed-live-reply-7c3d"
	prompt := "Use the Teamup room_snapshot tool to identify the human member, then call the Teamup send tool in the global channel to send that human exactly this text: " + marker + ". Do not merely answer this native prompt."
	if output, commandErr := runLiveCommand(workspace, teamupBinary,
		"chat", "send", "--channel", channelID, "--to", *managed.MemberID,
		"--text", prompt, "--delivery-method", "claude/queue-message", "--contract-version", "1", "--delivery-arguments", "{}", "--json"); commandErr != nil {
		t.Fatalf("send managed delivery: %v (%s)", commandErr, output)
	}
	waitForLiveEvidence(t, gateCtx, "Claude delivery success", func() bool {
		output, commandErr := runLiveCommand(workspace, teamupBinary, "chat", "deliveries", "--recipient", *managed.MemberID, "--state", "succeeded", "--json")
		return commandErr == nil && strings.Contains(output, `"queued_command_uuid":`) && strings.Contains(output, `"native_session_id":`)
	})
	waitForLiveEvidence(t, gateCtx, "Claude Teamup reply", func() bool {
		output, commandErr := runLiveCommand(workspace, teamupBinary, "chat", "history", "--limit", "100", "--json")
		return commandErr == nil && strings.Count(output, marker) >= 2
	})
	waitForLiveEvidence(t, gateCtx, "Claude native terminal state", func() bool {
		manager.mu.Lock()
		control := manager.claudeControls[managed.BindingID]
		manager.mu.Unlock()
		return control != nil && control.controller.Idle()
	})

	released := successfulProjection(t, manager.Mutate(gateCtx, MutationRequest{
		CommandID: "cmd_5123456789abcdefghjkmnpqrs", InputDigest: testDigest("claude-live-release"), Operation: "controller.release",
		Input: operations.MutationInput{BindingID: managed.BindingID, ExpectedRevision: managed.Revision},
	}))
	if released.ControllerState != "none" {
		t.Fatalf("released projection=%+v", released)
	}
	acquired := successfulProjection(t, manager.Mutate(gateCtx, MutationRequest{
		CommandID: "cmd_6123456789abcdefghjkmnpqrs", InputDigest: testDigest("claude-live-acquire"), Operation: "controller.acquire",
		Input: operations.MutationInput{BindingID: managed.BindingID, ExpectedRevision: released.Revision},
	}))
	if acquired.AdapterVersion != "1" || acquired.NativeConversationID == nil || *acquired.NativeConversationID != *managed.NativeConversationID || acquired.MemberID == nil || *acquired.MemberID != *managed.MemberID {
		t.Fatalf("exact acquire changed identity: before=%+v after=%+v", managed, acquired)
	}
	_ = successfulProjection(t, manager.Mutate(gateCtx, MutationRequest{
		CommandID: "cmd_7123456789abcdefghjkmnpqrs", InputDigest: testDigest("claude-live-final-release"), Operation: "controller.release",
		Input: operations.MutationInput{BindingID: managed.BindingID, ExpectedRevision: acquired.Revision},
	}))
}

func repositoryRoots(t *testing.T) (string, string) {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate repository roots")
	}
	pluginRoot := filepath.Clean(filepath.Join(filepath.Dir(file), "../.."))
	root := filepath.Clean(filepath.Join(pluginRoot, "../.."))
	return root, pluginRoot
}

func privateLiveDirectory(t *testing.T, pattern string) string {
	t.Helper()
	directory, err := os.MkdirTemp("", pattern)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(directory) })
	return directory
}

func buildLiveBinary(t *testing.T, directory, target, output string) string {
	t.Helper()
	command := exec.Command("go", "build", "-o", output, target)
	command.Dir = directory
	command.Env = append(os.Environ(), "GOTOOLCHAIN=local", "GOPROXY=off", "GOSUMDB=off")
	if result, err := command.CombinedOutput(); err != nil {
		t.Fatalf("build %s: %v (%s)", target, err, result)
	}
	return output
}

func initializeLiveProject(t *testing.T, teamupBinary, workspace string) string {
	t.Helper()
	root, pluginRoot := repositoryRoots(t)
	managerDirectory := filepath.Join(filepath.Dir(teamupBinary), "manager-bin")
	if err := os.Mkdir(managerDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	managerBinary := buildLiveBinary(t, root, "./cmd/teamup", filepath.Join(managerDirectory, "teamup"))
	t.Setenv("PATH", managerDirectory+string(os.PathListSeparator)+os.Getenv("PATH"))
	output, err := runLiveCommand(filepath.Dir(workspace), teamupBinary, "init", workspace)
	if err != nil {
		t.Fatalf("initialize live project: %v (%s)", err, output)
	}
	match := regexp.MustCompile(`prj_[0-9abcdefghjkmnpqrstvwxyz]{26}`).FindString(output)
	if match == "" {
		t.Fatalf("init omitted project identity: %s", output)
	}
	if output, err = runLiveCommand(workspace, managerBinary, "install", teamupBinary); err != nil {
		t.Fatalf("install disposable selected core for connector launch: %v (%s)", err, output)
	}
	// These in-process manager gates use a real core admission policy. Install
	// and enable the first-party service so its managed adapter IDs are pinned
	// by the server, even though the gate itself owns a separate manager state.
	bundle := filepath.Join(filepath.Dir(teamupBinary), "session-manager-bundle")
	if err = os.Mkdir(bundle, 0o700); err != nil {
		t.Fatal(err)
	}
	pluginExecutable := filepath.Join(bundle, "teamup-session-manager")
	buildLiveBinary(t, pluginRoot, "./cmd/teamup-session-manager", pluginExecutable)
	for _, name := range []string{"manifest.json", "THIRD_PARTY_NOTICES.txt"} {
		contents, readErr := os.ReadFile(filepath.Join(pluginRoot, name))
		if readErr != nil {
			t.Fatal(readErr)
		}
		if err = os.WriteFile(filepath.Join(bundle, name), contents, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if output, err = runLiveCommand(workspace, managerBinary, "install", bundle); err != nil {
		t.Fatalf("install live managed adapter bundle: %v (%s)", err, output)
	}
	if output, err = runLiveCommand(workspace, managerBinary, "enable", "teamup.session-manager"); err != nil {
		t.Fatalf("enable live managed adapter bundle: %v (%s)", err, output)
	}
	if output, err = runLiveCommand(workspace, teamupBinary, "server", "on-demand", "on"); err != nil {
		t.Fatalf("create live project runtime configuration: %v (%s)", err, output)
	}
	return match
}

func selectedLiveCoreBinary(workspace string) string {
	return filepath.Join(workspace, ".teamup", "bin", "teamup-core")
}

func liveGlobalChannel(t *testing.T, workspace, teamupBinary string) string {
	t.Helper()
	output, err := runLiveCommand(workspace, teamupBinary, "chat", "channels", "--json")
	if err != nil {
		t.Fatalf("list live channels: %v (%s)", err, output)
	}
	var page struct {
		Channels []struct {
			ID, Name string
		} `json:"channels"`
	}
	if err = json.Unmarshal([]byte(output), &page); err != nil {
		t.Fatal(err)
	}
	for _, channel := range page.Channels {
		if channel.Name == "global" {
			return channel.ID
		}
	}
	t.Fatalf("global channel missing: %s", output)
	return ""
}

func runLiveCommand(directory, executable string, arguments ...string) (string, error) {
	// The live fixtures build the core binary for managed connector subprocesses,
	// but project commands must go through the companion project manager.
	companion := filepath.Join(filepath.Dir(executable), "manager-bin", "teamup")
	if info, err := os.Stat(companion); err == nil && info.Mode().IsRegular() {
		executable = companion
	}
	command := exec.Command(executable, arguments...)
	command.Dir = directory
	output, err := command.CombinedOutput()
	return string(output), err
}

func waitForLiveEvidence(t *testing.T, ctx context.Context, description string, inspect func() bool) {
	t.Helper()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		if inspect() {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatal(fmt.Errorf("%s: %w", description, ctx.Err()))
		case <-ticker.C:
		}
	}
}
