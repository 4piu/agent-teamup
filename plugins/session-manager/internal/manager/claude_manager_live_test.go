package manager

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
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
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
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
	originalEnvironment := os.Environ()
	root, pluginRoot := repositoryRoots(t)
	evidence := newRetainableLiveDirectory(t, "teamup-claude-manager-live.")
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
	var createdNativeSessionID string
	t.Cleanup(func() {
		if t.Failed() {
			evidence.retain("test failed")
		}
		if _, downErr := runLiveCommand(workspace, teamupBinary, "server", "down", "--force"); downErr != nil {
			evidence.retain("Teamup server teardown failed")
			t.Errorf("stop disposable Claude project server; retained %s: %v", artifacts, downErr)
		}
		cleanupCtx, cancelCleanup := context.WithTimeout(authorizedContext(), 30*time.Second)
		defer cancelCleanup()
		command := exec.CommandContext(cleanupCtx, claudeBinary, "project", "purge", "--yes", workspace)
		command.Env = originalEnvironment
		if purgeErr := command.Run(); purgeErr != nil {
			evidence.retain("Claude project purge failed")
			t.Errorf("purge disposable Claude project for exact session %q; retained %s: %v", createdNativeSessionID, artifacts, purgeErr)
		}
	})

	statePath := filepath.Join(artifacts, "manager-state", "state.sqlite3")
	state, err := store.Open(authorizedContext(), statePath, projectID)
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
		closeCtx, cancel := context.WithTimeout(authorizedContext(), 10*time.Second)
		defer cancel()
		_ = manager.CloseOwned(closeCtx)
	})

	gateCtx, cancelGate := context.WithTimeout(authorizedContext(), 5*time.Minute)
	defer cancelGate()
	manager.SetControlOwnerClient(serviceClient)
	manager.SetPauseFenceClient(serviceClient)
	manager.SetServiceContextClient(serviceClient)
	if err = manager.InitializeServiceContext(gateCtx); err != nil {
		t.Fatal(err)
	}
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
	createdNativeSessionID = *managed.NativeConversationID

	channelID := liveGlobalChannel(t, workspace, teamupBinary)
	marker := "teamup-managed-live-reply-7c3d"
	prompt := "Use the Teamup room_snapshot tool to identify the human member, then call the Teamup send tool in the global channel to send that human exactly this text: " + marker + ". Do not merely answer this native prompt."
	sendLiveMessage(t, workspace, teamupBinary, channelID, *managed.MemberID, prompt, "claude-managed-live-normal", "")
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

type retainableLiveDirectory struct {
	path     string
	retained bool
	reason   string
}

func newRetainableLiveDirectory(t *testing.T, pattern string) *retainableLiveDirectory {
	t.Helper()
	directory, err := os.MkdirTemp("", pattern)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	evidence := &retainableLiveDirectory{path: directory}
	t.Cleanup(func() {
		if evidence.retained {
			t.Logf("retained live-test evidence at %s: %s", evidence.path, evidence.reason)
			return
		}
		if err := os.RemoveAll(evidence.path); err != nil {
			t.Errorf("remove live-test evidence %s: %v", evidence.path, err)
		}
	})
	return evidence
}

func (evidence *retainableLiveDirectory) retain(reason string) {
	evidence.retained = true
	if evidence.reason == "" {
		evidence.reason = reason
	}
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
	projectID, _ := initializeLiveProjectMode(t, teamupBinary, workspace, false)
	return projectID
}

func initializeAuthenticatedLiveProject(t *testing.T, teamupBinary, workspace string) (string, *teamup.Client) {
	t.Helper()
	return initializeLiveProjectMode(t, teamupBinary, workspace, true)
}

