//go:build linux

package manager

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codexproxy"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

const codexFullCrashHelperEnvironment = "TEAMUP_TEST_CODEX_FULL_CRASH_HELPER"

type codexFullCrashIdentity struct {
	BindingID       string `json:"binding_id"`
	NativeID        string `json:"native_id"`
	MemberID        string `json:"member_id"`
	Revision        int64  `json:"revision"`
	AppServerPID    int    `json:"app_server_pid"`
	ProxyPID        int    `json:"proxy_pid"`
	SocketPath      string `json:"socket_path"`
	ControlDir      string `json:"control_dir"`
	LifecycleSocket string `json:"lifecycle_socket"`
	DriverSocket    string `json:"driver_socket"`
}

// TestLiveCodexManagerCrashReacquire is the complete crash-ownership gate for
// the attachable profile. A re-executed manager owns the production NativeManager,
// private App Server, lifecycle/driver endpoints, and real MCP proxy. After
// SIGKILL, a fresh manager reconciles and reacquires the exact durable binding.
func TestLiveCodexManagerCrashReacquire(t *testing.T) {
	if os.Getenv("TEAMUP_RUN_CODEX_FULL_CRASH_LIVE") != "1" {
		t.Skip("set TEAMUP_RUN_CODEX_FULL_CRASH_LIVE=1 to run the account-backed full Codex crash/reacquire gate")
	}
	binaryName := os.Getenv("TEAMUP_CODEX_FULL_CRASH_BINARY")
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
	artifacts := privateLiveDirectory(t, "teamup-codex-full-crash-live.")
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
	trustDisposableCodexHook(t, codexBinary, workspace, codexHome)
	t.Cleanup(func() { _, _ = runLiveCommand(workspace, teamupBinary, "server", "down", "--force") })

	statePath := filepath.Join(artifacts, "manager-state", "state.sqlite3")
	model := os.Getenv("TEAMUP_CODEX_FULL_CRASH_MODEL")
	if model == "" {
		model = "gpt-5.6-luna"
	}
	command := exec.Command(os.Args[0], "-test.run=^TestCodexFullCrashOwnerHelper$")
	command.Env = append(os.Environ(),
		codexFullCrashHelperEnvironment+"=1",
		"TEAMUP_TEST_CODEX_FULL_CRASH_PROJECT="+projectID,
		"TEAMUP_TEST_CODEX_FULL_CRASH_STATE="+statePath,
		"TEAMUP_TEST_CODEX_FULL_CRASH_MANAGER="+managerBinary,
		"TEAMUP_TEST_CODEX_FULL_CRASH_TEAMUP="+selectedLiveCoreBinary(workspace),
		"TEAMUP_TEST_CODEX_FULL_CRASH_CODEX="+codexBinary,
		"TEAMUP_TEST_CODEX_FULL_CRASH_WORKSPACE="+workspace,
		"TEAMUP_TEST_CODEX_FULL_CRASH_MODEL="+model,
	)
	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr, err := command.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = command.Start(); err != nil {
		t.Fatal(err)
	}
	var diagnostics crashDiagnosticBuffer
	var stdoutDiagnostics crashDiagnosticBuffer
	go func() { _, _ = io.Copy(&diagnostics, stderr) }()
	waitResult := make(chan error, 1)
	go func() { waitResult <- command.Wait() }()
	identityResult := make(chan struct {
		identity codexFullCrashIdentity
		err      error
	}, 1)
	go func() {
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 64<<10), 1<<20)
		for scanner.Scan() {
			line := scanner.Bytes()
			var identity codexFullCrashIdentity
			if json.Unmarshal(line, &identity) == nil && identity.BindingID != "" {
				identityResult <- struct {
					identity codexFullCrashIdentity
					err      error
				}{identity: identity}
				return
			}
			_, _ = stdoutDiagnostics.Write(append(append([]byte(nil), line...), '\n'))
		}
		decodeErr := scanner.Err()
		if decodeErr == nil {
			decodeErr = errors.New("helper exited without a managed identity")
		}
		identityResult <- struct {
			identity codexFullCrashIdentity
			err      error
		}{err: decodeErr}
	}()
	var identity codexFullCrashIdentity
	select {
	case result := <-identityResult:
		if result.err != nil {
			_ = command.Process.Kill()
			<-waitResult
			t.Fatalf("read full crash helper identity: %v; stdout=%q stderr=%q", result.err, stdoutDiagnostics.String(), diagnostics.String())
		}
		identity = result.identity
	case waitErr := <-waitResult:
		t.Fatalf("full crash helper exited before readiness: %v; stdout=%q stderr=%q", waitErr, stdoutDiagnostics.String(), diagnostics.String())
	case <-time.After(2 * time.Minute):
		_ = command.Process.Kill()
		<-waitResult
		t.Fatalf("timed out waiting for full crash helper; stderr=%q", diagnostics.String())
	}
	validateFullCrashIdentity(t, identity)
	t.Cleanup(func() { cleanupFullCrashRuntime(t, identity) })

	registry, err := codex.NewAttachRegistry(statePath)
	if err != nil {
		t.Fatal(err)
	}
	beforeCrashDescriptor, err := registry.Load(identity.BindingID)
	if err != nil || beforeCrashDescriptor.SocketPath != identity.SocketPath {
		t.Fatalf("live helper attach descriptor=%+v err=%v", beforeCrashDescriptor, err)
	}
	if err = command.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-waitResult:
	case <-time.After(10 * time.Second):
		t.Fatal("killed full manager helper did not exit")
	}
	waitForProcessExit(t, identity.AppServerPID, "Codex App Server")
	waitForProcessExit(t, identity.ProxyPID, "binding-scoped Codex proxy")
	if _, err = registry.Load(identity.BindingID); err == nil {
		t.Fatal("stale attach descriptor remained live after manager crash")
	}
	connection, dialErr := net.DialTimeout("unix", identity.SocketPath, time.Second)
	if dialErr == nil {
		_ = connection.Close()
		t.Fatal("crashed manager's App Server endpoint accepted a connection")
	}

	state, err := store.Open(context.Background(), statePath, projectID)
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	document := fullCrashDocument(statePath, workspace, codexBinary, selectedLiveCoreBinary(workspace), model)
	runtime, err := NewLocalCodexRuntime(managerBinary, os.Environ(), statePath)
	if err != nil {
		t.Fatal(err)
	}
	manager, err := NewNativeManager(state, document, runtime)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.CloseOwned(context.Background())
	gateCtx, cancelGate := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancelGate()
	if err = manager.ReconcileRestart(gateCtx); err != nil {
		t.Fatal(err)
	}
	reconciled, err := state.Get(gateCtx, identity.BindingID)
	if err != nil {
		t.Fatal(err)
	}
	if reconciled.ControllerState != "none" || reconciled.NativeLocator != identity.NativeID || reconciled.MemberID != identity.MemberID {
		t.Fatalf("restart reconciliation changed durable identity or retained controller: %+v", reconciled)
	}
	acquired := successfulProjection(t, manager.Mutate(gateCtx, MutationRequest{
		CommandID: "cmd_codex_full_crash_acquire", InputDigest: testDigest("codex-full-crash-acquire"), Operation: "controller.acquire",
		Input: operations.MutationInput{BindingID: identity.BindingID, ExpectedRevision: reconciled.Revision},
	}))
	if acquired.NativeConversationID == nil || *acquired.NativeConversationID != identity.NativeID || acquired.MemberID == nil || *acquired.MemberID != identity.MemberID {
		t.Fatalf("crash reacquire changed identity: before=%+v after=%+v", identity, acquired)
	}
	afterCrashDescriptor, err := registry.Load(identity.BindingID)
	if err != nil || afterCrashDescriptor.Generation == beforeCrashDescriptor.Generation || afterCrashDescriptor.ManagerPID != os.Getpid() {
		t.Fatalf("reacquired attach descriptor=%+v err=%v", afterCrashDescriptor, err)
	}
	released := successfulProjection(t, manager.Mutate(gateCtx, MutationRequest{
		CommandID: "cmd_codex_full_crash_release", InputDigest: testDigest("codex-full-crash-release"), Operation: "controller.release",
		Input: operations.MutationInput{BindingID: identity.BindingID, ExpectedRevision: acquired.Revision},
	}))
	if released.ControllerState != "none" {
		t.Fatalf("post-crash release retained controller: %+v", released)
	}
	if _, err = registry.Load(identity.BindingID); err == nil {
		t.Fatal("attach descriptor survived post-crash release")
	}
}

