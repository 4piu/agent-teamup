//go:build linux

package main

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/plugininstall"
	_ "modernc.org/sqlite"
)

const codexRecoveryBacklogLiveEnvironment = "TEAMUP_RUN_CODEX_RECOVERY_BACKLOG_LIVE"

var codexRecoveryUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

type codexRecoveryBinding struct {
	BindingID            string `json:"binding_id"`
	Revision             int64  `json:"revision"`
	PauseState           string `json:"pause_state"`
	MemberID             string `json:"member_id"`
	NativeConversationID string `json:"native_conversation_id"`
	ControllerState      string `json:"controller_state"`
	TurnState            string `json:"turn_state"`
	AttachmentState      string `json:"attachment_state"`
	Timestamps           struct {
		LastAcquiredAt *string `json:"last_acquired_at"`
	} `json:"timestamps"`
}

type codexRecoveryAcquisition struct {
	DesiredRunning          bool
	SourceAcquisitionID     string
	RecoveryAttemptConsumed bool
	NativeAcquisitionID     string
	NativeCommandID         string
	NativeExited            bool
	NativeIdentity          codexRecoveryNativeIdentity
}

type codexRecoveryNativeIdentity struct {
	PID        int    `json:"pid"`
	StartTicks uint64 `json:"start_ticks"`
	BootID     string `json:"boot_id"`
	GroupID    int    `json:"group_id"`
}

type codexRecoveryQueuedMessage struct {
	Marker     string
	Text       string
	MessageID  string
	DeliveryID string
	CreatedAt  string
}