func initializeLiveProjectMode(t *testing.T, teamupBinary, workspace string, captureService bool) (string, *teamup.Client) {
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
	var listener *net.UnixListener
	var bootstrapResult chan struct {
		document teamup.Bootstrap
		err      error
	}
	if captureService {
		listenerDirectory, listenErr := os.MkdirTemp("", "tu-live-service.")
		if listenErr != nil {
			t.Fatal(listenErr)
		}
		if listenErr = os.Chmod(listenerDirectory, 0o700); listenErr != nil {
			t.Fatal(listenErr)
		}
		listenerPath := filepath.Join(listenerDirectory, "bootstrap.sock")
		listener, listenErr = net.ListenUnix("unix", &net.UnixAddr{Name: listenerPath, Net: "unix"})
		if listenErr != nil {
			t.Fatal(listenErr)
		}
		t.Cleanup(func() {
			_ = listener.Close()
			_ = os.RemoveAll(listenerDirectory)
		})
		testBinary, executableErr := os.Executable()
		if executableErr != nil {
			t.Fatal(executableErr)
		}
		script := fmt.Sprintf("#!/bin/sh\nexec env TEAMUP_TEST_LIVE_SERVICE_BOOTSTRAP=1 %q -test.run=^TestLiveServiceBootstrapHelper$ -- %q\n", testBinary, listenerPath)
		if err = os.WriteFile(pluginExecutable, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		bootstrapResult = make(chan struct {
			document teamup.Bootstrap
			err      error
		}, 1)
		go func() {
			connection, acceptErr := listener.AcceptUnix()
			if acceptErr != nil {
				bootstrapResult <- struct {
					document teamup.Bootstrap
					err      error
				}{err: acceptErr}
				return
			}
			defer connection.Close()
			var document teamup.Bootstrap
			decodeErr := json.NewDecoder(connection).Decode(&document)
			bootstrapResult <- struct {
				document teamup.Bootstrap
				err      error
			}{document: document, err: decodeErr}
		}()
	} else {
		buildLiveBinary(t, pluginRoot, "./cmd/teamup-session-manager", pluginExecutable)
	}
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
	if !captureService {
		return match, nil
	}
	select {
	case result := <-bootstrapResult:
		if result.err != nil {
			t.Fatal(result.err)
		}
		client, clientErr := teamup.NewClient(result.document)
		if clientErr != nil {
			t.Fatal(clientErr)
		}
		return match, client
	case <-time.After(15 * time.Second):
		t.Fatal("enabled service did not provide its private bootstrap")
	}
	return "", nil
}

// TestLiveServiceBootstrapHelper receives one real enabled-service bootstrap
// over the production private descriptor, forwards it once over a test-owned
// Unix socket, then renews only that exact service session. It never writes the
// credential to disk, argv, native configuration, model input, or diagnostics.
func TestLiveServiceBootstrapHelper(t *testing.T) {
	if os.Getenv("TEAMUP_TEST_LIVE_SERVICE_BOOTSTRAP") != "1" {
		return
	}
	if len(os.Args) < 2 {
		t.Fatal("live service bootstrap helper omitted its private socket")
	}
	document, err := teamup.ReadBootstrap()
	if err != nil {
		t.Fatal(err)
	}
	connection, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: os.Args[len(os.Args)-1], Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	if err = json.NewEncoder(connection).Encode(document); err != nil {
		t.Fatal(err)
	}
	_ = connection.Close()
	client, err := teamup.NewClient(document)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	interval := time.Duration(document.HeartbeatIntervalMS) * time.Millisecond
	for {
		ctx, cancel := context.WithTimeout(authorizedContext(), 15*time.Second)
		err = client.Publish(ctx, true, nil)
		cancel()
		if err != nil {
			return
		}
		time.Sleep(interval)
	}
}

func selectedLiveCoreBinary(workspace string) string {
	return filepath.Join(workspace, ".teamup", "programs", "core", "teamup-core")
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

// liveMessage is one admitted room message as the chat CLI reports it.
type liveMessage struct {
	ID         string   `json:"id"`
	Sequence   int64    `json:"accepted_sequence"`
	Sender     string   `json:"sender_member_id"`
	ChannelID  string   `json:"channel_id"`
	Recipients []string `json:"recipient_member_ids"`
	Content    struct {
		Text string `json:"text"`
	} `json:"content"`
}

// sendLiveMessage sends one directed room message as the operator, optionally
// in reply to another, and checks its durable admission. Since the P2 mailbox
// model, admission is the whole send contract: delivery is the recipient's
// own wake and inbox read.
func sendLiveMessage(t *testing.T, workspace, teamupBinary, channelID, memberID, text, idempotencyKey, replyTo string) liveMessage {
	t.Helper()
	arguments := []string{"chat", "send", "--channel", channelID, "--to", memberID, "--text", text, "--idempotency-key", idempotencyKey, "--json"}
	if replyTo != "" {
		arguments = append(arguments, "--reply-to", replyTo)
	}
	output, err := runLiveCommand(workspace, teamupBinary, arguments...)
	if err != nil {
		t.Fatalf("send live message: %v (%s)", err, output)
	}
	var admission struct {
		Message liveMessage `json:"message"`
	}
	if json.Unmarshal([]byte(output), &admission) != nil || admission.Message.ID == "" || admission.Message.Sender == "" ||
		admission.Message.ChannelID != channelID || len(admission.Message.Recipients) != 1 || admission.Message.Recipients[0] != memberID {
		t.Fatalf("live message admission = %s", output)
	}
	return admission.Message
}
