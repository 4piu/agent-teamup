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
	evidence := newRetainableLiveDirectory(t, "teamup-codex-manager-live.")
	artifacts := evidence.path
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
	createdNativeIDs := make([]string, 0, 2)
	nativeCreationAttempts := 0
	t.Cleanup(func() {
		seen := make(map[string]struct{}, len(createdNativeIDs))
		for _, nativeID := range createdNativeIDs {
			if nativeID == "" {
				continue
			}
			if _, duplicate := seen[nativeID]; duplicate {
				continue
			}
			seen[nativeID] = struct{}{}
			cleanupCtx, cancelCleanup := context.WithTimeout(context.Background(), 20*time.Second)
			command := exec.CommandContext(cleanupCtx, codexBinary, "delete", "--force", nativeID)
			command.Dir = workspace
			command.Env = os.Environ()
			deleteErr := command.Run()
			cancelCleanup()
			if deleteErr != nil {
				evidence.retain("Codex exact-session deletion failed")
				t.Errorf("delete exact disposable Codex conversation %s; retained %s: %v", nativeID, artifacts, deleteErr)
			}
		}
		if len(seen) < nativeCreationAttempts {
			evidence.retain("a Codex creation attempt did not yield an exact UUID")
			t.Errorf("%d disposable Codex creation attempts produced only %d recorded exact UUIDs; retained %s", nativeCreationAttempts, len(seen), artifacts)
		}
	})

	projectID, serviceClient := initializeAuthenticatedLiveProject(t, teamupBinary, workspace)
	t.Cleanup(serviceClient.Close)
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

	gateStarted := time.Now()
	logPhase := func(label string) {
		t.Logf("live phase %s elapsed=%s", label, time.Since(gateStarted).Round(time.Millisecond))
	}
	gateCtx, cancelGate := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancelGate()
	manager.SetControlOwnerClient(serviceClient)
	manager.SetPauseFenceClient(serviceClient)
	manager.SetServiceContextClient(serviceClient)
	if err = manager.InitializeServiceContext(gateCtx); err != nil {
		t.Fatal(err)
	}
	logPhase("managed_spawn_starting")
	nativeCreationAttempts++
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
	createdNativeIDs = append(createdNativeIDs, nativeID)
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
	sendLiveNativeInput(t, gateCtx, workspace, teamupBinary, channelID, *managed.MemberID,
		"Acknowledge this steering instruction after the running command.", "priority",
		"codex-managed-live-priority", "steered", "", "steer", "applied")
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
	logPhase("managed_complete native_id=" + nativeID)

	logPhase("byoc_controller_launching")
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
	nativeCreationAttempts++
	logPhase("byoc_thread_starting")
	rawThread, err := rawController.Start(gateCtx, codex.StartOptions{
		CWD: workspace, Model: model, ReasoningEffort: "low", Sandbox: "danger-full-access",
	})
	if err != nil {
		t.Fatal(err)
	}
	createdNativeIDs = append(createdNativeIDs, rawThread.Thread.ID)
	logPhase("byoc_started native_id=" + rawThread.Thread.ID)
	logPhase("byoc_onboarding_starting")
	rawTurn, err := rawController.StartOnboarding(gateCtx, rawThread.Thread.ID, "codex-live-enrollment-source", "Reply with exactly READY. Do not call a tool.")
	if err != nil {
		t.Fatal(err)
	}
	if terminal, waitErr := rawController.WaitTurnTerminal(gateCtx, rawThread.Thread.ID, rawTurn.ID); waitErr != nil || terminal.Status != "completed" {
		t.Fatalf("external enrollment source did not become durable: status=%q err=%v", terminal.Status, waitErr)
	}
	var rawMemberID string
	logPhase("byoc_attachment_wait_starting")
	waitForLiveEvidence(t, gateCtx, "BYOC Codex attachment", func() bool {
		online, ok := liveOnlineAgentIDs(workspace, teamupBinary)
		if ok && len(online) == 1 {
			rawMemberID = online[0]
			return true
		}
		return false
	})
	logPhase("byoc_attached member_id=" + rawMemberID)
	beforeQueue, err := rawController.Read(gateCtx, rawThread.Thread.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	channelID = liveGlobalChannel(t, workspace, teamupBinary)
	sendLiveNativeInput(t, gateCtx, workspace, teamupBinary, channelID, rawMemberID,
		"Reply with exactly QUEUED.", "normal", "codex-byoc-live-normal", "queued", "native", "", "")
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
	logPhase("byoc_reconnected member_id=" + rawMemberID)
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
	logPhase("exact_enroll_complete binding_id=" + enrolled.BindingID)
	_ = successfulProjection(t, manager.Mutate(gateCtx, MutationRequest{
		CommandID: "cmd_codex_live_enroll_release", InputDigest: testDigest("codex-live-enroll-release"), Operation: "controller.release",
		Input: operations.MutationInput{BindingID: enrolled.BindingID, ExpectedRevision: enrolled.Revision},
	}))
}

