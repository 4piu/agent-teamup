//go:build linux || darwin

package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/localruntime"
)

const clientLaunchTestProjectID = "prj_00000000000000000000000000"

func clientLaunchTestSocket(t *testing.T) string {
	t.Helper()
	path, err := localruntime.Endpoint(clientLaunchTestProjectID, os.Geteuid())
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRegisteredClientReceivesOnlyBoundedNonSecretBootstrap(t *testing.T) {
	registry, pluginID, output := newClientLaunchFixture(t, "exit")
	t.Setenv("TEAMUP_AMBIENT_SECRET", "must-not-pass")
	var stdout, stderr strings.Builder
	err := RunRegisteredClient(context.Background(), registry, pluginID, ClientLaunchContext{
		ProjectID: clientLaunchTestProjectID, ProjectRoot: t.TempDir(),
		SocketPath: clientLaunchTestSocket(t),
	}, &stdout, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	document := readClientHelperOutput(t, output)
	if document.Bootstrap.ProtocolVersion != PluginProtocolVersion ||
		document.Bootstrap.ProjectID != clientLaunchTestProjectID ||
		document.Bootstrap.PluginID != pluginID || document.Bootstrap.ProjectRoot == "" ||
		document.Bootstrap.SocketPath == "" {
		t.Fatalf("client bootstrap = %#v", document.Bootstrap)
	}
	encoded, _ := json.Marshal(document.Bootstrap)
	for _, forbidden := range []string{"session_handle", "service_id", "credential", "member_id", "must-not-pass"} {
		if strings.Contains(string(encoded), forbidden) {
			t.Fatalf("client bootstrap exposed %q: %s", forbidden, encoded)
		}
	}
	if document.BootstrapFD != "3" || strings.Contains(document.Environment, "TEAMUP_AMBIENT_SECRET") {
		t.Fatalf("client environment = %q, bootstrap FD = %q", document.Environment, document.BootstrapFD)
	}
}

func TestRegisteredClientCancellationStopsExactChild(t *testing.T) {
	registry, pluginID, output := newClientLaunchFixture(t, "wait")
	projectRoot := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		result <- RunRegisteredClient(ctx, registry, pluginID, ClientLaunchContext{
			ProjectID: clientLaunchTestProjectID, ProjectRoot: projectRoot,
			SocketPath: clientLaunchTestSocket(t),
		}, io.Discard, io.Discard)
	}()
	document := waitClientHelperOutput(t, output)
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled client error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled client did not stop")
	}
	if err := syscall.Kill(document.PID, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("client PID %d remains after cancellation: %v", document.PID, err)
	}
}

func TestRegisteredClientCancellationEscalatesAndReapsStubbornChild(t *testing.T) {
	registry, pluginID, output := newClientLaunchFixture(t, "ignore-term")
	projectRoot := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		result <- RunRegisteredClient(ctx, registry, pluginID, ClientLaunchContext{
			ProjectID: clientLaunchTestProjectID, ProjectRoot: projectRoot,
			SocketPath: clientLaunchTestSocket(t),
		}, io.Discard, io.Discard)
	}()
	document := waitClientHelperOutput(t, output)
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) || errors.Is(err, ErrClientStopFailed) {
			t.Fatalf("forced cancellation error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stubborn client did not reach forced termination")
	}
	if err := syscall.Kill(document.PID, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("stubborn client PID %d remains after forced termination: %v", document.PID, err)
	}
}

func TestClientCancellationMarksCleanupFailure(t *testing.T) {
	cleanupErr := stopClientProcessWithin(&clientProcess{done: make(chan struct{})}, time.Millisecond, time.Millisecond)
	if cleanupErr == nil {
		t.Fatal("stuck process cleanup unexpectedly succeeded")
	}
	err := clientCancellationError(context.Canceled, cleanupErr)
	if !errors.Is(err, context.Canceled) || !errors.Is(err, ErrClientStopFailed) {
		t.Fatalf("marked cancellation error = %v", err)
	}
	bootstrapErr := clientStartFailure(context.Canceled, cleanupErr)
	if !errors.Is(bootstrapErr, context.Canceled) || !errors.Is(bootstrapErr, ErrClientStopFailed) {
		t.Fatalf("bootstrap cancellation error = %v", bootstrapErr)
	}
}