// TestLiveCodexAutomaticRecoveryAndGroupedBacklog is an account-backed,
// explicitly opted-in native gate. The manager is installed and supervised by
// the real core. The crash phase never invokes controller.acquire: after the
// exact server-owned manager is SIGKILLed, only the manager's automatic
// desired-running recovery may establish the next physical acquisition.
//
// The second phase pauses until the controller is fully released, admits a
// multi-message backlog, resumes exactly once, and proves that every delivery
// shares one durable backlog input and one Codex user item/turn containing the
// immutable original IDs, timestamps, and contents without duplication.
func TestLiveCodexAutomaticRecoveryAndGroupedBacklog(t *testing.T) {
	if os.Getenv(codexRecoveryBacklogLiveEnvironment) != "1" {
		t.Skip("set " + codexRecoveryBacklogLiveEnvironment + "=1 to run the account-backed real-core Codex recovery/backlog gate")
	}
	startedAt := time.Now()
	phase := func(format string, arguments ...any) {
		t.Logf("native recovery +%s: %s", time.Since(startedAt).Round(time.Millisecond), fmt.Sprintf(format, arguments...))
	}
	codexBinary, err := exec.LookPath(codexRecoveryBinaryName())
	if err != nil {
		t.Fatal(err)
	}
	codexBinary, err = filepath.Abs(codexBinary)
	if err != nil {
		t.Fatal(err)
	}
	sourceCodexHome := os.Getenv("CODEX_HOME")
	if sourceCodexHome == "" {
		userHome, homeErr := os.UserHomeDir()
		if homeErr != nil {
			t.Fatal(homeErr)
		}
		sourceCodexHome = filepath.Join(userHome, ".codex")
	}

	harness := newRuntimeHarness(t)
	codexHome := filepath.Join(harness.root, "codex-home")
	if err = os.Mkdir(codexHome, 0o700); err != nil {
		t.Fatal(err)
	}
	codexRecoveryCopyPrivateFile(t, filepath.Join(sourceCodexHome, "auth.json"), filepath.Join(codexHome, "auth.json"))
	harness.env = codexRecoveryReplaceEnvironment(harness.env,
		"CODEX_HOME="+codexHome,
		"PATH="+filepath.Dir(codexBinary)+string(os.PathListSeparator)+os.Getenv("PATH"),
	)
	t.Setenv("CODEX_HOME", codexHome)

	projectPath := harness.newProject(t, "codex-recovery-backlog-live")
	createdNativeIDs := make([]string, 0, 1)
	nativeCreationAttempts := 0
	t.Cleanup(func() {
		var cleanupFailures []string
		if output, downErr := harness.run(projectPath, nil, "server", "down", "--force"); downErr != nil && !strings.Contains(output, "not_running") {
			cleanupFailures = append(cleanupFailures, fmt.Sprintf("server teardown: %v (%s)", downErr, strings.TrimSpace(output)))
		}
		seen := make(map[string]struct{}, len(createdNativeIDs))
		for _, nativeID := range createdNativeIDs {
			if !codexRecoveryUUID.MatchString(nativeID) {
				cleanupFailures = append(cleanupFailures, fmt.Sprintf("refused non-exact Codex cleanup identity %q", nativeID))
				continue
			}
			if _, duplicate := seen[nativeID]; duplicate {
				continue
			}
			seen[nativeID] = struct{}{}
			cleanupContext, cancelCleanup := context.WithTimeout(context.Background(), 30*time.Second)
			command := exec.CommandContext(cleanupContext, codexBinary, "delete", "--force", nativeID)
			command.Dir = projectPath
			command.Env = append([]string(nil), harness.env...)
			output, deleteErr := command.CombinedOutput()
			cancelCleanup()
			if deleteErr != nil {
				cleanupFailures = append(cleanupFailures, fmt.Sprintf("delete exact Codex conversation %s: %v (%s)", nativeID, deleteErr, bytes.TrimSpace(output)))
			}
		}
		if len(seen) < nativeCreationAttempts {
			cleanupFailures = append(cleanupFailures, fmt.Sprintf("%d native creation attempts produced only %d recorded exact UUIDs", nativeCreationAttempts, len(seen)))
		}
		if len(cleanupFailures) != 0 {
			retained := harness.root + ".retained-" + strconv.FormatInt(time.Now().UnixNano(), 10)
			if renameErr := os.Rename(harness.root, retained); renameErr != nil {
				cleanupFailures = append(cleanupFailures, "retain scratch: "+renameErr.Error())
				retained = harness.root + " (retention failed)"
			}
			t.Errorf("live cleanup failed; retained %s with copied CODEX_HOME at codex-home: %s", retained, strings.Join(cleanupFailures, "; "))
		} else {
			phase("exact native cleanup complete (%d conversations)", len(seen))
		}
	})

	if output, installErr := harness.run(projectPath, nil, "connector", "codex", "install"); installErr != nil {
		t.Fatalf("install disposable Codex connector: %v\n%s", installErr, output)
	}
	codexRecoveryTrustProjectHook(t, codexBinary, projectPath, codexHome, harness.env)
	installedManager := codexRecoveryInstallManager(t, harness, projectPath, codexBinary)

	harness.mustRun(t, projectPath, "server", "up", "-d")
	enableOutput := harness.mustRun(t, projectPath, "plugin", "enable", "teamup.session-manager", "--json")
	serviceID := codexRecoveryServiceID(t, enableOutput)
	codexRecoveryWaitServiceReady(t, harness, projectPath)
	phase("real manager ready")

	nativeCreationAttempts++
	spawned := codexRecoveryInvokeBinding(t, harness, projectPath, "worker.spawn",
		`{"harness_id":"codex","profile_id":"codex-recovery-live"}`, "codex-recovery-live-spawn", true)
	if spawned.BindingID == "" || spawned.MemberID == "" || !codexRecoveryUUID.MatchString(spawned.NativeConversationID) ||
		spawned.ControllerState != "ready" || spawned.AttachmentState != "online" || spawned.Timestamps.LastAcquiredAt == nil {
		t.Fatalf("managed spawn omitted exact ready identity: %+v", spawned)
	}
	createdNativeIDs = append(createdNativeIDs, spawned.NativeConversationID)
	phase("spawned binding=%s member=%s native=%s", spawned.BindingID, spawned.MemberID, spawned.NativeConversationID)

	managerStatePath := filepath.Join(projectPath, ".teamup", "plugin-config", "teamup.session-manager", "active", "session-manager.sqlite3")
	before := codexRecoveryReadAcquisition(t, managerStatePath, spawned.BindingID)
	if !before.DesiredRunning || before.SourceAcquisitionID == "" || before.RecoveryAttemptConsumed ||
		before.SourceAcquisitionID != before.NativeAcquisitionID || before.NativeExited || !before.NativeIdentity.valid() {
		t.Fatalf("spawn did not establish one durable running acquisition: %+v", before)
	}

	serverPID := statusPID(t, harness.mustRun(t, projectPath, "server", "status"))
	managerPID := codexRecoveryWaitExactManagerPID(t, installedManager, serverPID, 30*time.Second, 0, 0)
	managerTicks, managerParent, err := codexRecoveryProcessIdentity(managerPID)
	if err != nil || managerParent != serverPID {
		t.Fatalf("manager process was not the exact server-owned child: pid=%d parent=%d server=%d ticks=%d err=%v", managerPID, managerParent, serverPID, managerTicks, err)
	}
	codexRecoveryAssertExactManagerTarget(t, installedManager, serverPID, managerPID, managerTicks)
	if err = syscall.Kill(managerPID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	phase("killed exact manager pid=%d start=%d", managerPID, managerTicks)
	codexRecoveryWaitProcessGone(t, managerPID, managerTicks, 15*time.Second)
	codexRecoveryWaitNativeAbsent(t, before.NativeIdentity, 30*time.Second)
	phase("old native process/group absent")
	newManagerPID := codexRecoveryWaitExactManagerPID(t, installedManager, serverPID, 90*time.Second, managerPID, managerTicks)
	newManagerTicks, newManagerParent, err := codexRecoveryProcessIdentity(newManagerPID)
	if err != nil || newManagerParent != serverPID || (newManagerPID == managerPID && newManagerTicks == managerTicks) {
		t.Fatalf("core did not supervise a distinct exact manager process: old=%d/%d new=%d/%d parent=%d err=%v", managerPID, managerTicks, newManagerPID, newManagerTicks, newManagerParent, err)
	}
	codexRecoveryWaitServiceReady(t, harness, projectPath)

	// No controller.acquire (or any other lifecycle mutation) occurs between
	// SIGKILL and this observation. The ready state must come from the private
	// manager-recovery reservation started by the replacement server-owned manager.
	recovered := codexRecoveryWaitBinding(t, harness, projectPath, spawned.BindingID, "automatic-recovery", 4*time.Minute, func(binding codexRecoveryBinding) bool {
		if binding.ControllerState != "ready" || binding.AttachmentState != "online" || binding.TurnState != "idle" ||
			binding.Timestamps.LastAcquiredAt == nil || *binding.Timestamps.LastAcquiredAt == *spawned.Timestamps.LastAcquiredAt {
			return false
		}
		acquisition := codexRecoveryReadAcquisition(t, managerStatePath, spawned.BindingID)
		return acquisition.SourceAcquisitionID != "" && acquisition.SourceAcquisitionID != before.SourceAcquisitionID &&
			acquisition.SourceAcquisitionID == acquisition.NativeAcquisitionID && !acquisition.NativeExited
	})
	if recovered.BindingID != spawned.BindingID || recovered.MemberID != spawned.MemberID ||
		recovered.NativeConversationID != spawned.NativeConversationID || recovered.Timestamps.LastAcquiredAt == nil ||
		*recovered.Timestamps.LastAcquiredAt == *spawned.Timestamps.LastAcquiredAt {
		t.Fatalf("automatic recovery replaced identity or omitted a new acquisition: before=%+v after=%+v", spawned, recovered)
	}
	after := codexRecoveryReadAcquisition(t, managerStatePath, spawned.BindingID)
	if !after.DesiredRunning || after.RecoveryAttemptConsumed || after.SourceAcquisitionID == "" ||
		after.SourceAcquisitionID == before.SourceAcquisitionID || after.SourceAcquisitionID != after.NativeAcquisitionID ||
		after.NativeExited || !after.NativeIdentity.valid() || after.NativeIdentity == before.NativeIdentity {
		t.Fatalf("automatic recovery did not establish a distinct durable physical acquisition: before=%+v after=%+v", before, after)
	}
	codexRecoveryAssertRecoveryJournal(t, managerStatePath, spawned.BindingID, before.SourceAcquisitionID, after.SourceAcquisitionID)
	phase("automatic exact recovery complete acquisition=%s", after.SourceAcquisitionID)
	if serviceID == "" {
		t.Fatal("enabled manager omitted its stable service identity")
	}

	pausing := codexRecoveryInvokeBinding(t, harness, projectPath, "controller.pause",
		fmt.Sprintf(`{"binding_id":%q,"expected_revision":%d}`, recovered.BindingID, recovered.Revision), "codex-recovery-live-pause-before-backlog", true)
	if pausing.PauseState != "pausing" && pausing.PauseState != "paused" {
		t.Fatalf("Pause did not establish durable intent: %+v", pausing)
	}
	paused := codexRecoveryWaitBinding(t, harness, projectPath, spawned.BindingID, "paused-before-backlog", 2*time.Minute, func(binding codexRecoveryBinding) bool {
		return binding.PauseState == "paused" && binding.ControllerState == "none"
	})
	phase("paused controller released before backlog")
	codexRecoveryAssertMemberPaused(t, harness, projectPath, spawned.MemberID)

	channelID := codexRecoveryGlobalChannel(t, harness, projectPath)
	queued := make([]codexRecoveryQueuedMessage, 0, 3)
	for index := 1; index <= 3; index++ {
		marker := fmt.Sprintf("CODEX_GROUPED_BACKLOG_%d_%d", index, time.Now().UnixNano())
		queued = append(queued, codexRecoverySendPaused(t, harness, projectPath, channelID, spawned.MemberID, marker,
			fmt.Sprintf("codex-recovery-live-backlog-%d", index)))
	}
	phase("three original messages queued")

	resumed := codexRecoveryInvokeBinding(t, harness, projectPath, "controller.acquire",
		fmt.Sprintf(`{"binding_id":%q,"expected_revision":%d}`, paused.BindingID, paused.Revision), "codex-recovery-live-resume-backlog", true)
	if resumed.BindingID != spawned.BindingID || resumed.MemberID != spawned.MemberID || resumed.NativeConversationID != spawned.NativeConversationID {
		t.Fatalf("Pause/Resume changed exact identity: before=%+v after=%+v", spawned, resumed)
	}
	for _, message := range queued {
		codexRecoveryWaitDeliverySucceeded(t, harness, projectPath, message.DeliveryID, 2*time.Minute)
	}
	inputID, nativeTurnID := codexRecoveryAssertOneBacklogInput(t, filepath.Join(projectPath, ".teamup", "data", "room.sqlite3"), queued)
	phase("one backlog input=%s native_turn=%s", inputID, nativeTurnID)
	if inputID == "" || !codexRecoveryUUID.MatchString(nativeTurnID) {
		t.Fatalf("grouped backlog omitted exact core/native correlation: input=%q turn=%q", inputID, nativeTurnID)
	}

	readyAfterBacklog := codexRecoveryWaitBinding(t, harness, projectPath, spawned.BindingID, "ready-after-backlog", 2*time.Minute, func(binding codexRecoveryBinding) bool {
		return binding.ControllerState == "ready" && binding.AttachmentState == "online" && binding.TurnState == "idle"
	})
	_ = codexRecoveryInvokeBinding(t, harness, projectPath, "controller.pause",
		fmt.Sprintf(`{"binding_id":%q,"expected_revision":%d}`, readyAfterBacklog.BindingID, readyAfterBacklog.Revision), "codex-recovery-live-pause-for-history", true)
	codexRecoveryWaitBinding(t, harness, projectPath, spawned.BindingID, "paused-for-native-history", 2*time.Minute, func(binding codexRecoveryBinding) bool {
		return binding.PauseState == "paused" && binding.ControllerState == "none"
	})

	thread := codexRecoveryReadNativeThread(t, codexBinary, projectPath, harness.env, spawned.NativeConversationID)
	codexRecoveryAssertGroupedNativeHistory(t, thread, spawned.NativeConversationID, nativeTurnID, inputID, queued)
	phase("exact grouped native user history verified")
}

func codexRecoveryBinaryName() string {
	if value := os.Getenv("TEAMUP_CODEX_RECOVERY_BACKLOG_BINARY"); value != "" {
		return value
	}
	return "codex"
}

func codexRecoveryCopyPrivateFile(t *testing.T, source, destination string) {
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

func codexRecoveryReplaceEnvironment(source []string, replacements ...string) []string {
	values := make(map[string]string, len(replacements))
	for _, replacement := range replacements {
		name, _, _ := strings.Cut(replacement, "=")
		values[name] = replacement
	}
	result := make([]string, 0, len(source)+len(replacements))
	for _, value := range source {
		name, _, _ := strings.Cut(value, "=")
		if _, replaced := values[name]; !replaced {
			result = append(result, value)
		}
	}
	for _, replacement := range replacements {
		result = append(result, replacement)
	}
	return result
}

func codexRecoveryInstallManager(t *testing.T, harness *runtimeHarness, projectPath, codexBinary string) string {
	t.Helper()
	bundle := filepath.Join(harness.root, "session-manager-bundle")
	if err := os.Mkdir(bundle, 0o700); err != nil {
		t.Fatal(err)
	}
	pluginRoot := filepath.Join("..", "..", "plugins", "session-manager")
	managerBinary := filepath.Join(bundle, "teamup-session-manager")
	build := exec.Command("go", "build", "-o", managerBinary, "./cmd/teamup-session-manager")
	build.Dir = pluginRoot
	build.Env = codexRecoveryReplaceEnvironment(harness.env, "GOTOOLCHAIN=local", "GOPROXY=off", "GOSUMDB=off")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build session manager: %v\n%s", err, output)
	}
	for _, name := range []string{"manifest.json", "THIRD_PARTY_NOTICES.txt"} {
		data, err := os.ReadFile(filepath.Join(pluginRoot, name))
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(bundle, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	installed, err := plugininstall.InstallLocal(context.Background(), projectPath, bundle)
	if err != nil {
		t.Fatal(err)
	}
	active := filepath.Join(projectPath, ".teamup", "plugin-config", "teamup.session-manager", "active")
	if err = os.MkdirAll(active, 0o700); err != nil {
		t.Fatal(err)
	}
	config := map[string]any{
		"format_version": 1,
		"profiles": map[string]any{"codex-recovery-live": map[string]any{
			"adapter": "codex-app-server", "supported_version": "0.153.4",
			"codex_binary": codexBinary, "teamup_binary": harness.projectBinary(projectPath),
			"model": "gpt-5.6-luna", "reasoning_effort": "low",
			"sandbox": "danger-full-access", "approval_policy": "never",
		}},
	}
	encoded, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(active, "session-manager.json"), encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(filepath.Dir(installed.ManifestPath), "teamup-session-manager")
}

func codexRecoveryServiceID(t *testing.T, output string) string {
	t.Helper()
	var envelope struct {
		Plugin struct {
			ServiceID string `json:"service_id"`
		} `json:"plugin"`
	}
	if err := json.Unmarshal([]byte(output), &envelope); err != nil || envelope.Plugin.ServiceID == "" {
		t.Fatalf("decode enabled manager service identity: %v; output=%s", err, output)
	}
	return envelope.Plugin.ServiceID
}

func codexRecoveryWaitServiceReady(t *testing.T, harness *runtimeHarness, projectPath string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	var last string
	for time.Now().Before(deadline) {
		output, err := harness.run(projectPath, nil, "plugin", "status", "teamup.session-manager", "--json")
		last = output
		if err == nil {
			var status struct {
				Plugin struct {
					State               string `json:"state"`
					ServiceAvailability string `json:"service_availability"`
				} `json:"plugin"`
			}
			if json.Unmarshal([]byte(output), &status) == nil && status.Plugin.State == "active" && status.Plugin.ServiceAvailability == "ready" {
				return
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("session manager did not become ready: %s", last)
}

func codexRecoveryInvokeBinding(t *testing.T, harness *runtimeHarness, projectPath, operation, input, key string, destructive bool) codexRecoveryBinding {
	t.Helper()
	arguments := []string{"service", "invoke", "teamup.session-manager", operation, "--input", input, "--idempotency-key", key}
	if destructive {
		arguments = append(arguments, "--yes")
	}
	arguments = append(arguments, "--json")
	output, err := harness.run(projectPath, nil, arguments...)
	if err != nil {
		t.Fatalf("invoke %s: %v\n%s", operation, err, output)
	}
	var envelope struct {
		Command struct {
			State        string               `json:"state"`
			TerminalCode string               `json:"terminal_code"`
			Result       codexRecoveryBinding `json:"result"`
		} `json:"command"`
	}
	if err = json.Unmarshal([]byte(output), &envelope); err != nil || envelope.Command.State != "succeeded" {
		t.Fatalf("decode successful %s result: err=%v terminal=%q output=%s", operation, err, envelope.Command.TerminalCode, output)
	}
	return envelope.Command.Result
}

func codexRecoveryWaitBinding(t *testing.T, harness *runtimeHarness, projectPath, bindingID, keyPrefix string, timeout time.Duration, accepted func(codexRecoveryBinding) bool) codexRecoveryBinding {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last codexRecoveryBinding
	var lastOutput string
	for attempt := 0; time.Now().Before(deadline); attempt++ {
		input := fmt.Sprintf(`{"binding_id":%q}`, bindingID)
		arguments := []string{"service", "invoke", "teamup.session-manager", "worker.inspect", "--input", input,
			"--idempotency-key", fmt.Sprintf("codex-recovery-live-inspect-%s-%d", keyPrefix, attempt), "--json"}
		output, err := harness.run(projectPath, nil, arguments...)
		lastOutput = output
		var envelope struct {
			Command struct {
				State  string               `json:"state"`
				Result codexRecoveryBinding `json:"result"`
			} `json:"command"`
		}
		if err == nil && json.Unmarshal([]byte(output), &envelope) == nil && envelope.Command.State == "succeeded" {
			last = envelope.Command.Result
		} else {
			time.Sleep(200 * time.Millisecond)
			continue
		}
		if accepted(last) {
			return last
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("binding %s did not reach %s: %+v; last response=%s", bindingID, keyPrefix, last, lastOutput)
	return codexRecoveryBinding{}
}

func codexRecoveryReadAcquisition(t *testing.T, statePath, bindingID string) codexRecoveryAcquisition {
	t.Helper()
	database, err := sql.Open("sqlite", "file:"+statePath+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	var value codexRecoveryAcquisition
	var desired, consumed, exited int
	var identity []byte
	err = database.QueryRow(`SELECT b.desired_running,coalesce(b.desired_source_acquisition_id,''),b.recovery_attempt_consumed,
		coalesce(n.acquisition_id,''),coalesce(n.command_id,''),coalesce(n.exited,0),coalesce(n.identity,'')
		FROM bindings b LEFT JOIN native_processes n ON n.binding_id=b.id WHERE b.id=?`, bindingID).
		Scan(&desired, &value.SourceAcquisitionID, &consumed, &value.NativeAcquisitionID, &value.NativeCommandID, &exited, &identity)
	if err != nil {
		t.Fatal(err)
	}
	value.DesiredRunning, value.RecoveryAttemptConsumed, value.NativeExited = desired == 1, consumed == 1, exited == 1
	if len(identity) != 0 {
		if err = json.Unmarshal(identity, &value.NativeIdentity); err != nil {
			t.Fatalf("decode native process identity: %v", err)
		}
	}
	return value
}

func (identity codexRecoveryNativeIdentity) valid() bool {
	return identity.PID > 1 && identity.StartTicks > 0 && identity.BootID != "" && identity.GroupID == identity.PID
}

func codexRecoveryAssertRecoveryJournal(t *testing.T, statePath, bindingID, oldAcquisition, newAcquisition string) {
	t.Helper()
	database, err := sql.Open("sqlite", "file:"+statePath+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	var count int
	err = database.QueryRow(`SELECT count(*) FROM journals WHERE binding_id=? AND operation='controller.acquire'
		AND origin='manager_recovery' AND source_acquisition_id=? AND terminal='succeeded' AND report_pending=0`, bindingID, oldAcquisition).Scan(&count)
	if err != nil || count != 1 {
		t.Fatalf("automatic recovery journal count=%d err=%v", count, err)
	}
	var current int
	err = database.QueryRow(`SELECT count(*) FROM native_processes n JOIN journals j ON j.command_id=n.command_id
		WHERE n.binding_id=? AND n.acquisition_id=? AND n.acquisition_id=j.command_id||'/'||(j.target_revision+1)
		AND n.exited=0 AND j.origin='manager_recovery' AND j.source_acquisition_id=? AND j.terminal='succeeded'`,
		bindingID, newAcquisition, oldAcquisition).Scan(&current)
	if err != nil || current != 1 {
		t.Fatalf("new recovery acquisition is not the current durable native process: count=%d err=%v", current, err)
	}
}

func codexRecoveryProcessIdentity(pid int) (startTicks uint64, parentPID int, err error) {
	data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return 0, 0, err
	}
	closing := bytes.LastIndexByte(data, ')')
	if closing < 0 {
		return 0, 0, errors.New("malformed process stat")
	}
	fields := strings.Fields(string(data[closing+1:]))
	if len(fields) <= 19 {
		return 0, 0, errors.New("incomplete process stat")
	}
	parentPID, err = strconv.Atoi(fields[1])
	if err != nil {
		return 0, 0, err
	}
	startTicks, err = strconv.ParseUint(fields[19], 10, 64)
	return startTicks, parentPID, err
}

func codexRecoveryExactManagerPIDs(executable string, parentPID int) ([]int, error) {
	expected, err := filepath.EvalSymlinks(executable)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	var result []int
	for _, entry := range entries {
		pid, parseErr := strconv.Atoi(entry.Name())
		if parseErr != nil || pid <= 1 {
			continue
		}
		actual, readErr := os.Readlink(filepath.Join("/proc", entry.Name(), "exe"))
		if readErr != nil {
			continue
		}
		actual, readErr = filepath.EvalSymlinks(actual)
		if readErr != nil || actual != expected {
			continue
		}
		_, observedParent, statErr := codexRecoveryProcessIdentity(pid)
		if statErr == nil && observedParent == parentPID {
			result = append(result, pid)
		}
	}
	sort.Ints(result)
	return result, nil
}

func codexRecoveryAssertExactManagerTarget(t *testing.T, executable string, parentPID, pid int, startTicks uint64) {
	t.Helper()
	pids, err := codexRecoveryExactManagerPIDs(executable, parentPID)
	if err != nil || len(pids) != 1 || pids[0] != pid {
		t.Fatalf("SIGKILL target is no longer the single exact server-owned manager: target=%d observed=%v err=%v", pid, pids, err)
	}
	currentTicks, currentParent, err := codexRecoveryProcessIdentity(pid)
	if err != nil || currentTicks != startTicks || currentParent != parentPID {
		t.Fatalf("SIGKILL target identity changed: pid=%d ticks=%d/%d parent=%d/%d err=%v", pid, currentTicks, startTicks, currentParent, parentPID, err)
	}
}

func codexRecoveryWaitExactManagerPID(t *testing.T, executable string, parentPID int, timeout time.Duration, excludedPID int, excludedTicks uint64) int {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last []int
	for time.Now().Before(deadline) {
		pids, err := codexRecoveryExactManagerPIDs(executable, parentPID)
		if err == nil {
			last = pids
			if len(pids) == 1 {
				ticks, _, identityErr := codexRecoveryProcessIdentity(pids[0])
				if identityErr == nil && (pids[0] != excludedPID || ticks != excludedTicks) {
					return pids[0]
				}
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("did not observe exactly one new server-owned manager executable %s; pids=%v", executable, last)
	return 0
}

func codexRecoveryWaitProcessGone(t *testing.T, pid int, startTicks uint64, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		current, _, err := codexRecoveryProcessIdentity(pid)
		if err != nil || current != startTicks {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("process %d/%d remained after SIGKILL", pid, startTicks)
}

func codexRecoveryNativeAbsent(identity codexRecoveryNativeIdentity) (bool, error) {
	if !identity.valid() {
		return false, errors.New("invalid native identity")
	}
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return false, err
	}
	if strings.TrimSpace(string(boot)) != identity.BootID {
		return true, nil
	}
	start, _, statErr := codexRecoveryProcessIdentity(identity.PID)
	if statErr == nil && start == identity.StartTicks {
		state, stateErr := codexRecoveryProcessState(identity.PID)
		if stateErr != nil {
			return false, stateErr
		}
		if state != "Z" && state != "X" {
			return false, nil
		}
	} else if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return false, statErr
	}
	err = syscall.Kill(-identity.GroupID, 0)
	if errors.Is(err, syscall.ESRCH) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return false, nil
}

func codexRecoveryProcessState(pid int) (string, error) {
	data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return "", err
	}
	closing := bytes.LastIndexByte(data, ')')
	if closing < 0 {
		return "", errors.New("malformed process stat")
	}
	fields := strings.Fields(string(data[closing+1:]))
	if len(fields) == 0 {
		return "", errors.New("incomplete process stat")
	}
	return fields[0], nil
}

func codexRecoveryWaitNativeAbsent(t *testing.T, identity codexRecoveryNativeIdentity, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var lastErr error
	for time.Now().Before(deadline) {
		absent, err := codexRecoveryNativeAbsent(identity)
		lastErr = err
		if err == nil && absent {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("old native controller/group did not become absent: identity=%+v err=%v", identity, lastErr)
}

func codexRecoveryGlobalChannel(t *testing.T, harness *runtimeHarness, projectPath string) string {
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
		if channel.Name == "global" {
			return channel.ID
		}
	}
	t.Fatalf("global channel missing: %s", output)
	return ""
}

func codexRecoveryAssertMemberPaused(t *testing.T, harness *runtimeHarness, projectPath, memberID string) {
	t.Helper()
	output := harness.mustRun(t, projectPath, "chat", "members", "--json")
	var page struct {
		Members []struct {
			ID             string `json:"id"`
			Membership     string `json:"membership"`
			DeliveryPaused bool   `json:"delivery_paused"`
		} `json:"members"`
	}
	if err := json.Unmarshal([]byte(output), &page); err != nil {
		t.Fatal(err)
	}
	for _, member := range page.Members {
		if member.ID == memberID {
			if member.Membership != "active" || !member.DeliveryPaused {
				t.Fatalf("fully released managed member lacks the durable Pause fence: %+v", member)
			}
			return
		}
	}
	t.Fatalf("paused member %s missing: %s", memberID, output)
}

func codexRecoverySendPaused(t *testing.T, harness *runtimeHarness, projectPath, channelID, memberID, marker, key string) codexRecoveryQueuedMessage {
	t.Helper()
	text := "Preserve this exact grouped-backlog marker as context: " + marker + ". Do not call tools or repeat the marker in a reply."
	output := harness.mustRun(t, projectPath, "chat", "send", "--channel", channelID, "--to", memberID,
		"--text", text, "--priority", "normal", "--idempotency-key", key, "--json")
	var admission struct {
		Message struct {
			ID        string `json:"id"`
			CreatedAt string `json:"created_at"`
		} `json:"message"`
		RecipientResults []struct {
			MemberID      string  `json:"recipient_member_id"`
			DeliveryID    *string `json:"delivery_id"`
			Disposition   string  `json:"disposition"`
			QueueLocation *string `json:"queue_location"`
		} `json:"recipient_results"`
	}
	if err := json.Unmarshal([]byte(output), &admission); err != nil || admission.Message.ID == "" || admission.Message.CreatedAt == "" ||
		len(admission.RecipientResults) != 1 || admission.RecipientResults[0].MemberID != memberID ||
		admission.RecipientResults[0].DeliveryID == nil || admission.RecipientResults[0].Disposition != "queued" ||
		admission.RecipientResults[0].QueueLocation == nil || *admission.RecipientResults[0].QueueLocation != "teamup" {
		t.Fatalf("paused message was not durably queued in Teamup: err=%v output=%s", err, output)
	}
	return codexRecoveryQueuedMessage{Marker: marker, Text: text, MessageID: admission.Message.ID, DeliveryID: *admission.RecipientResults[0].DeliveryID, CreatedAt: admission.Message.CreatedAt}
}

func codexRecoveryWaitDeliverySucceeded(t *testing.T, harness *runtimeHarness, projectPath, deliveryID string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last string
	for time.Now().Before(deadline) {
		output, err := harness.run(projectPath, nil, "chat", "delivery", deliveryID, "--json")
		last = output
		if err == nil {
			var delivery struct {
				State string `json:"state"`
			}
			if json.Unmarshal([]byte(output), &delivery) == nil {
				if delivery.State == "succeeded" {
					return
				}
				if delivery.State == "failed" || delivery.State == "outcome_unknown" || delivery.State == "cancelled" {
					t.Fatalf("delivery %s reached %s: %s", deliveryID, delivery.State, output)
				}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("delivery %s did not succeed: %s", deliveryID, last)
}

func codexRecoveryAssertOneBacklogInput(t *testing.T, roomPath string, messages []codexRecoveryQueuedMessage) (string, string) {
	t.Helper()
	database, err := sql.Open("sqlite", "file:"+roomPath+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	inputID, nativeTurnID := "", ""
	for _, message := range messages {
		var currentInput, resultJSON string
		if err = database.QueryRow(`SELECT coalesce(current_input_id,''),coalesce(result_json,'') FROM deliveries WHERE delivery_id=?`, message.DeliveryID).Scan(&currentInput, &resultJSON); err != nil {
			t.Fatal(err)
		}
		var receipt struct {
			Outcome           string  `json:"outcome"`
			Boundary          string  `json:"boundary"`
			NativeCorrelation *string `json:"native_correlation"`
		}
		if json.Unmarshal([]byte(resultJSON), &receipt) != nil || receipt.Outcome != "succeeded" || receipt.Boundary != "accepted" || receipt.NativeCorrelation == nil {
			t.Fatalf("delivery %s lacks accepted native receipt: %s", message.DeliveryID, resultJSON)
		}
		if inputID == "" {
			inputID, nativeTurnID = currentInput, *receipt.NativeCorrelation
		}
		if currentInput != inputID || *receipt.NativeCorrelation != nativeTurnID {
			t.Fatalf("backlog split across native inputs: delivery=%s input=%s/%s turn=%s/%s", message.DeliveryID, currentInput, inputID, *receipt.NativeCorrelation, nativeTurnID)
		}
	}
	var kind, state, receiptJSON string
	var deliveryCount int
	if err = database.QueryRow(`SELECT coalesce(kind,''),state,coalesce(delivery_count,0),coalesce(receipt_json,'') FROM delivery_inputs WHERE input_id=?`, inputID).
		Scan(&kind, &state, &deliveryCount, &receiptJSON); err != nil {
		t.Fatal(err)
	}
	if kind != "backlog" || state != "finished" || deliveryCount != len(messages) || strings.Count(receiptJSON, nativeTurnID) != 1 {
		t.Fatalf("whole backlog input=%s kind=%s state=%s count=%d receipt=%s", inputID, kind, state, deliveryCount, receiptJSON)
	}
	var associations int
	if err = database.QueryRow(`SELECT count(*) FROM delivery_input_deliveries WHERE input_id=?`, inputID).Scan(&associations); err != nil || associations != len(messages) {
		t.Fatalf("backlog association count=%d err=%v", associations, err)
	}
	for _, message := range messages {
		var count int
		if err = database.QueryRow(`SELECT count(*) FROM delivery_input_deliveries WHERE input_id=? AND delivery_id=?`, inputID, message.DeliveryID).Scan(&count); err != nil || count != 1 {
			t.Fatalf("delivery %s association count=%d err=%v", message.DeliveryID, count, err)
		}
	}
	return inputID, nativeTurnID
}

type codexRecoveryRPC struct {
	command *exec.Cmd
	stdin   io.WriteCloser
	decoder *json.Decoder
	wait    chan error
	nextID  int
	stderr  bytes.Buffer
}

func codexRecoveryStartRPC(t *testing.T, binary, directory string, environment []string) *codexRecoveryRPC {
	t.Helper()
	command := exec.Command(binary, "app-server")
	command.Dir, command.Env = directory, append([]string(nil), environment...)
	stdin, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	rpc := &codexRecoveryRPC{command: command, stdin: stdin, decoder: json.NewDecoder(bufio.NewReaderSize(stdout, 64<<10)), wait: make(chan error, 1), nextID: 1}
	command.Stderr = &rpc.stderr
	if err = command.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { rpc.wait <- command.Wait() }()
	context, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var initialized map[string]any
	if err = rpc.call(context, "initialize", map[string]any{"clientInfo": map[string]string{"name": "teamup-native-acceptance", "version": "1"}, "capabilities": map[string]any{"experimentalApi": true}}, &initialized); err != nil {
		rpc.close()
		t.Fatal(err)
	}
	if err = json.NewEncoder(rpc.stdin).Encode(map[string]any{"method": "initialized", "params": map[string]any{}}); err != nil {
		rpc.close()
		t.Fatal(err)
	}
	return rpc
}

func (rpc *codexRecoveryRPC) call(ctx context.Context, method string, params any, target any) error {
	id := rpc.nextID
	rpc.nextID++
	if err := json.NewEncoder(rpc.stdin).Encode(map[string]any{"id": id, "method": method, "params": params}); err != nil {
		return err
	}
	response := make(chan struct {
		result json.RawMessage
		err    error
	}, 1)
	go func() {
		for {
			var message struct {
				ID     json.RawMessage `json:"id"`
				Result json.RawMessage `json:"result"`
				Error  *struct {
					Code    int    `json:"code"`
					Message string `json:"message"`
				} `json:"error"`
			}
			if err := rpc.decoder.Decode(&message); err != nil {
				response <- struct {
					result json.RawMessage
					err    error
				}{err: err}
				return
			}
			if string(message.ID) != strconv.Itoa(id) {
				continue
			}
			if message.Error != nil {
				response <- struct {
					result json.RawMessage
					err    error
				}{err: fmt.Errorf("codex %s: %s (%d)", method, message.Error.Message, message.Error.Code)}
				return
			}
			response <- struct {
				result json.RawMessage
				err    error
			}{result: message.Result}
			return
		}
	}()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case value := <-response:
		if value.err != nil {
			return value.err
		}
		return json.Unmarshal(value.result, target)
	}
}

func (rpc *codexRecoveryRPC) close() {
	_ = rpc.stdin.Close()
	select {
	case <-rpc.wait:
	case <-time.After(5 * time.Second):
		_ = rpc.command.Process.Kill()
		<-rpc.wait
	}
}

func codexRecoveryTrustProjectHook(t *testing.T, binary, workspace, codexHome string, environment []string) {
	t.Helper()
	projectTrust := "[projects." + strconv.Quote(workspace) + "]\ntrust_level = \"trusted\"\n"
	configPath := filepath.Join(codexHome, "config.toml")
	if err := os.WriteFile(configPath, []byte(projectTrust), 0o600); err != nil {
		t.Fatal(err)
	}
	rpc := codexRecoveryStartRPC(t, binary, workspace, environment)
	defer rpc.close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var response struct {
		Data []struct {
			CWD    string `json:"cwd"`
			Errors []any  `json:"errors"`
			Hooks  []struct {
				Key         string  `json:"key"`
				CurrentHash string  `json:"currentHash"`
				Enabled     bool    `json:"enabled"`
				EventName   string  `json:"eventName"`
				HandlerType string  `json:"handlerType"`
				Server      string  `json:"server"`
				Tool        string  `json:"tool"`
				Matcher     *string `json:"matcher"`
				Source      string  `json:"source"`
				SourcePath  string  `json:"sourcePath"`
			} `json:"hooks"`
		} `json:"data"`
	}
	if err := rpc.call(ctx, "hooks/list", map[string]any{"cwds": []string{workspace}}, &response); err != nil {
		t.Fatal(err)
	}
	expectedPath := filepath.Join(workspace, ".codex", "hooks.json")
	type hookIdentity struct{ key, hash string }
	var matches []hookIdentity
	for _, entry := range response.Data {
		if entry.CWD != workspace || len(entry.Errors) != 0 {
			continue
		}
		for _, hook := range entry.Hooks {
			if hook.Enabled && hook.EventName == "sessionStart" && hook.HandlerType == "mcpTool" && hook.Server == "teamup" && hook.Tool == "attach" &&
				hook.Matcher != nil && *hook.Matcher == "^(startup|resume|clear|compact)$" && hook.Source == "project" && hook.SourcePath == expectedPath && hook.Key != "" && hook.CurrentHash != "" {
				matches = append(matches, hookIdentity{hook.Key, hook.CurrentHash})
			}
		}
	}
	if len(matches) != 1 {
		t.Fatalf("expected one exact disposable Teamup hook, got %d", len(matches))
	}
	contents := projectTrust + "\n[hooks.state." + strconv.Quote(matches[0].key) + "]\ntrusted_hash = " + strconv.Quote(matches[0].hash) + "\n"
	if err := os.WriteFile(configPath, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}

func codexRecoveryReadNativeThread(t *testing.T, binary, workspace string, environment []string, threadID string) json.RawMessage {
	t.Helper()
	rpc := codexRecoveryStartRPC(t, binary, workspace, environment)
	defer rpc.close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var response struct {
		Thread json.RawMessage `json:"thread"`
	}
	if err := rpc.call(ctx, "thread/read", map[string]any{"threadId": threadID, "includeTurns": true}, &response); err != nil {
		t.Fatal(err)
	}
	return response.Thread
}

func codexRecoveryAssertGroupedNativeHistory(t *testing.T, raw json.RawMessage, threadID, nativeTurnID, inputID string, messages []codexRecoveryQueuedMessage) {
	t.Helper()
	var thread struct {
		ID    string `json:"id"`
		Turns []struct {
			ID    string            `json:"id"`
			Items []json.RawMessage `json:"items"`
		} `json:"turns"`
	}
	if err := json.Unmarshal(raw, &thread); err != nil || thread.ID != threadID {
		t.Fatalf("read exact native thread: id=%q want=%q err=%v", thread.ID, threadID, err)
	}
	markerSet := make(map[string]struct{}, len(messages))
	for _, message := range messages {
		markerSet[message.Marker] = struct{}{}
	}
	matchingTurns, matchingItems := 0, 0
	matchedTurnID, matchedText := "", ""
	for _, turn := range thread.Turns {
		turnMatched := false
		for _, item := range turn.Items {
			var document any
			if json.Unmarshal(item, &document) != nil {
				continue
			}
			object, ok := document.(map[string]any)
			if !ok || object["type"] != "userMessage" {
				continue
			}
			text := strings.Join(codexRecoveryAllStrings(document), "\n")
			containsMarker := false
			for marker := range markerSet {
				containsMarker = containsMarker || strings.Contains(text, marker)
			}
			if containsMarker {
				matchingItems++
				turnMatched = true
				matchedText = text
			}
		}
		if turnMatched {
			matchingTurns++
			matchedTurnID = turn.ID
		}
	}
	if matchingTurns != 1 || matchingItems != 1 || matchedTurnID != nativeTurnID {
		t.Fatalf("grouped backlog native evidence turns=%d items=%d turn=%q want=%q", matchingTurns, matchingItems, matchedTurnID, nativeTurnID)
	}
	if strings.Count(matchedText, "[Teamup input "+inputID+": 3 messages]") != 1 {
		t.Fatalf("native grouped input header missing or duplicated for %s", inputID)
	}
	for _, message := range messages {
		for label, value := range map[string]string{"full original text": message.Text, "marker": message.Marker, "message ID": message.MessageID, "timestamp": message.CreatedAt} {
			if count := strings.Count(matchedText, value); count != 1 {
				t.Fatalf("native grouped item %s %q count=%d, want 1", label, value, count)
			}
		}
	}
}

func codexRecoveryAllStrings(value any) []string {
	var result []string
	var visit func(any)
	visit = func(current any) {
		switch typed := current.(type) {
		case string:
			result = append(result, typed)
		case []any:
			for _, item := range typed {
				visit(item)
			}
		case map[string]any:
			keys := make([]string, 0, len(typed))
			for key := range typed {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			for _, key := range keys {
				visit(typed[key])
			}
		}
	}
	visit(value)
	return result
}

func TestCodexRecoveryGroupedNativeHistoryAssertionHelper(t *testing.T) {
	messages := []codexRecoveryQueuedMessage{
		{Marker: "MARKER_ONE", Text: "First exact original MARKER_ONE.", MessageID: "msg_one", CreatedAt: "2026-10-03T10:00:00.123456Z"},
		{Marker: "MARKER_TWO", Text: "Second exact original MARKER_TWO.", MessageID: "msg_two", CreatedAt: "2026-10-03T10:00:01.123456Z"},
		{Marker: "MARKER_THREE", Text: "Third exact original MARKER_THREE.", MessageID: "msg_three", CreatedAt: "2026-10-03T10:00:02.123456Z"},
	}
	text := "[Teamup input inp_grouped: 3 messages]\n"
	for _, message := range messages {
		text += "[Teamup message " + message.MessageID + "]\nAccepted at: " + message.CreatedAt + "\n" + message.Text + "\n"
	}
	raw := json.RawMessage(`{"id":"11111111-1111-1111-1111-111111111111","turns":[` +
		`{"id":"22222222-2222-2222-2222-222222222222","items":[{"type":"userMessage","content":[{"type":"inputText","text":` + strconv.Quote(text) + `}]}]}` +
		`]}`)
	codexRecoveryAssertGroupedNativeHistory(t, raw, "11111111-1111-1111-1111-111111111111", "22222222-2222-2222-2222-222222222222", "inp_grouped", messages)
}
