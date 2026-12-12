//go:build linux && acceptance

package conformance

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func freeLocalPort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// requireWebStopped fails unless `web status` succeeds and reports a stopped server.
func requireWebStopped(t *testing.T, run func(...string) ([]byte, error)) {
	t.Helper()
	out, err := run("web", "status", "--json")
	if err != nil {
		t.Fatalf("web status --json: %v\n%s", err, out)
	}
	var status struct {
		State string `json:"state"`
	}
	if err := json.Unmarshal(out, &status); err != nil || status.State != "stopped" {
		t.Fatalf("a refused start must leave the web page server stopped: %v, state %q\n%s", err, status.State, out)
	}
}

// webListen returns the address the running web page server is bound to.
func webListen(t *testing.T, run func(...string) ([]byte, error)) string {
	t.Helper()
	out, err := run("web", "status", "--json")
	if err != nil {
		t.Fatalf("web status --json: %v\n%s", err, out)
	}
	var status struct {
		State  string `json:"state"`
		Listen string `json:"listen"`
	}
	if err := json.Unmarshal(out, &status); err != nil || status.State != "running" {
		t.Fatalf("web status --json: %v, state %q\n%s", err, status.State, out)
	}
	return status.Listen
}

// TestPlainWebStartUsesSavedListener starts the web page server with no flags
// after its listener was saved in the plugin's settings file. The room has not
// reloaded the file, whether the plugin was installed before or after the room
// started.
func TestPlainWebStartUsesSavedListener(t *testing.T) {
	for _, tc := range []struct {
		name         string
		installFirst bool
	}{
		{"plugin installed before the room started", true},
		{"plugin installed after the room started", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newConformanceHarness(t)
			web := buildTerminalMenuBundle(t, h.root, "webui", []string{"plugin.schema.json"})
			project := h.project(t, "plain")
			run := webProjectCommand(h, project, 30*time.Second)
			t.Cleanup(func() { _, _ = run("web", "stop") })
			if tc.installFirst {
				h.installBundle(t, project, web)
			}
			menuCommand(t, run, "config", "set", "on_demand", "true")
			menuCommand(t, run, "start")
			if !tc.installFirst {
				h.installBundle(t, project, web)
			}
			file := filepath.Join(project, ".teamup", "config", "plugin.webui.json")
			save := func(port int) {
				t.Helper()
				body := fmt.Sprintf("{\"listen_host\":\"0.0.0.0\",\"port\":%d}\n", port)
				if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			first := freeLocalPort(t)
			save(first)
			menuCommand(t, run, "web", "start")
			if got, want := webListen(t, run), fmt.Sprintf("0.0.0.0:%d", first); got != want {
				t.Fatalf("plain web start after a hand edit listens on %s, want %s", got, want)
			}

			// A later hand edit while the room keeps running is used at the next start.
			menuCommand(t, run, "web", "stop")
			second := freeLocalPort(t)
			save(second)
			menuCommand(t, run, "web", "start")
			if got, want := webListen(t, run), fmt.Sprintf("0.0.0.0:%d", second); got != want {
				t.Fatalf("plain web start after a second hand edit listens on %s, want %s", got, want)
			}

			// A broken file is a start error and binds nothing.
			menuCommand(t, run, "web", "stop")
			if err := os.WriteFile(file, []byte("{\"listen_host\":\"0.0.0.0\",\"port\":\"not a port\"}\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			out, err := run("web", "start")
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 1 {
				t.Fatalf("web start with a broken settings file: exit %v, output %q, want exit 1", err, out)
			}
			if !strings.HasPrefix(string(out), "Couldn't read the web page settings: ") || !strings.Contains(string(out), "plugin.webui.json") {
				t.Fatalf("web start with a broken settings file printed %q", out)
			}
			requireWebStopped(t, run)
		})
	}
}

// TestPlainWebStartRefusesWhatTheInstalledSchemaRefuses installs a Web UI
// bundle whose own schema allows a lower port than the packaged one. The saved
// port is above it, so `config show` and a plain `web start` must refuse the
// same file for the same reason; a start with both overrides doesn't read it.
func TestPlainWebStartRefusesWhatTheInstalledSchemaRefuses(t *testing.T) {
	h := newConformanceHarness(t)
	web := buildTerminalMenuBundle(t, h.root, "webui", []string{"plugin.schema.json"})
	schemaPath := filepath.Join(filepath.Dir(web), "schemas", "plugin.schema.json")
	schema, err := os.ReadFile(schemaPath)
	if err != nil {
		t.Fatal(err)
	}
	strict := strings.Replace(string(schema), `"maximum": 65535`, `"maximum": 1024`, 1)
	if strict == string(schema) {
		t.Fatal("the packaged Web UI schema has no port maximum to lower")
	}
	if err := os.WriteFile(schemaPath, []byte(strict), 0o600); err != nil {
		t.Fatal(err)
	}
	project := h.project(t, "strict")
	run := webProjectCommand(h, project, 30*time.Second)
	t.Cleanup(func() { _, _ = run("web", "stop") })
	h.installBundle(t, project, web)
	menuCommand(t, run, "config", "set", "on_demand", "true")
	menuCommand(t, run, "start")

	port := freeLocalPort(t)
	if port <= 1024 {
		t.Skipf("free port %d is not above the schema's maximum", port)
	}
	file := filepath.Join(project, ".teamup", "config", "plugin.webui.json")
	if err := os.WriteFile(file, []byte(fmt.Sprintf("{\"listen_host\":\"127.0.0.1\",\"port\":%d}\n", port)), 0o600); err != nil {
		t.Fatal(err)
	}
	reason := fmt.Sprintf("/port: maximum: got %s, want 1,024", groupThousands(port))

	var exit *exec.ExitError
	out, err := run("web", "start")
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(string(out), "Couldn't read the web page settings: ") || !strings.Contains(string(out), reason) {
		t.Fatalf("plain web start with a port above the installed schema's maximum: exit %v, output %q, want exit 1 naming %q", err, out, reason)
	}
	requireWebStopped(t, run)
	// A stopped room's `config show` checks the files the same way.
	menuCommand(t, run, "stop")
	shown, err := run("config", "show")
	if err != nil {
		t.Fatalf("config show on a stopped room: %v\n%s", err, shown)
	}
	named := false
	for _, line := range strings.Split(string(shown), "\n") {
		if strings.Contains(line, "plugin.webui.json") && strings.Contains(line, reason) {
			named = true
		}
	}
	if !named {
		t.Fatalf("config show does not name plugin.webui.json with the same reason %q:\n%s", reason, shown)
	}
	address := fmt.Sprintf("127.0.0.1:%d", port)
	menuCommand(t, run, "web", "start", "--listen", address, "--public-url", "http://"+address+"/")
	if got := webListen(t, run); got != address {
		t.Fatalf("a start with both overrides listens on %s, want %s", got, address)
	}
}

func groupThousands(n int) string {
	digits := fmt.Sprint(n)
	var out []byte
	for i, c := range []byte(digits) {
		if i > 0 && (len(digits)-i)%3 == 0 {
			out = append(out, ',')
		}
		out = append(out, c)
	}
	return string(out)
}