func TestRegisteredClientRejectsNonClientBeforeExecution(t *testing.T) {
	directory := privateRegistryDirectory(t)
	registry, err := NewProjectRegistry(directory, ReferenceCheckerFunc(func(context.Context, string) error { return nil }))
	if err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	manifest := validManifestValue(executable)
	manifest["entrypoint"] = map[string]any{"executable": executable, "arguments": []string{}}
	manifestPath := filepath.Join(testManagedBundleDirectory(directory, "fixture.echo", "1.0.0"), "manifest.json")
	if err := os.MkdirAll(filepath.Dir(manifestPath), 0o700); err != nil {
		t.Fatal(err)
	}
	writeManifest(t, manifestPath, marshalManifest(t, manifest))
	registered := selectTestBundle(t, registry, manifestPath)
	err = RunRegisteredClient(context.Background(), registry, registered.PluginID, ClientLaunchContext{
		ProjectID: clientLaunchTestProjectID, ProjectRoot: t.TempDir(),
		SocketPath: clientLaunchTestSocket(t),
	}, io.Discard, io.Discard)
	if !errors.Is(err, ErrRegisteredPluginNotClient) {
		t.Fatalf("non-client launch error = %v", err)
	}
}

func TestClientBootstrapEnvironmentPreservesDesktopButDropsAmbientTeamup(t *testing.T) {
	values := clientBootstrapEnvironment([]string{
		"HOME=/home/test", "PATH=/bin", "DISPLAY=:1", "WAYLAND_DISPLAY=wayland-1",
		"DBUS_SESSION_BUS_ADDRESS=unix:path=/tmp/bus", "TEAMUP_SECRET=hidden",
		ClientBootstrapFDEnvironment + "=99", "UNRELATED_SECRET=hidden",
	})
	joined := strings.Join(values, "\n")
	for _, expected := range []string{
		"HOME=/home/test", "PATH=/bin", "DISPLAY=:1", "WAYLAND_DISPLAY=wayland-1",
		"DBUS_SESSION_BUS_ADDRESS=unix:path=/tmp/bus", ClientBootstrapFDEnvironment + "=3",
	} {
		if !strings.Contains(joined, expected) {
			t.Fatalf("client environment omitted %q: %q", expected, values)
		}
	}
	for _, forbidden := range []string{"TEAMUP_SECRET", ClientBootstrapFDEnvironment + "=99", "UNRELATED_SECRET"} {
		if strings.Contains(joined, forbidden) {
			t.Fatalf("client environment retained %q: %q", forbidden, values)
		}
	}
}

type clientHelperOutput struct {
	Bootstrap     clientBootstrapDocument `json:"bootstrap"`
	BootstrapFD   string                  `json:"bootstrap_fd"`
	Environment   string                  `json:"environment"`
	PID           int                     `json:"pid"`
	UserArguments []string
}

func newClientLaunchFixture(t *testing.T, mode string) (*Registry, string, string) {
	t.Helper()
	directory := privateRegistryDirectory(t)
	output := filepath.Join(t.TempDir(), "client-output.json")
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	manifest := validManifestValue("plugin")
	manifest["plugin_id"] = "fixture.client"
	manifest["component_kind"] = "client"
	manifest["entrypoint"] = map[string]any{
		"executable": executable,
		"arguments":  []string{"-test.run=^TestRegisteredClientHelperProcess$", "--", output, mode},
	}
	manifest["operations"] = []any{}
	manifestPath := filepath.Join(testManagedBundleDirectory(directory, "fixture.client", "1.0.0"), "manifest.json")
	if err := os.MkdirAll(filepath.Dir(manifestPath), 0o700); err != nil {
		t.Fatal(err)
	}
	writeManifest(t, manifestPath, marshalManifest(t, manifest))
	registry, err := NewProjectRegistry(directory, ReferenceCheckerFunc(func(context.Context, string) error { return nil }))
	if err != nil {
		t.Fatal(err)
	}
	registration := selectTestBundle(t, registry, manifestPath)
	return registry, registration.PluginID, output
}

