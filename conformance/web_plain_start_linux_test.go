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
			if status, _ := run("web", "status"); strings.Contains(string(status), "running") && !strings.Contains(string(status), "not running") {
				t.Fatalf("web start refused but a server runs:\n%s", status)
			}
		})
	}
}