func sendLiveNativeInput(t *testing.T, ctx context.Context, workspace, teamupBinary, channelID, memberID,
	message, priority, idempotencyKey, wantDisposition, wantQueue, wantPriorityAction, wantPriorityOutcome string,
) (string, string) {
	t.Helper()
	arguments := []string{"chat", "send", "--channel", channelID, "--to", memberID,
		"--text", message, "--priority", priority, "--idempotency-key", idempotencyKey, "--json"}
	type admissionDocument struct {
		Message struct {
			ID string `json:"id"`
		} `json:"message"`
		RecipientResults []struct {
			MemberID       string  `json:"recipient_member_id"`
			DeliveryID     *string `json:"delivery_id"`
			Disposition    string  `json:"disposition"`
			QueueLocation  *string `json:"queue_location"`
			PriorityResult *struct {
				Action  string `json:"action"`
				Outcome string `json:"outcome"`
			} `json:"priority_result"`
		} `json:"recipient_results"`
	}
	deadline := time.Now().Add(30 * time.Second)
	messageID, deliveryID := "", ""
	for {
		output, commandErr := runLiveCommand(workspace, teamupBinary, arguments...)
		if commandErr != nil {
			t.Fatalf("send canonical %s live input: %v (%s)", priority, commandErr, output)
		}
		var admission admissionDocument
		if err := json.Unmarshal([]byte(output), &admission); err != nil || admission.Message.ID == "" ||
			len(admission.RecipientResults) != 1 || admission.RecipientResults[0].MemberID != memberID ||
			admission.RecipientResults[0].DeliveryID == nil {
			t.Fatalf("decode canonical live admission: %v (%s)", err, output)
		}
		result := admission.RecipientResults[0]
		if messageID == "" {
			messageID, deliveryID = admission.Message.ID, *result.DeliveryID
		} else if admission.Message.ID != messageID || *result.DeliveryID != deliveryID {
			t.Fatalf("same-key live admission changed identity: message %s/%s delivery %s/%s", messageID, admission.Message.ID, deliveryID, *result.DeliveryID)
		}
		if result.Disposition == wantDisposition {
			if wantQueue != "" && (result.QueueLocation == nil || *result.QueueLocation != wantQueue) {
				t.Fatalf("live input lacks %s queue receipt: %s", wantQueue, output)
			}
			if wantPriorityAction != "" && (result.PriorityResult == nil || result.PriorityResult.Action != wantPriorityAction || result.PriorityResult.Outcome != wantPriorityOutcome) {
				t.Fatalf("live priority input lacks %s/%s receipt: %s", wantPriorityAction, wantPriorityOutcome, output)
			}
			break
		}
		if result.Disposition != "awaiting_receipt" {
			t.Fatalf("live input reached unexpected disposition %q: %s", result.Disposition, output)
		}
		if time.Now().After(deadline) {
			t.Fatalf("live input receipt remained pending: %s", output)
		}
		select {
		case <-ctx.Done():
			t.Fatalf("live input receipt: %v", ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
	deadline = time.Now().Add(30 * time.Second)
	for {
		shown, commandErr := runLiveCommand(workspace, teamupBinary, "chat", "delivery", deliveryID, "--json")
		if commandErr != nil {
			t.Fatalf("read exact live delivery %s: %v (%s)", deliveryID, commandErr, shown)
		}
		if strings.Contains(shown, `"state":"succeeded"`) {
			return messageID, deliveryID
		}
		if strings.Contains(shown, `"state":"failed"`) || strings.Contains(shown, `"state":"outcome_unknown"`) || strings.Contains(shown, `"state":"cancelled"`) {
			t.Fatalf("exact live delivery did not succeed: %s", shown)
		}
		if time.Now().After(deadline) {
			t.Fatalf("exact live delivery did not finish: %s", shown)
		}
		select {
		case <-ctx.Done():
			t.Fatalf("wait exact live delivery: %v", ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func liveOnlineAgentIDs(workspace, teamupBinary string) ([]string, bool) {
	output, err := runLiveCommand(workspace, teamupBinary, "chat", "members", "--json")
	if err != nil {
		return nil, false
	}
	return onlineAgentIDsFromDocument(output)
}

func onlineAgentIDsFromDocument(output string) ([]string, bool) {
	var page struct {
		Members []struct {
			ID         string `json:"id"`
			Kind       string `json:"kind"`
			Membership string `json:"membership"`
			Status     string `json:"status"`
		} `json:"members"`
	}
	if json.Unmarshal([]byte(output), &page) != nil {
		return nil, false
	}
	result := make([]string, 0, len(page.Members))
	for _, member := range page.Members {
		if member.Kind != "agent" {
			continue
		}
		switch member.Status {
		case "offline", "idle", "busy", "unavailable", "unknown":
		default:
			return nil, false
		}
		if member.Membership == "active" && member.Status != "offline" {
			result = append(result, member.ID)
		}
	}
	return result, true
}

func TestOnlineAgentIDsFromCanonicalMemberStatus(t *testing.T) {
	ids, ok := onlineAgentIDsFromDocument(`{"members":[
		{"id":"mem_human","kind":"human","membership":"active","status":"online"},
		{"id":"mem_offline","kind":"agent","membership":"active","status":"offline"},
		{"id":"mem_unknown","kind":"agent","membership":"active","status":"unknown"},
		{"id":"mem_dismissed","kind":"agent","membership":"dismissed","status":"idle"}
	]}`)
	if !ok || len(ids) != 1 || ids[0] != "mem_unknown" {
		t.Fatalf("canonical online agent IDs = %v, %t", ids, ok)
	}
	if _, ok = onlineAgentIDsFromDocument(`{"members":[{"id":"mem_agent","kind":"agent","membership":"active","status":"removed-shape"}]}`); ok {
		t.Fatal("unknown canonical member status was accepted")
	}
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