func waitClientHelperOutput(t *testing.T, path string) clientHelperOutput {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return readClientHelperOutput(t, path)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("client helper did not publish its bootstrap")
	return clientHelperOutput{}
}

func readClientHelperOutput(t *testing.T, path string) clientHelperOutput {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var output clientHelperOutput
	if err := json.Unmarshal(data, &output); err != nil {
		t.Fatalf("decode client helper output: %v; body=%q", err, data)
	}
	return output
}

func TestRegisteredClientHelperProcess(t *testing.T) {
	separator := -1
	for index, argument := range os.Args {
		if argument == "--" {
			separator = index
			break
		}
	}
	if separator < 0 || len(os.Args) < separator+3 {
		return
	}
	outputPath, mode := os.Args[separator+1], os.Args[separator+2]
	fd, err := strconv.Atoi(os.Getenv(ClientBootstrapFDEnvironment))
	if err != nil || fd != 3 {
		os.Exit(31)
	}
	bootstrapFile := os.NewFile(uintptr(fd), "client-bootstrap")
	if bootstrapFile == nil {
		os.Exit(32)
	}
	data, err := io.ReadAll(io.LimitReader(bootstrapFile, MaxBootstrapBytes+1))
	bootstrapFile.Close()
	if err != nil || len(data) > MaxBootstrapBytes {
		os.Exit(33)
	}
	var bootstrap clientBootstrapDocument
	if err := json.Unmarshal(data, &bootstrap); err != nil {
		os.Exit(34)
	}
	if mode == "ignore-term" {
		signal.Ignore(syscall.SIGTERM, syscall.SIGINT)
	}
	encoded, err := json.Marshal(clientHelperOutput{
		Bootstrap: bootstrap, BootstrapFD: os.Getenv(ClientBootstrapFDEnvironment),
		Environment: strings.Join(os.Environ(), "\n"), PID: os.Getpid(),
		UserArguments: os.Args[separator+3:],
	})
	if err != nil {
		os.Exit(35)
	}
	temporary := outputPath + ".tmp"
	if err := os.WriteFile(temporary, encoded, 0o600); err != nil {
		os.Exit(36)
	}
	if err := os.Rename(temporary, outputPath); err != nil {
		os.Exit(37)
	}
	if mode == "wait" {
		signals := make(chan os.Signal, 1)
		signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT)
		<-signals
	}
	if mode == "ignore-term" {
		// Keep a runtime timer pending so a pure-Go test binary does not report
		// a synthetic deadlock before the parent exercises SIGKILL escalation.
		for {
			time.Sleep(time.Hour)
		}
	}
	if mode != "exit" && mode != "wait" && mode != "ignore-term" {
		fmt.Fprintln(os.Stderr, "unsupported helper mode")
		os.Exit(38)
	}
}

func TestRegisteredClientReceivesUserArgumentsAfterManifestArguments(t *testing.T) {
	registry, pluginID, output := newClientLaunchFixture(t, "exit")
	var stdout, stderr strings.Builder
	err := RunRegisteredClient(context.Background(), registry, pluginID, ClientLaunchContext{
		ProjectID: clientLaunchTestProjectID, ProjectRoot: t.TempDir(),
		SocketPath: clientLaunchTestSocket(t), Arguments: []string{"--listen", "127.0.0.1:7326"},
	}, &stdout, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	if got := readClientHelperOutput(t, output).UserArguments; len(got) != 2 || got[0] != "--listen" || got[1] != "127.0.0.1:7326" {
		t.Fatalf("client user arguments = %q", got)
	}
}
