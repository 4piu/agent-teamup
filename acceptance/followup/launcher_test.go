//go:build acceptance

package followup

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const launcherMinimumLinkerSymbol = "github.com/4piu/agent-teamup/plugins/webui.minRoomProtocol"

// The real launcher talks directly to the room.
// FU_WEBUI_BINARY is built from the product source with the launcher's own
// -X github.com/4piu/agent-teamup/plugins/webui.minRoomProtocol=2.
// Supplying inputs externally keeps this test from building a different head.
func TestLauncherRefusesOlderRoomWithoutRetry(t *testing.T) {
	t.Logf("launcher test-build override: -X %s=2", launcherMinimumLinkerSymbol)
	webui := os.Getenv("FU_WEBUI_BINARY")
	want := os.Getenv("FU_WEBUI_EXPECTED_SHA256")
	if !filepath.IsAbs(webui) || want == "" {
		t.Fatal("fixture precondition: FU_WEBUI_BINARY and FU_WEBUI_EXPECTED_SHA256 must pin the minimum-2 launcher")
	}
	rawBinary, err := os.ReadFile(webui)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(rawBinary)
	if hex.EncodeToString(sum[:]) != want {
		t.Fatal("fixture precondition: launcher hash differs from the authorized artifact")
	}
	f := newFixture(t)
	f.up()
	realSocket := f.socket()
	if realSocket == "" {
		t.Fatal("fixture precondition: real room has no socket")
	}
	projectID := f.projectID()
	first := "0"
	if projectID[4] == '0' {
		first = "1"
	}
	proxyID := "prj_" + first + projectID[5:]
	endpoint := fmt.Sprintf("@teamup-v1-u%d-%s", os.Geteuid(), proxyID)
	listener, err := net.Listen("unix", endpoint)
	if err != nil {
		t.Fatal(err)
	}
	transport := f.transport(realSocket)
	upstream := &http.Client{Transport: transport, Timeout: actionTimeout}
	var mu sync.Mutex
	var issued string
	var calls []map[string]any
	bootstraps, closes := 0, 0
	proxy := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		request, err := http.NewRequestWithContext(r.Context(), r.Method, "http://room"+r.URL.RequestURI(), r.Body)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		request.Header = r.Header.Clone()
		response, err := upstream.Do(request)
		if err != nil {
			http.Error(w, err.Error(), 502)
			return
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil {
			http.Error(w, err.Error(), 502)
			return
		}
		mu.Lock()
		if r.Method == "POST" && r.URL.Path == "/v1/sessions/operator" {
			bootstraps++
			var document struct {
				Handle string `json:"session_handle"`
			}
			_ = json.Unmarshal(body, &document)
			if document.Handle != "" {
				issued = document.Handle
			}
		}
		if r.Method == "DELETE" && r.URL.Path == "/v1/session" && r.Header.Get("Authorization") == "TeamupSession "+issued && issued != "" && response.StatusCode == 204 {
			closes++
		}
		calls = append(calls, map[string]any{"utc": time.Now().UTC().Format(time.RFC3339Nano), "method": r.Method, "path": r.URL.RequestURI(), "status": response.StatusCode})
		mu.Unlock()
		for key, values := range response.Header {
			w.Header()[key] = values
		}
		w.WriteHeader(response.StatusCode)
		_, _ = w.Write(body)
	})}
	go func() { _ = proxy.Serve(listener) }()
	t.Cleanup(func() { _ = proxy.Close(); _ = listener.Close(); transport.CloseIdleConnections() })

	root := filepath.Join(f.root, "launcher-project")
	data := filepath.Join(root, ".teamup", "data", "plugins", "teamup.webui")
	bin := filepath.Join(f.root, "launcher-bin")
	for _, path := range []string{data, bin} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	launchFile := filepath.Join(f.root, "launcher-url")
	opener := "#!/bin/sh\nprintf '%s\\n' \"$1\" > '" + strings.ReplaceAll(launchFile, "'", "'\\''") + "'\n"
	if err := os.WriteFile(filepath.Join(bin, "xdg-open"), []byte(opener), 0o700); err != nil {
		t.Fatal(err)
	}
	input, output, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	bootstrap, _ := json.Marshal(map[string]any{"protocol_version": 2, "project_id": proxyID, "project_root": root,
		"socket_path": endpoint, "plugin_id": "teamup.webui", "config_path": data, "data_path": data})
	cmd := exec.Command(webui, "--listen", "127.0.0.1:0")
	cmd.Dir = root
	// The launcher reads the project's saved settings and checks them against the
	// installed schema, as the manager launches it.
	if err := os.MkdirAll(filepath.Join(root, ".teamup", "config"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".teamup", "config", "plugin.webui.json"), []byte(`{"listen_host":"127.0.0.1","port":0,"public_url":""}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, value := range f.env {
		if !strings.HasPrefix(value, "TEAMUP_") {
			cmd.Env = append(cmd.Env, value)
		}
	}
	cmd.Env = append(cmd.Env, "TEAMUP_WEBUI_SETTINGS_SCHEMA="+filepath.Join(f.repoRoot(), "plugins", "webui", "schemas", "plugin.schema.json"), "TEAMUP_CLIENT_BOOTSTRAP_FD=3", "PATH="+bin+":"+os.Getenv("PATH"),
		"CODEX_HOME="+filepath.Join(f.root, "codex"), "COPILOT_HOME="+filepath.Join(f.root, "copilot"), "CLAUDE_CONFIG_DIR="+filepath.Join(f.root, "claude"))
	cmd.ExtraFiles = []*os.File{input}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var log lockedLauncherLog
	cmd.Stdout, cmd.Stderr = &log, &log
	if err := cmd.Start(); err != nil {
		input.Close()
		output.Close()
		t.Fatal(err)
	}
	_ = input.Close()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() {
		mu.Lock()
		encoded, _ := json.MarshalIndent(map[string]any{"bootstraps": bootstraps, "closed_exact_handle": closes, "calls": calls}, "", "  ")
		mu.Unlock()
		t.Logf("launcher-core evidence: %s", encoded)
		select {
		case <-done:
		default:
			_ = cmd.Process.Signal(syscall.SIGTERM)
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				_ = cmd.Process.Kill()
				<-done
			}
		}
		_ = os.WriteFile(filepath.Join(f.root, "launcher-redacted.log"), []byte(pairingPattern.ReplaceAllString(log.String(), "[pairing-code-redacted]")), 0o600)
		t.Logf("launcher PID %d exited; private scratch evidence %s", cmd.Process.Pid, f.root)
	})
	if _, err := output.Write(bootstrap); err != nil {
		output.Close()
		t.Fatal(err)
	}
	_ = output.Close()
	f.waitFor(actionTimeout, func() bool { raw, err := os.ReadFile(launchFile); return err == nil && len(bytes.TrimSpace(raw)) > 0 }, "real launcher address")
	entry, _ := os.ReadFile(launchFile)
	base, err := url.Parse(strings.TrimSpace(string(entry)))
	if err != nil {
		t.Fatal(err)
	}
	code := pairingPattern.FindString(log.String())
	if code == "" {
		t.Fatal("fixture precondition: owned launcher printed no pairing code")
	}
	jar, _ := cookiejar.New(nil)
	browser := &http.Client{Jar: jar, Timeout: actionTimeout}
	origin := base.Scheme + "://" + base.Host
	call := func(method, path string, value any) apiResult {
		t.Helper()
		var body io.Reader
		if value != nil {
			raw, _ := json.Marshal(value)
			body = bytes.NewReader(raw)
		}
		target, err := url.Parse(path)
		if err != nil {
			t.Fatal(err)
		}
		request, err := http.NewRequest(method, base.ResolveReference(target).String(), body)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Origin", origin)
		if value != nil {
			request.Header.Set("Content-Type", "application/json")
		}
		response, err := browser.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		raw, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		return apiResult{Status: response.StatusCode, Body: raw}
	}
	paired := call("POST", "/pair", map[string]any{"code": code, "name": "Launcher pairing probe"})
	if paired.Status != 200 {
		t.Fatalf("fixture precondition: pair real launcher: %d %s", paired.Status, paired.Body)
	}
	var pairing struct {
		Path string `json:"authenticated_path"`
	}
	paired.decode(t, &pairing)
	if !strings.HasPrefix(pairing.Path, "/c/") {
		t.Fatalf("fixture precondition: authenticated path missing: %s", paired.Body)
	}
	activated := call("POST", pairing.Path+"browser-session:activate", map[string]any{})
	if activated.Status != 200 {
		t.Fatalf("fixture precondition: activate real launcher: %d %s", activated.Status, activated.Body)
	}
	check := func() {
		t.Helper()
		// A page request names its tab and load; without them the launcher refuses before the room is asked.
		result := call("GET", pairing.Path+"api/v1/snapshot?tab=0123456789abcdef0123456789abcdef&load=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", nil)
		if result.Status != 409 || result.errorCode() != "room_too_old" || result.errorMessage() != newerRoomSentence {
			t.Fatalf("launcher must answer 409 room_too_old with %q; got %d %s", newerRoomSentence, result.Status, result.Body)
		}
	}
	started := time.Now()
	check() // preserve first baseline failure; do not spend 60 s after it.
	f.waitFor(actionTimeout, func() bool { mu.Lock(); defer mu.Unlock(); return closes == 1 && issued != "" }, "launcher closes the exact session it opened")
	mu.Lock()
	handle := issued
	mu.Unlock()
	closed := f.do("POST", "/v1/session:heartbeat", handle, nil)
	if closed.Status != 401 {
		t.Fatalf("closed launcher handle must be unknown (401), got %d %s", closed.Status, closed.Body)
	}
	for time.Since(started) < 60*time.Second {
		remaining := time.Until(started.Add(60 * time.Second))
		if remaining > 5*time.Second {
			remaining = 5 * time.Second
		}
		<-time.After(remaining)
		check()
		mu.Lock()
		count := bootstraps
		mu.Unlock()
		if count != 1 {
			t.Fatalf("launcher bootstrapped %d times inside the 60 s refusal window; want exactly one", count)
		}
	}
	t.Logf("launcher refusal: real 409 room_too_old, exact session closed/401, no second bootstrap over %s", time.Since(started))
}

var pairingPattern = regexp.MustCompile(`\b[0-9A-HJKMNP-TV-Z]{4}-[0-9A-HJKMNP-TV-Z]{4}\b`)

type lockedLauncherLog struct {
	sync.Mutex
	bytes.Buffer
}

func (l *lockedLauncherLog) Write(p []byte) (int, error) {
	l.Lock()
	defer l.Unlock()
	return l.Buffer.Write(p)
}
func (l *lockedLauncherLog) String() string { l.Lock(); defer l.Unlock(); return l.Buffer.String() }
