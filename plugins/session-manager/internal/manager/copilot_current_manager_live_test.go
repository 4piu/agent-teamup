//go:build linux

package manager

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

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

// TestLiveCopilotCurrentManagedRoundTrip exercises the current normal-delivery
// contract against a real core. A durable succeeded delivery is not native
// stop_reason evidence; the separately attributed Teamup reply proves tool use.
// Only one disposable native conversation is created, then loaded by exact ID.
func TestLiveCopilotCurrentManagedRoundTrip(t *testing.T) {
	if os.Getenv("TEAMUP_RUN_COPILOT_CURRENT_MANAGER_LIVE") != "1" || testing.Short() {
		t.Skip("set TEAMUP_RUN_COPILOT_CURRENT_MANAGER_LIVE=1 for the isolated current managed gate")
	}
	model := strings.TrimSpace(os.Getenv("TEAMUP_COPILOT_LIVE_MODEL"))
	effort := strings.TrimSpace(os.Getenv("TEAMUP_COPILOT_LIVE_EFFORT"))
	if model == "" || strings.EqualFold(model, "auto") || effort == "" {
		t.Fatal("explicit non-auto TEAMUP_COPILOT_LIVE_MODEL and TEAMUP_COPILOT_LIVE_EFFORT are required before live setup")
	}
	binaryName := os.Getenv("TEAMUP_COPILOT_MANAGER_BINARY")
	if binaryName == "" {
		binaryName = "copilot"
	}
	copilotBinary, err := exec.LookPath(binaryName)
	if err != nil {
		t.Fatal("selected Copilot executable is unavailable")
	}
	copilotBinary, err = filepath.Abs(copilotBinary)
	if err != nil {
		t.Fatal(err)
	}
	sourceHome := os.Getenv("COPILOT_HOME")
	if sourceHome == "" {
		home, homeErr := os.UserHomeDir()
		if homeErr != nil {
			t.Fatal(homeErr)
		}
		sourceHome = filepath.Join(home, ".copilot")
	}
	root, pluginRoot := repositoryRoots(t)
	evidence := newRetainableLiveDirectory(t, "teamup-copilot-current-live.")
	artifacts := evidence.path
	t.Cleanup(func() {
		if t.Failed() {
			evidence.retain("failed current managed gate; private authentication copy and diagnostics remain private")
		}
	})
	teamupBinary := buildLiveBinary(t, root, "./cmd/teamup-core", filepath.Join(artifacts, "teamup"))
	managerBinary := buildLiveBinary(t, pluginRoot, "./cmd/teamup-session-manager", filepath.Join(artifacts, "teamup-session-manager"))
	workspace := filepath.Join(artifacts, "workspace")
	copilotHome := filepath.Join(artifacts, "copilot-home")
	logDirectory := filepath.Join(artifacts, "copilot-logs")
	for _, directory := range []string{workspace, copilotHome, logDirectory, filepath.Join(artifacts, "config"),
		filepath.Join(artifacts, "data"), filepath.Join(artifacts, "state"), filepath.Join(artifacts, "run"), filepath.Join(artifacts, "manager-state")} {
		if err = os.Mkdir(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// Never symlink authentication: Copilot may write preferences to this file.
	copyPrivateLiveFile(t, filepath.Join(sourceHome, "config.json"), filepath.Join(copilotHome, "config.json"))
	for name, value := range map[string]string{
		"COPILOT_HOME": copilotHome, "XDG_CONFIG_HOME": filepath.Join(artifacts, "config"),
		"XDG_DATA_HOME": filepath.Join(artifacts, "data"), "XDG_STATE_HOME": filepath.Join(artifacts, "state"),
		"XDG_RUNTIME_DIR": filepath.Join(artifacts, "run"),
	} {
		t.Setenv(name, value)
	}
	// Register before bootstrap so even a setup assertion stops this test's core.
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if _, closeErr := runCurrentCopilotLiveCommand(ctx, workspace, teamupBinary, "server", "down", "--force"); closeErr != nil {
			evidence.retain("test-owned core shutdown was not confirmed")
			t.Errorf("stop test-owned core: %v", closeErr)
		}
	})
	projectID, serviceClient := initializeAuthenticatedLiveProject(t, teamupBinary, workspace)
	t.Cleanup(serviceClient.Close)
	gateCtx, cancelGate := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancelGate()
	if _, err = runCurrentCopilotLiveCommand(gateCtx, workspace, teamupBinary, "connector", "copilot", "install"); err != nil {
		t.Fatalf("install disposable Copilot connector: %v", err)
	}
	statePath := filepath.Join(artifacts, "manager-state", "state.sqlite3")
	state, err := store.Open(gateCtx, statePath, projectID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	document := config.Document{FormatVersion: config.FormatVersion, StatePath: statePath, Workspace: workspace,
		Profiles: map[string]config.Profile{"copilot-current-live": {
			Adapter: config.CopilotAdapterID, Workspace: workspace, CopilotBinary: copilotBinary,
			TeamupBinary: selectedLiveCoreBinary(workspace), Model: model, ReasoningEffort: effort,
			Sandbox: "danger-full-access", ApprovalPolicy: "never",
		}}}
	// The manager requires a Codex runtime, but this gate never invokes it.
	codexRuntime, err := NewLocalCodexRuntime(managerBinary, os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	copilotRuntime := NewLocalCopilotRuntime(os.Environ())
	copilotRuntime.logDirectory = logDirectory
	manager, err := NewMultiHarnessManager(state, document, codexRuntime, nil, copilotRuntime)
	if err != nil {
		t.Fatal(err)
	}
	var identities []nativeprocess.Identity
	observer := nativeprocess.LocalObserver()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if closeErr := manager.CloseOwned(ctx); closeErr != nil {
			evidence.retain("test-owned ACP cleanup was not confirmed")
			t.Errorf("close test-owned managed controllers: %v", closeErr)
		}
		for _, identity := range identities {
			if absent, observeErr := observer.Absent(identity); observeErr != nil || !absent {
				evidence.retain("captured test-owned ACP process/group remains unverified")
				t.Errorf("test-owned process/group cleanup: absent=%t err=%v", absent, observeErr)
			}
		}
	})
	manager.SetControlOwnerClient(serviceClient)
	manager.SetPauseFenceClient(serviceClient)
	manager.SetServiceContextClient(serviceClient)
	if err = manager.InitializeServiceContext(gateCtx); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	phase := func(label string) {
		t.Logf("current managed phase=%s elapsed=%s", label, time.Since(started).Round(time.Millisecond))
	}
	phase("spawn")
	managed := successfulProjection(t, manager.Spawn(gateCtx, SpawnRequest{
		CommandID: "cmd_copilot_current_spawn", InputDigest: testDigest("copilot-current-spawn"),
		Input: operations.SpawnInput{HarnessID: "copilot", ProfileID: "copilot-current-live"},
	}))
	if managed.MemberID == nil || managed.NativeConversationID == nil || *managed.NativeConversationID == "" || managed.AdapterVersion != "1" {
		t.Fatal("spawn omitted exact managed identity")
	}
	memberID, nativeID := *managed.MemberID, *managed.NativeConversationID
	binding, err := state.Get(gateCtx, managed.BindingID)
	if err != nil || binding.NativeLocator != nativeID || binding.MemberID != memberID {
		t.Fatal("spawn's public exact identity disagrees with its durable manager binding")
	}
	capture := func() store.NativeProcessRecord {
		record, found, readErr := state.NativeProcess(gateCtx, managed.BindingID)
		if readErr != nil || !found || !record.Identity.Valid() || record.Exited {
			t.Fatalf("current acquisition lacks live exact process evidence: found=%t err=%v", found, readErr)
		}
		identities = append(identities, record.Identity)
		return record
	}
	firstProcess := capture()
	waitForLiveEvidence(t, gateCtx, "canonical managed member idle", func() bool {
		members, commandErr := runCurrentCopilotLiveCommand(gateCtx, workspace, teamupBinary, "chat", "members", "--json")
		return commandErr == nil && currentCopilotMember(members, memberID, "agent", "idle")
	})
	channelID := liveGlobalChannel(t, workspace, teamupBinary)
	marker := "teamup-copilot-current-reply-" + filepath.Base(artifacts)
	prompt := "Use the Teamup room_snapshot tool to identify the human member, then use the Teamup send tool in the global channel to send that human exactly this text: " + marker + ". Do not merely answer this native prompt."
	phase("normal_send")
	output, err := runCurrentCopilotLiveCommand(gateCtx, workspace, teamupBinary, "chat", "send", "--channel", channelID,
		"--to", memberID, "--text", prompt, "--priority", "normal", "--idempotency-key", "copilot-current-normal", "--json")
	if err != nil {
		t.Fatalf("send current normal input: %v", err)
	}
	messageID, humanID, deliveryID, err := currentCopilotAdmission(output, memberID)
	if err != nil {
		t.Fatal(err)
	}
	members, err := runCurrentCopilotLiveCommand(gateCtx, workspace, teamupBinary, "chat", "members", "--json")
	if err != nil || !currentCopilotMember(members, humanID, "human", "") {
		t.Fatal("normal input sender was not the project's active human member")
	}
	waitForLiveEvidence(t, gateCtx, "exact durable succeeded delivery", func() bool {
		shown, commandErr := runCurrentCopilotLiveCommand(gateCtx, workspace, teamupBinary, "chat", "delivery", deliveryID, "--json")
		if commandErr != nil {
			return false
		}
		succeeded, terminal, decodeErr := currentCopilotDelivery(shown, deliveryID, messageID, memberID)
		if decodeErr != nil || (terminal && !succeeded) {
			t.Fatalf("exact current delivery failed its durable oracle: %v terminal=%t", decodeErr, terminal)
		}
		return succeeded
	})
	waitForLiveEvidence(t, gateCtx, "managed reply addressed to the sending human", func() bool {
		history, commandErr := runCurrentCopilotLiveCommand(gateCtx, workspace, teamupBinary, "chat", "history", "--channel", channelID,
			"--sender", memberID, "--recipient", humanID, "--limit", "100", "--json")
		return commandErr == nil && currentCopilotReply(history, memberID, humanID, channelID, messageID, marker)
	})
	waitForLiveEvidence(t, gateCtx, "managed ACP idle after reply", func() bool {
		manager.mu.Lock()
		control := manager.copilotControls[managed.BindingID]
		manager.mu.Unlock()
		return control != nil && control.controller.Idle()
	})
	phase("delivery_and_attributed_reply_verified")
	release := func(command string, record store.NativeProcessRecord) store.PublicBinding {
		binding, readErr := state.Get(gateCtx, managed.BindingID)
		if readErr != nil {
			t.Fatal(readErr)
		}
		projection := successfulProjection(t, manager.Mutate(gateCtx, MutationRequest{CommandID: command,
			InputDigest: testDigest(command), Operation: "controller.release",
			Input: operations.MutationInput{BindingID: binding.ID, ExpectedRevision: binding.Revision}}))
		if projection.ControllerState != "none" || projection.NativeConversationID == nil || *projection.NativeConversationID != nativeID || projection.MemberID == nil || *projection.MemberID != memberID {
			t.Fatal("release changed conversation/member identity or retained a logical controller")
		}
		if absent, observeErr := observer.Absent(record.Identity); observeErr != nil || !absent {
			t.Fatalf("release did not prove exact controller/group absence: absent=%t err=%v", absent, observeErr)
		}
		owner, inspectErr := serviceClient.InspectControlOwner(gateCtx, binding.SubjectNamespace, nativeID)
		if inspectErr != nil || owner.MemberID != memberID || owner.Owner == nil || owner.Owner.ControlMode != "byoc" || owner.Owner.AcquisitionID != record.AcquisitionID {
			t.Fatalf("release lacks real-core exact owner handback: err=%v", inspectErr)
		}
		return projection
	}
	released := release("cmd_copilot_current_release", firstProcess)
	phase("released_exact_process_group")
	acquired := successfulProjection(t, manager.Mutate(gateCtx, MutationRequest{CommandID: "cmd_copilot_current_acquire",
		InputDigest: testDigest("copilot-current-acquire"), Operation: "controller.acquire",
		Input: operations.MutationInput{BindingID: managed.BindingID, ExpectedRevision: released.Revision}}))
	if acquired.NativeConversationID == nil || *acquired.NativeConversationID != nativeID || acquired.MemberID == nil || *acquired.MemberID != memberID {
		t.Fatal("exact-ID acquire changed native conversation or room member identity")
	}
	secondProcess := capture()
	if secondProcess.AcquisitionID == firstProcess.AcquisitionID || secondProcess.Identity == firstProcess.Identity {
		t.Fatal("exact-ID acquire did not create a distinct physical acquisition")
	}
	phase("same_id_acquired")
	_ = release("cmd_copilot_current_final_release", secondProcess)
	phase("final_release_verified")
}

