//go:build linux

package conformance

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestR7BExternalSelectedClientLaunch(t *testing.T) {
	harness := newConformanceHarness(t)
	harness.env = append(harness.env, "TEAMUP_AMBIENT_CLIENT_SECRET=must-not-pass")
	clientDirectory := filepath.Join(harness.root, "fixture-client")
	if err := os.Mkdir(clientDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	clientExecutable := filepath.Join(clientDirectory, "teamup-fixture-client")
	buildBinary(t, "fixture-client", clientExecutable, ".")
	manifestData, err := os.ReadFile(filepath.Join("fixture-client", "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest map[string]any
	if err := json.Unmarshal(manifestData, &manifest); err != nil {
		t.Fatal(err)
	}
	firstOutput := filepath.Join(harness.root, "client-first.json")
	entrypoint := manifest["entrypoint"].(map[string]any)
	entrypoint["arguments"] = []any{firstOutput, "exit"}
	manifestPath := filepath.Join(clientDirectory, "manifest.json")
	writeExternalJSON(t, manifestPath, manifest)
	project := harness.project(t, "client-project")
	harness.installBundle(t, project, manifestPath)

	if output, err := harness.runResult(project, "plugin", "enable", "teamup.webui", "--json"); err == nil ||
		!bytes.Contains(output, []byte(`"code":"invalid_request"`)) {
		t.Fatalf("client project enablement output=%s err=%v", output, err)
	}
	aliasOutput := harness.run(t, project, "webui")
	if !bytes.Contains(aliasOutput, []byte("Client teamup.webui exited.")) {
		t.Fatalf("webui alias output = %q", aliasOutput)
	}
	first := readExternalClientOutput(t, firstOutput)
	assertExternalClientBootstrap(t, first, project, "teamup.webui")
	if strings.Contains(first.Environment, "TEAMUP_AMBIENT_CLIENT_SECRET") ||
		strings.Contains(string(first.Bootstrap), "session_handle") ||
		strings.Contains(string(first.Bootstrap), "service_id") {
		t.Fatalf("client launch leaked authority: bootstrap=%s environment=%q", first.Bootstrap, first.Environment)
	}
	for _, operation := range []string{"stop", "restart"} {
		if output, err := harness.runResult(project, "plugin", operation, "teamup.webui", "--json"); err == nil ||
			!bytes.Contains(output, []byte(`"code":"unsupported_operation"`)) {
			t.Fatalf("client %s output=%s err=%v", operation, output, err)
		}
	}

	secondOutput := filepath.Join(harness.root, "client-second.json")
	mutateExternalManifest(t, manifestPath, func(document map[string]any) {
		entrypoint := document["entrypoint"].(map[string]any)
		entrypoint["arguments"] = []any{secondOutput, "wait"}
	})
	if output, err := harness.runResult(project, "plugin", "run", "teamup.webui", "--json"); err != nil ||
		!bytes.Contains(output, []byte(`"outcome":"succeeded"`)) {
		t.Fatalf("installed client was affected by source changes: output=%s err=%v", output, err)
	}
	if _, err := os.Stat(secondOutput); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("source change affected installed client output: %v", err)
	}
	harness.installBundle(t, project, manifestPath)
	run := exec.Command(harness.executableFor(project), "plugin", "run", "teamup.webui", "--json")
	run.Dir, run.Env = project, harness.env
	var runOutput bytes.Buffer
	run.Stdout, run.Stderr = &runOutput, &runOutput
	if err := run.Start(); err != nil {
		t.Fatal(err)
	}
	waited := false
	t.Cleanup(func() {
		if !waited && run.Process != nil {
			_ = run.Process.Kill()
		}
	})
	second := waitExternalClientOutput(t, secondOutput)
	assertExternalClientBootstrap(t, second, project, "teamup.webui")
	if err := run.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- run.Wait() }()
	select {
	case err := <-done:
		waited = true
		if err != nil {
			t.Fatalf("cancel foreground client: %v\n%s", err, runOutput.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("foreground client did not stop: %s", runOutput.String())
	}
	if err := syscall.Kill(second.PID, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("client PID %d remains after foreground cancellation: %v", second.PID, err)
	}

	status := decodeObject(t, harness.run(t, project, "plugin", "status", "teamup.webui", "--json"))
	plugin, _ := status["plugin"].(map[string]any)
	if plugin["component_kind"] != "client" || plugin["enabled"] != false || plugin["state"] != "registered" {
		t.Fatalf("registered client acquired project enablement: %#v", status)
	}

	disabledProject := harness.project(t, "client-on-demand-disabled")
	harness.run(t, disabledProject, "server", "on-demand", "off")
	disabledOutput := filepath.Join(harness.root, "client-disabled.json")
	mutateExternalManifest(t, manifestPath, func(document map[string]any) {
		entrypoint := document["entrypoint"].(map[string]any)
		entrypoint["arguments"] = []any{disabledOutput, "exit"}
	})
	if listed := harness.run(t, disabledProject, "plugin", "list", "--json"); !bytes.Contains(listed, []byte(`"plugins":[]`)) {
		t.Fatalf("unselected client was visible in another project: %s", listed)
	}
	harness.installBundle(t, disabledProject, manifestPath)
	if output, err := harness.runResult(disabledProject, "plugin", "run", "teamup.webui", "--json"); err == nil ||
		!bytes.Contains(output, []byte(`"code":"server_unavailable"`)) {
		t.Fatalf("on-demand-disabled client output=%s err=%v", output, err)
	}
	if _, err := os.Stat(disabledOutput); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("on-demand-disabled launch executed client: %v", err)
	}
}

type externalClientOutput struct {
	Bootstrap   json.RawMessage `json:"bootstrap"`
	BootstrapFD string          `json:"bootstrap_fd"`
	Environment string          `json:"environment"`
	PID         int             `json:"pid"`
}

func assertExternalClientBootstrap(t *testing.T, output externalClientOutput, project, pluginID string) {
	t.Helper()
	var bootstrap struct {
		ProtocolVersion int    `json:"protocol_version"`
		ProjectID       string `json:"project_id"`
		ProjectRoot     string `json:"project_root"`
		SocketPath      string `json:"socket_path"`
		PluginID        string `json:"plugin_id"`
		ConfigPath      string `json:"config_path"`
	}
	if err := json.Unmarshal(output.Bootstrap, &bootstrap); err != nil {
		t.Fatal(err)
	}
	if bootstrap.ProtocolVersion != 2 || bootstrap.ProjectID == "" || bootstrap.ProjectRoot != project ||
		bootstrap.SocketPath != "@teamup-v1-u"+strconv.Itoa(os.Geteuid())+"-"+bootstrap.ProjectID ||
		bootstrap.PluginID != pluginID || bootstrap.ConfigPath != filepath.Join(project, ".teamup", "plugin-config", pluginID, "active") ||
		output.BootstrapFD != "3" || output.PID <= 1 {
		t.Fatalf("client output=%#v bootstrap=%#v", output, bootstrap)
	}
}

func waitExternalClientOutput(t *testing.T, path string) externalClientOutput {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return readExternalClientOutput(t, path)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("client fixture did not publish %s", path)
	return externalClientOutput{}
}

func readExternalClientOutput(t *testing.T, path string) externalClientOutput {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var output externalClientOutput
	if err := json.Unmarshal(data, &output); err != nil {
		t.Fatalf("decode client output: %v; body=%q", err, data)
	}
	return output
}

func writeExternalJSON(t *testing.T, path string, document any) {
	t.Helper()
	data, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}