// TestCodexFullCrashOwnerHelper is re-executed by the guarded live gate. It is
// inert during ordinary package tests.
func TestCodexFullCrashOwnerHelper(t *testing.T) {
	if os.Getenv(codexFullCrashHelperEnvironment) != "1" {
		return
	}
	projectID := os.Getenv("TEAMUP_TEST_CODEX_FULL_CRASH_PROJECT")
	statePath := os.Getenv("TEAMUP_TEST_CODEX_FULL_CRASH_STATE")
	managerBinary := os.Getenv("TEAMUP_TEST_CODEX_FULL_CRASH_MANAGER")
	teamupBinary := os.Getenv("TEAMUP_TEST_CODEX_FULL_CRASH_TEAMUP")
	codexBinary := os.Getenv("TEAMUP_TEST_CODEX_FULL_CRASH_CODEX")
	workspace := os.Getenv("TEAMUP_TEST_CODEX_FULL_CRASH_WORKSPACE")
	model := os.Getenv("TEAMUP_TEST_CODEX_FULL_CRASH_MODEL")
	state, err := store.Open(context.Background(), statePath, projectID)
	if err != nil {
		t.Fatal(err)
	}
	document := fullCrashDocument(statePath, workspace, codexBinary, teamupBinary, model)
	runtime, err := NewLocalCodexRuntime(managerBinary, os.Environ(), statePath)
	if err != nil {
		t.Fatal(err)
	}
	manager, err := NewNativeManager(state, document, runtime)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	spawnOutcome := manager.Spawn(ctx, SpawnRequest{
		CommandID: "cmd_codex_full_crash_spawn", InputDigest: testDigest("codex-full-crash-spawn"),
		Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "codex-crash-live"},
	})
	if spawnOutcome.Terminal != "succeeded" {
		profile, prepareErr := runtime.Prepare(document.Profiles["codex-crash-live"])
		if prepareErr != nil {
			t.Fatalf("managed spawn=%+v; direct prepare error=%v", spawnOutcome, prepareErr)
		}
		probe, launchErr := runtime.Launch(ctx, profile)
		if launchErr == nil {
			_ = probe.Close(context.Background())
		}
		t.Fatalf("managed spawn=%+v; direct launch error=%v", spawnOutcome, launchErr)
	}
	managed := successfulProjection(t, spawnOutcome)
	if managed.AdapterVersion != "1" || managed.MemberID == nil || managed.NativeConversationID == nil {
		t.Fatalf("full crash spawn omitted identity: %+v", managed)
	}
	binding, err := state.Get(ctx, managed.BindingID)
	if err != nil {
		t.Fatal(err)
	}
	manager.mu.Lock()
	control := manager.controls[managed.BindingID]
	manager.mu.Unlock()
	if control == nil {
		t.Fatal("full crash helper retained no managed control")
	}
	controller, ok := control.controller.(*codex.Controller)
	if !ok {
		t.Fatalf("unexpected full crash controller %T", control.controller)
	}
	plane, ok := control.plane.(*localCodexControl)
	if !ok {
		t.Fatalf("unexpected full crash control plane %T", control.plane)
	}
	proxyPID, err := waitForBindingProxy(ctx, managerBinary, managed.BindingID)
	if err != nil {
		t.Fatal(err)
	}
	if managed.NativeConversationID == nil || *managed.NativeConversationID != binding.NativeLocator {
		t.Fatal("managed projection did not retain the exact native conversation ID")
	}
	identity := codexFullCrashIdentity{
		BindingID: managed.BindingID, NativeID: binding.NativeLocator, MemberID: *managed.MemberID,
		Revision: managed.Revision, AppServerPID: controller.ProcessID(), ProxyPID: proxyPID,
		SocketPath: controller.UnixSocketPath(), ControlDir: plane.directory,
		LifecycleSocket: plane.lifecycle.Path(), DriverSocket: plane.driver.Path(),
	}
	if err = json.NewEncoder(os.Stdout).Encode(identity); err != nil {
		t.Fatal(err)
	}
	select {}
}