func runCurrentCopilotLiveCommand(ctx context.Context, directory, core string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	executable := filepath.Join(filepath.Dir(core), "manager-bin", "teamup")
	command := exec.CommandContext(ctx, executable, args...)
	command.Dir = directory
	output, err := command.CombinedOutput()
	return string(output), err
}

func currentCopilotAdmission(raw, memberID string) (messageID, humanID, deliveryID string, err error) {
	var admission struct {
		Message struct {
			ID     string `json:"id"`
			Sender string `json:"sender_member_id"`
		} `json:"message"`
		Results []struct {
			Member      string  `json:"recipient_member_id"`
			Delivery    *string `json:"delivery_id"`
			Disposition string  `json:"disposition"`
		} `json:"recipient_results"`
	}
	if json.Unmarshal([]byte(raw), &admission) != nil || admission.Message.ID == "" || admission.Message.Sender == "" || len(admission.Results) != 1 {
		return "", "", "", fmt.Errorf("invalid current normal admission identity")
	}
	result := admission.Results[0]
	if result.Member != memberID || result.Delivery == nil || *result.Delivery == "" || (result.Disposition != "accepted" && result.Disposition != "awaiting_receipt") {
		return "", "", "", fmt.Errorf("normal live admission was not accepted or awaiting its receipt: %q", result.Disposition)
	}
	return admission.Message.ID, admission.Message.Sender, *result.Delivery, nil
}

