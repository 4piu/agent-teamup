//go:build linux

package manager

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

// TestLiveCodexManagedExactIdentityRoundTrip is the complete exact-identity
// managed-profile and adjacent BYOC gate. Spawn, attachment, native
// delivery, configuration, release, acquire, BYOC queueing, lazy reconnect,
// and enrollment all use production code. The test copies authentication into
// a disposable Codex home and records trust only for the exact hook identity
// read back from that disposable project.
func TestLiveCodexManagedExactIdentityRoundTrip(t *testing.T) {
	if os.Getenv("TEAMUP_RUN_CODEX_MANAGER_LIVE") != "1" {
		t.Skip("set TEAMUP_RUN_CODEX_MANAGER_LIVE=1 to run the disposable managed Codex gate")
	}
	binaryName := os.Getenv("TEAMUP_CODEX_MANAGER_BINARY")
	if binaryName == "" {
		binaryName = "codex"
	}
	codexBinary, err := exec.LookPath(binaryName)
	if err != nil {
		t.Fatal(err)
	}
	codexBinary, err = filepath.Abs(codexBinary)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Dir(codexBinary)+string(os.PathListSeparator)+os.Getenv("PATH"))
	sourceCodexHome := os.Getenv("CODEX_HOME")
	if sourceCodexHome == "" {
		home, homeErr := os.UserHomeDir()
		if homeErr != nil {
			t.Fatal(homeErr)
		}
		sourceCodexHome = filepath.Join(home, ".codex")
	}

	root, pluginRoot := repositoryRoots(t)
	artifacts := privateLiveDirectory(t, "teamup-codex-manager-live.")
	teamupBinary := buildLiveBinary(t, root, "./cmd/teamup-core", filepath.Join(artifacts, "teamup"))
	managerBinary := buildLiveBinary(t, pluginRoot, "./cmd/teamup-session-manager", filepath.Join(artifacts, "teamup-session-manager"))
	workspace := filepath.Join(artifacts, "workspace")
	codexHome := filepath.Join(artifacts, "codex-home")
	for _, directory := range []string{
		workspace, codexHome, filepath.Join(artifacts, "config"), filepath.Join(artifacts, "data"),
		filepath.Join(artifacts, "state"), filepath.Join(artifacts, "run"), filepath.Join(artifacts, "manager-state"),
	} {
		if err = os.Mkdir(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	copyPrivateLiveFile(t, filepath.Join(sourceCodexHome, "auth.json"), filepath.Join(codexHome, "auth.json"))
	for name, value := range map[string]string{
		"CODEX_HOME":      codexHome,
		"XDG_CONFIG_HOME": filepath.Join(artifacts, "config"),
		"XDG_DATA_HOME":   filepath.Join(artifacts, "data"),
		"XDG_STATE_HOME":  filepath.Join(artifacts, "state"),
		"XDG_RUNTIME_DIR": filepath.Join(artifacts, "run"),
	} {
		t.Setenv(name, value)
	}

	projectID := initializeLiveProject(t, teamupBinary, workspace)
	if output, commandErr := runLiveCommand(workspace, teamupBinary, "connector", "codex", "install"); commandErr != nil {
		t.Fatalf("authorize managed Codex connector: %v (%s)", commandErr, output)
	}
	installedConfig, err := os.ReadFile(filepath.Join(workspace, ".codex", "config.toml"))
	if err != nil || !strings.Contains(string(installedConfig), strconv.Quote(codexBinary)) {
		t.Fatal("disposable project connector did not pin the selected exact Codex binary")
	}
	trustDisposableCodexHook(t, codexBinary, workspace, codexHome)
	t.Cleanup(func() { _, _ = runLiveCommand(workspace, teamupBinary, "server", "down", "--force") })

	statePath := filepath.Join(artifacts, "manager-state", "state.sqlite3")
	state, err := store.Open(context.Background(), statePath, projectID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	model := os.Getenv("TEAMUP_CODEX_MANAGER_MODEL")
	if model == "" {
		model = "gpt-5.6-luna"
	}
	document := config.Document{
		FormatVersion: config.FormatVersion, StatePath: statePath, Workspace: workspace,
		Profiles: map[string]config.Profile{"codex-live": {
			Adapter:   config.CodexAdapterID,
			Workspace: workspace, CodexBinary: codexBinary, TeamupBinary: selectedLiveCoreBinary(workspace),
			Model: model, ReasoningEffort: "low", Sandbox: "danger-full-access", ApprovalPolicy: "never",
		}},
	}
	runtime, err := NewLocalCodexRuntime(managerBinary, os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	manager, err := NewNativeManager(state, document, runtime)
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
	managed := successfulProjection(t, manager.Spawn(gateCtx, SpawnRequest{
		CommandID: "cmd_codex_live_spawn", InputDigest: testDigest("codex-live-spawn"),
		Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "codex-live"},
	}))
	if managed.AdapterVersion != "1" || managed.MemberID == nil || managed.NativeConversationID == nil {
		t.Fatalf("managed projection omitted Teamup adapter version or exact identity: %+v", managed)
	}
	stored, err := state.Get(gateCtx, managed.BindingID)
	if err != nil || stored.NativeLocator == "" {
		t.Fatal("managed binding omitted its private native identity")
	}
	nativeID := stored.NativeLocator
	if *managed.NativeConversationID != nativeID {
		t.Fatalf("public native ID %q differs from stored exact ID %q", *managed.NativeConversationID, nativeID)
	}

	optionsOutcome := manager.ConfigureOptions(gateCtx, ConfigureOptionsRequest{
		Input: operations.ConfigureOptionsInput{BindingID: managed.BindingID},
	})
	if optionsOutcome.Terminal != "succeeded" {
		t.Fatalf("configuration options failed: %+v", optionsOutcome)
	}
	options, ok := optionsOutcome.Result.(operations.ConfigurationOptionsResult)
	if !ok {
		t.Fatalf("unexpected configuration-options result %T", optionsOutcome.Result)
	}
	if !configurationOptionSupports(options, model, "medium") {
		t.Fatalf("live Codex catalog does not support %s/medium", model)
	}
	medium := "medium"
	configured := successfulProjection(t, manager.Configure(gateCtx, ConfigureRequest{
		CommandID: "cmd_codex_live_configure", InputDigest: testDigest("codex-live-configure"),
		Input: operations.ConfigureInput{BindingID: managed.BindingID, ExpectedRevision: managed.Revision, ReasoningEffort: &medium},
	}))
	if configured.MemberID == nil || *configured.MemberID != *managed.MemberID || configured.NativeConversationID == nil || *configured.NativeConversationID != *managed.NativeConversationID || configured.EffectiveSettings.ReasoningEffort == nil || *configured.EffectiveSettings.ReasoningEffort != medium {
		t.Fatalf("configuration changed identity or omitted effective effort: %+v", configured)
	}

	manager.mu.Lock()
	control := manager.controls[managed.BindingID]
	manager.mu.Unlock()
	if control == nil {
		t.Fatal("managed Codex controller is unavailable")
	}
	turn, err := control.controller.StartOnboarding(gateCtx, nativeID, "codex-live-active-turn", "Run `sleep 8` using the shell, then reply with exactly READY.")
	if err != nil {
		t.Fatal(err)
	}
	waitForLiveEvidence(t, gateCtx, "Codex active turn", func() bool {
		thread, readErr := control.controller.Read(gateCtx, nativeID, false)
		return readErr == nil && thread.Status.Type == "active"
	})
	channelID := liveGlobalChannel(t, workspace, teamupBinary)
	if output, commandErr := runLiveCommand(workspace, teamupBinary,
		"chat", "send", "--channel", channelID, "--to", *managed.MemberID,
		"--text", "Acknowledge this steering instruction after the running command.",
		"--delivery-method", "codex/steer", "--contract-version", "1", "--delivery-arguments", "{}", "--json"); commandErr != nil {
		t.Fatalf("send managed Codex steer: %v (%s)", commandErr, output)
	}
	waitForLiveEvidence(t, gateCtx, "Codex managed steer success", func() bool {
		output, commandErr := runLiveCommand(workspace, teamupBinary, "chat", "deliveries", "--recipient", *managed.MemberID, "--state", "succeeded", "--json")
		return commandErr == nil && strings.Contains(output, `"active_turn_id":`) && strings.Contains(output, turn.ID)
	})
	terminal, err := control.controller.WaitTurnTerminal(gateCtx, nativeID, turn.ID)
	if err != nil || terminal.Status != "completed" {
		t.Fatalf("steered native turn did not complete: status=%q err=%v", terminal.Status, err)
	}

	released := successfulProjection(t, manager.Mutate(gateCtx, MutationRequest{
		CommandID: "cmd_codex_live_release", InputDigest: testDigest("codex-live-release"), Operation: "controller.release",
		Input: operations.MutationInput{BindingID: managed.BindingID, ExpectedRevision: configured.Revision},
	}))
	if released.ControllerState != "none" {
		t.Fatalf("released projection=%+v", released)
	}
	acquired := successfulProjection(t, manager.Mutate(gateCtx, MutationRequest{
		CommandID: "cmd_codex_live_acquire", InputDigest: testDigest("codex-live-acquire"), Operation: "controller.acquire",
		Input: operations.MutationInput{BindingID: managed.BindingID, ExpectedRevision: released.Revision},
	}))
	if acquired.AdapterVersion != "1" || acquired.NativeConversationID == nil || *acquired.NativeConversationID != nativeID || acquired.MemberID == nil || *acquired.MemberID != *managed.MemberID || acquired.EffectiveSettings.ReasoningEffort == nil || *acquired.EffectiveSettings.ReasoningEffort != medium {
		t.Fatalf("exact acquire changed adapter version, identity, or settings: before=%+v after=%+v", managed, acquired)
	}
	// Exercise the manager's native Pause/Stop sequence with a deterministic
	// fence client. The separate core tests prove fence persistence and queued
	// delivery cancellation; this gate proves the real Codex controller stays
	// alive during Pause and interrupts only on the explicit Stop request.
	manager.mu.Lock()
	activeControl := manager.controls[managed.BindingID]
	manager.mu.Unlock()
	if activeControl == nil {
		t.Fatal("reacquired managed Codex controller is unavailable")
	}
	stopTurn, err := activeControl.controller.StartOnboarding(gateCtx, nativeID, "codex-live-stop-task", "Run the shell command `sleep 45`, then reply with exactly READY. Do not skip the command.")
	if err != nil {
		t.Fatal(err)
	}
	waitForLiveEvidence(t, gateCtx, "Codex Stop task active turn", func() bool {
		thread, readErr := activeControl.controller.Read(gateCtx, nativeID, true)
		if readErr != nil || thread.Status.Type != "active" {
			return false
		}
		for _, turn := range thread.Turns {
			if turn.ID == stopTurn.ID && turn.Status == "inProgress" {
				return true
			}
		}
		return false
	})
	manager.SetPauseFenceClient(&fakePauseFence{})
	pausing := successfulProjection(t, manager.Mutate(gateCtx, MutationRequest{
		CommandID: "cmd_codex_live_pause", InputDigest: testDigest("codex-live-pause"), Operation: "controller.pause",
		Input: operations.MutationInput{BindingID: managed.BindingID, ExpectedRevision: acquired.Revision},
	}))
	if pausing.PauseState != "pausing" || pausing.ControllerState != "ready" {
		t.Fatalf("Pause did not retain the active controller: %+v", pausing)
	}
	stopped := successfulProjection(t, manager.Mutate(gateCtx, MutationRequest{
		CommandID: "cmd_codex_live_stop_task", InputDigest: testDigest("codex-live-stop-task"), Operation: "controller.stop-task",
		Input: operations.MutationInput{BindingID: managed.BindingID, ExpectedRevision: pausing.Revision},
	}))
	if stopped.PauseState != "pausing" {
		t.Fatalf("Stop task changed Pause intent: %+v", stopped)
	}
	waitForLiveEvidence(t, gateCtx, "Codex paused controller release", func() bool {
		manager.reconcilePauses(gateCtx)
		binding, readErr := state.Get(gateCtx, managed.BindingID)
		return readErr == nil && binding.PauseState == "paused" && binding.ControllerState == "none"
	})
	paused, err := state.Get(gateCtx, managed.BindingID)
	if err != nil {
		t.Fatal(err)
	}
	resumed := successfulProjection(t, manager.Mutate(gateCtx, MutationRequest{
		CommandID: "cmd_codex_live_resume_paused", InputDigest: testDigest("codex-live-resume-paused"), Operation: "controller.acquire",
		Input: operations.MutationInput{BindingID: managed.BindingID, ExpectedRevision: paused.Revision},
	}))
	if resumed.PauseState != "none" || resumed.NativeConversationID == nil || *resumed.NativeConversationID != nativeID || resumed.MemberID == nil || *resumed.MemberID != *managed.MemberID {
		t.Fatalf("Pause resume changed exact worker identity: %+v", resumed)
	}
	_ = successfulProjection(t, manager.Mutate(gateCtx, MutationRequest{
		CommandID: "cmd_codex_live_final_release", InputDigest: testDigest("codex-live-final-release"), Operation: "controller.release",
		Input: operations.MutationInput{BindingID: managed.BindingID, ExpectedRevision: resumed.Revision},
	}))

	rawController, err := codex.Launch(gateCtx, codex.LaunchOptions{
		Executable: codexBinary, Args: []string{"app-server"}, Directory: workspace,
		Environment: os.Environ(), CloseGrace: 2 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	rawClosed := false
	t.Cleanup(func() {
		if !rawClosed {
			closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = rawController.Close(closeCtx)
		}
	})
	if _, err = rawController.Preflight(gateCtx, codex.PreflightOptions{CWD: workspace, Model: model, ReasoningEffort: "low"}); err != nil {
		t.Fatal(err)
	}
	rawThread, err := rawController.Start(gateCtx, codex.StartOptions{
		CWD: workspace, Model: model, ReasoningEffort: "low", Sandbox: "danger-full-access",
	})
	if err != nil {
		t.Fatal(err)
	}
	rawTurn, err := rawController.StartOnboarding(gateCtx, rawThread.Thread.ID, "codex-live-enrollment-source", "Reply with exactly READY. Do not call a tool.")
	if err != nil {
		t.Fatal(err)
	}
	if terminal, waitErr := rawController.WaitTurnTerminal(gateCtx, rawThread.Thread.ID, rawTurn.ID); waitErr != nil || terminal.Status != "completed" {
		t.Fatalf("external enrollment source did not become durable: status=%q err=%v", terminal.Status, waitErr)
	}
	var rawMemberID string
	waitForLiveEvidence(t, gateCtx, "BYOC Codex attachment", func() bool {
		online, ok := liveOnlineAgentIDs(workspace, teamupBinary)
		if ok && len(online) == 1 {
			rawMemberID = online[0]
			return true
		}
		return false
	})
	beforeQueue, err := rawController.Read(gateCtx, rawThread.Thread.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	channelID = liveGlobalChannel(t, workspace, teamupBinary)
	if output, commandErr := runLiveCommand(workspace, teamupBinary,
		"chat", "send", "--channel", channelID, "--to", rawMemberID,
		"--text", "Reply with exactly QUEUED.",
		"--delivery-method", "codex/queue-message", "--contract-version", "1", "--delivery-arguments", "{}", "--json"); commandErr != nil {
		t.Fatalf("send BYOC Codex queue delivery: %v (%s)", commandErr, output)
	}
	waitForLiveEvidence(t, gateCtx, "BYOC Codex queue acceptance", func() bool {
		output, commandErr := runLiveCommand(workspace, teamupBinary, "chat", "deliveries", "--recipient", rawMemberID, "--state", "succeeded", "--json")
		return commandErr == nil && strings.Contains(output, `"queued_submission_id":`)
	})
	waitForLiveEvidence(t, gateCtx, "BYOC Codex queued turn completion", func() bool {
		thread, readErr := rawController.Read(gateCtx, rawThread.Thread.ID, true)
		if readErr != nil || thread.Status.Type != "idle" || len(thread.Turns) <= len(beforeQueue.Turns) {
			return false
		}
		return thread.Turns[len(thread.Turns)-1].Status == "completed"
	})
	if err = rawController.Close(gateCtx); err != nil {
		t.Fatal(err)
	}
	rawClosed = true
	waitForLiveEvidence(t, gateCtx, "BYOC Codex disconnect", func() bool {
		online, ok := liveOnlineAgentIDs(workspace, teamupBinary)
		return ok && len(online) == 0
	})

	resumedController, err := codex.Launch(gateCtx, codex.LaunchOptions{
		Executable: codexBinary, Args: []string{"app-server"}, Directory: workspace,
		Environment: os.Environ(), CloseGrace: 2 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	resumedClosed := false
	t.Cleanup(func() {
		if !resumedClosed {
			closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = resumedController.Close(closeCtx)
		}
	})
	if _, err = resumedController.Preflight(gateCtx, codex.PreflightOptions{CWD: workspace, Model: model, ReasoningEffort: "low"}); err != nil {
		t.Fatal(err)
	}
	resumedThread, err := resumedController.Resume(gateCtx, codex.ResumeOptions{
		ThreadID: rawThread.Thread.ID, CWD: workspace, Model: model, ReasoningEffort: "low", Sandbox: "danger-full-access",
	})
	if err != nil {
		t.Fatal(err)
	}
	// App Server thread/resume alone does not execute Codex's CLI SessionStart
	// hook. Exercise the documented read-only lazy-attachment path instead: the
	// first model-facing Teamup call in the resumed native conversation must
	// restore the original room member before any mutation is attempted.
	resumeTurn, err := resumedController.StartOnboarding(gateCtx, resumedThread.Thread.ID, "codex-live-byoc-resume", "Call the Teamup status tool exactly once, then reply with exactly RESUMED.")
	if err != nil {
		t.Fatal(err)
	}
	if terminal, waitErr := resumedController.WaitTurnTerminal(gateCtx, resumedThread.Thread.ID, resumeTurn.ID); waitErr != nil || terminal.Status != "completed" {
		t.Fatalf("resumed BYOC Codex turn did not complete: status=%q err=%v", terminal.Status, waitErr)
	}
	waitForLiveEvidence(t, gateCtx, "BYOC Codex same-member reconnect", func() bool {
		online, ok := liveOnlineAgentIDs(workspace, teamupBinary)
		return ok && len(online) == 1 && online[0] == rawMemberID
	})
	if err = resumedController.Close(gateCtx); err != nil {
		t.Fatal(err)
	}
	resumedClosed = true
	waitForLiveEvidence(t, gateCtx, "BYOC Codex resumed disconnect", func() bool {
		online, ok := liveOnlineAgentIDs(workspace, teamupBinary)
		return ok && len(online) == 0
	})

	reference := rawThread.Thread.ID
	enrolled := successfulProjection(t, manager.Enroll(gateCtx, EnrollRequest{
		CommandID: "cmd_codex_live_enroll", InputDigest: testDigest("codex-live-enroll"),
		Input: operations.EnrollInput{HarnessID: "codex", ProfileID: "codex-live", NativeConversationID: reference},
	}))
	if enrolled.AdapterVersion != "1" || enrolled.MemberID == nil || *enrolled.MemberID != rawMemberID || enrolled.NativeConversationID == nil || *enrolled.NativeConversationID != reference || *enrolled.NativeConversationID == nativeID {
		t.Fatalf("enrollment did not adopt the exact distinct conversation: %+v", enrolled)
	}
	_ = successfulProjection(t, manager.Mutate(gateCtx, MutationRequest{
		CommandID: "cmd_codex_live_enroll_release", InputDigest: testDigest("codex-live-enroll-release"), Operation: "controller.release",
		Input: operations.MutationInput{BindingID: enrolled.BindingID, ExpectedRevision: enrolled.Revision},
	}))
}

func liveOnlineAgentIDs(workspace, teamupBinary string) ([]string, bool) {
	output, err := runLiveCommand(workspace, teamupBinary, "chat", "members", "--json")
	if err != nil {
		return nil, false
	}
	var page struct {
		Members []struct {
			ID     string `json:"id"`
			Kind   string `json:"kind"`
			Online bool   `json:"online"`
		} `json:"members"`
	}
	if json.Unmarshal([]byte(output), &page) != nil {
		return nil, false
	}
	result := make([]string, 0)
	for _, member := range page.Members {
		if member.Kind == "agent" && member.Online {
			result = append(result, member.ID)
		}
	}
	return result, true
}

func copyPrivateLiveFile(t *testing.T, source, destination string) {
	t.Helper()
	data, err := os.ReadFile(source)
	if err != nil {
		t.Fatalf("read required private live-test input: %v", err)
	}
	if len(data) == 0 || len(data) > 1<<20 {
		t.Fatal("required private live-test input has an invalid size")
	}
	if err = os.WriteFile(destination, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func trustDisposableCodexHook(t *testing.T, binary, workspace, codexHome string) {
	t.Helper()
	projectTrust := "[projects." + strconv.Quote(workspace) + "]\n" +
		"trust_level = \"trusted\"\n"
	configPath := filepath.Join(codexHome, "config.toml")
	if err := os.WriteFile(configPath, []byte(projectTrust), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	controller, err := codex.Launch(ctx, codex.LaunchOptions{
		Executable: binary, Args: []string{"app-server"}, Directory: workspace,
		Environment: os.Environ(), CloseGrace: 2 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	observation, inspectErr := controller.InspectTeamupHook(ctx, workspace)
	closeErr := controller.Close(ctx)
	if inspectErr != nil {
		t.Fatal(inspectErr)
	}
	if closeErr != nil {
		t.Fatal(closeErr)
	}
	if !observation.Enabled {
		t.Fatal("disposable Teamup hook is disabled")
	}
	contents := projectTrust + "\n" +
		"[hooks.state." + strconv.Quote(observation.Key) + "]\n" +
		"trusted_hash = " + strconv.Quote(observation.CurrentHash) + "\n"
	if err = os.WriteFile(configPath, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}

func configurationOptionSupports(options operations.ConfigurationOptionsResult, model, effort string) bool {
	for _, option := range options.Models {
		if option.Model != model {
			continue
		}
		for _, supported := range option.ReasoningEfforts {
			if supported == effort {
				return true
			}
		}
	}
	return false
}