func fullCrashDocument(statePath, workspace, codexBinary, teamupBinary, model string) config.Document {
	return config.Document{
		FormatVersion: config.FormatVersion, StatePath: statePath, Workspace: workspace,
		Profiles: map[string]config.Profile{"codex-crash-live": {
			Adapter:   config.CodexAdapterID,
			Workspace: workspace, CodexBinary: codexBinary, TeamupBinary: teamupBinary,
			Model: model, ReasoningEffort: "low", Sandbox: "danger-full-access", ApprovalPolicy: "never",
			AllowExternalClients: true,
		}},
	}
}

func waitForBindingProxy(ctx context.Context, executable, bindingID string) (int, error) {
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		pid, err := bindingProxyPID(executable, bindingID)
		if err == nil && pid > 1 {
			return pid, nil
		}
		select {
		case <-ctx.Done():
			return 0, fmt.Errorf("binding proxy did not appear: %w", ctx.Err())
		case <-ticker.C:
		}
	}
}

func bindingProxyPID(executable, bindingID string) (int, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return 0, err
	}
	wantedEnvironment := []byte(codexproxy.BindingEnvironment + "=" + bindingID + "\x00")
	wantedCommand := []byte(executable + "\x00proxy\x00")
	match := 0
	for _, entry := range entries {
		pid, parseErr := strconv.Atoi(entry.Name())
		if parseErr != nil || pid <= 1 {
			continue
		}
		command, commandErr := os.ReadFile(filepath.Join("/proc", entry.Name(), "cmdline"))
		if commandErr != nil || !bytes.Contains(command, wantedCommand) {
			continue
		}
		environment, environmentErr := os.ReadFile(filepath.Join("/proc", entry.Name(), "environ"))
		if environmentErr == nil && bytes.Contains(environment, wantedEnvironment) {
			if match != 0 {
				return 0, errors.New("multiple binding-scoped proxy processes found")
			}
			match = pid
		}
	}
	if match == 0 {
		return 0, errors.New("binding-scoped proxy process not found")
	}
	return match, nil
}