func currentCopilotDelivery(raw, deliveryID, messageID, memberID string) (succeeded, terminal bool, err error) {
	var document struct {
		ID        string `json:"id"`
		Message   string `json:"message_id"`
		Recipient string `json:"recipient_member_id"`
		State     string `json:"state"`
		Priority  string `json:"priority"`
	}
	// GET /v1/deliveries/{id} and chat delivery return this object directly;
	// only the redeliver mutation uses a delivery wrapper.
	if json.Unmarshal([]byte(raw), &document) != nil || document.ID != deliveryID || document.Message != messageID || document.Recipient != memberID || document.Priority != "normal" {
		return false, false, fmt.Errorf("delivery does not match exact normal admission")
	}
	switch document.State {
	case "succeeded":
		return true, true, nil
	case "failed", "outcome_unknown", "cancelled":
		return false, true, nil
	case "pending", "executing":
		return false, false, nil
	default:
		return false, false, fmt.Errorf("unknown delivery state %q", document.State)
	}
}

func currentCopilotReply(raw, sender, human, channel, original, marker string) bool {
	var history struct {
		Messages []struct {
			ID         string   `json:"id"`
			Sender     string   `json:"sender_member_id"`
			Recipients []string `json:"recipient_member_ids"`
			Channel    string   `json:"channel_id"`
			Content    struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"messages"`
	}
	if json.Unmarshal([]byte(raw), &history) != nil {
		return false
	}
	for _, message := range history.Messages {
		if message.ID != "" && message.ID != original && message.Sender == sender && message.Channel == channel && len(message.Recipients) == 1 && message.Recipients[0] == human && message.Content.Text == marker {
			return true
		}
	}
	return false
}

func currentCopilotMember(raw, memberID, kind, status string) bool {
	var page struct {
		Members []struct {
			ID         string `json:"id"`
			Kind       string `json:"kind"`
			Membership string `json:"membership"`
			Status     string `json:"status"`
		} `json:"members"`
	}
	if json.Unmarshal([]byte(raw), &page) != nil {
		return false
	}
	for _, member := range page.Members {
		if member.ID == memberID && member.Kind == kind && member.Membership == "active" && (status == "" || member.Status == status) {
			return true
		}
	}
	return false
}

func TestCurrentCopilotLiveOracles(t *testing.T) {
	admission := `{"message":{"id":"msg_input","sender_member_id":"mem_human"},"recipient_results":[{"recipient_member_id":"mem_agent","delivery_id":"del_input","disposition":"awaiting_receipt"}]}`
	message, human, delivery, err := currentCopilotAdmission(admission, "mem_agent")
	if err != nil || message != "msg_input" || human != "mem_human" || delivery != "del_input" {
		t.Fatalf("current admission identity: %q %q %q %v", message, human, delivery, err)
	}
	if _, _, _, err = currentCopilotAdmission(admission, "mem_other"); err == nil {
		t.Fatal("accepted another recipient's admission")
	}
	shown := `{"id":"del_input","message_id":"msg_input","recipient_member_id":"mem_agent","state":"succeeded","priority":"normal"}`
	if succeeded, terminal, decodeErr := currentCopilotDelivery(shown, delivery, message, "mem_agent"); !succeeded || !terminal || decodeErr != nil {
		t.Fatalf("exact durable delivery: %t %t %v", succeeded, terminal, decodeErr)
	}
	if _, _, err = currentCopilotDelivery(shown, "del_other", message, "mem_agent"); err == nil {
		t.Fatal("accepted another delivery's success")
	}
	if _, _, err = currentCopilotDelivery(`{"delivery":`+shown+`}`, delivery, message, "mem_agent"); err == nil {
		t.Fatal("accepted a redeliver mutation wrapper as a direct delivery read")
	}
	failed := strings.Replace(shown, `"succeeded"`, `"outcome_unknown"`, 1)
	if succeeded, terminal, decodeErr := currentCopilotDelivery(failed, delivery, message, "mem_agent"); succeeded || !terminal || decodeErr != nil {
		t.Fatalf("unknown outcome was not a terminal failure: %t %t %v", succeeded, terminal, decodeErr)
	}
	reply := `{"messages":[{"id":"msg_reply","sender_member_id":"mem_agent","recipient_member_ids":["mem_human"],"channel_id":"chn_global","content":{"text":"marker"}}]}`
	if !currentCopilotReply(reply, "mem_agent", human, "chn_global", message, "marker") {
		t.Fatal("exact addressed human reply was not recognized")
	}
	for _, wrong := range []string{
		strings.Replace(reply, `"mem_agent"`, `"mem_other"`, 1),
		strings.Replace(reply, `"mem_human"`, `"mem_other"`, 1),
		strings.Replace(reply, `"msg_reply"`, `"msg_input"`, 1),
		strings.Replace(reply, `"marker"`, `"prompt contains marker"`, 1),
	} {
		if currentCopilotReply(wrong, "mem_agent", human, "chn_global", message, "marker") {
			t.Fatal("unattributed/echoed marker was mistaken for the managed reply")
		}
	}
	if !currentCopilotMember(`{"members":[{"id":"mem_agent","kind":"agent","membership":"active","status":"idle"}]}`, "mem_agent", "agent", "idle") ||
		currentCopilotMember(`{"members":[{"id":"mem_agent","kind":"agent","membership":"active","online":true}]}`, "mem_agent", "agent", "idle") {
		t.Fatal("member oracle did not require the canonical idle status")
	}
}