func validateFullCrashIdentity(t *testing.T, identity codexFullCrashIdentity) {
	t.Helper()
	if !strings.HasPrefix(identity.BindingID, "bnd_") || !codex.ValidThreadID(identity.NativeID) || identity.MemberID == "" ||
		identity.Revision <= 0 || identity.AppServerPID <= 1 || identity.ProxyPID <= 1 || identity.AppServerPID == identity.ProxyPID ||
		identity.SocketPath == "" || identity.ControlDir == "" || identity.LifecycleSocket == "" || identity.DriverSocket == "" {
		t.Fatalf("invalid full crash helper identity: %+v", identity)
	}
}

func waitForProcessExit(t *testing.T, pid int, description string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if syscall.Kill(pid, 0) != nil {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("%s process %d survived manager crash", description, pid)
}

func cleanupFullCrashRuntime(t *testing.T, identity codexFullCrashIdentity) {
	t.Helper()
	if filepath.Base(identity.ControlDir) == "" || !strings.HasPrefix(filepath.Base(identity.ControlDir), "tu-sm-codex.") {
		t.Errorf("refusing to clean unexpected control directory %q", identity.ControlDir)
		return
	}
	socketDir := filepath.Dir(identity.SocketPath)
	if !strings.HasPrefix(filepath.Base(socketDir), "tu-sm-codex-ws.") {
		t.Errorf("refusing to clean unexpected App Server directory %q", socketDir)
		return
	}
	for _, path := range []string{identity.LifecycleSocket, identity.DriverSocket, identity.SocketPath} {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Errorf("remove crash artifact %s: %v", path, err)
		}
	}
	for _, directory := range []string{identity.ControlDir, socketDir} {
		if err := os.Remove(directory); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Errorf("remove crash directory %s: %v", directory, err)
		}
	}
}

type crashDiagnosticBuffer struct {
	mu   sync.Mutex
	data []byte
}

func (buffer *crashDiagnosticBuffer) Write(data []byte) (int, error) {
	buffer.mu.Lock()
	defer buffer.mu.Unlock()
	buffer.data = append(buffer.data, data...)
	if len(buffer.data) > 32<<10 {
		buffer.data = append([]byte(nil), buffer.data[len(buffer.data)-(32<<10):]...)
	}
	return len(data), nil
}

func (buffer *crashDiagnosticBuffer) String() string {
	buffer.mu.Lock()
	defer buffer.mu.Unlock()
	return string(buffer.data)
}
