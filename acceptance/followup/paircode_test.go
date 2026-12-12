//go:build acceptance

package followup

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The real launcher
// talks to a real room; no page code runs. Only the 10-minute window is
// lowered: the test builds the launcher from a scratch copy of plugins/webui in
// which the one constant `pairingWindow` is 8 s, so product source is untouched.
// Browser 1 pairs late in the window (6 s of 8 s); the code issued at once after
// it must then live a full window: the view's remaining_ms is about window_ms
// and a second browser pairs with it after the first window has ended (9.5 s).
const paircodeTestWindow = 8 * time.Second

func TestNewCodeLivesFullWindowAfterLatePairing(t *testing.T) {
	f := newFixture(t)
	f.up()
	socket, projectID := f.socket(), f.projectID()
	if socket == "" {
		t.Fatal("fixture precondition: real room has no socket")
	}

	// Launcher with a lowered window, built from a scratch copy of the head under test.
	source := filepath.Join(f.repoRoot(), "plugins", "webui")
	copyDir := filepath.Join(f.root, "webui-src")
	if out, err := exec.Command("cp", "-r", source, copyDir).CombinedOutput(); err != nil {
		t.Fatalf("fixture precondition: copy launcher source: %v\n%s", err, out)
	}
	pairingFile := filepath.Join(copyDir, "pairing.go")
	raw, err := os.ReadFile(pairingFile)
	if err != nil {
		t.Fatal(err)
	}
	const original = "pairingWindow      = 10 * time.Minute"
	if !strings.Contains(string(raw), original) {
		t.Fatalf("fixture precondition: %q not found in pairing.go; the window constant moved", original)
	}
	lowered := strings.Replace(string(raw), original, "pairingWindow      = 8 * time.Second", 1)
	if err := os.WriteFile(pairingFile, []byte(lowered), 0o600); err != nil {
		t.Fatal(err)
	}
	webui := filepath.Join(f.root, "webui-lowered")
	build := exec.Command("go", "build", "-o", webui, "./cmd/teamup-webui")
	build.Dir = copyDir
	build.Env = append(os.Environ(), "GOWORK=off", "GOPROXY=off", "GOSUMDB=off", "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("fixture precondition: build lowered launcher: %v\n%s", err, out)
	}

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
	bootstrap, _ := json.Marshal(map[string]any{"protocol_version": 2, "project_id": projectID, "project_root": root,
		"socket_path": socket, "plugin_id": "teamup.webui", "config_path": data, "data_path": data})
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
	cmd.Env = append(cmd.Env, "TEAMUP_WEBUI_SETTINGS_SCHEMA="+filepath.Join(f.repoRoot(), "plugins", "webui", "schemas", "plugin.schema.json"), "TEAMUP_CLIENT_BOOTSTRAP_FD=3", "PATH="+bin+":"+os.Getenv("PATH"))
	cmd.ExtraFiles = []*os.File{input}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var log lockedLauncherLog
	cmd.Stdout, cmd.Stderr = &log, &log
	started := time.Now()
	if err := cmd.Start(); err != nil {
		input.Close()
		output.Close()
		t.Fatal(err)
	}
	_ = input.Close()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() {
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
		t.Logf("launcher PID %d exited; scratch evidence %s", cmd.Process.Pid, f.root)
	})
	if _, err := output.Write(bootstrap); err != nil {
		output.Close()
		t.Fatal(err)
	}
	_ = output.Close()
	f.waitFor(actionTimeout, func() bool { raw, err := os.ReadFile(launchFile); return err == nil && len(bytes.TrimSpace(raw)) > 0 }, "lowered launcher address")
	entry, _ := os.ReadFile(launchFile)
	base, err := url.Parse(strings.TrimSpace(string(entry)))
	if err != nil {
		t.Fatal(err)
	}
	origin := base.Scheme + "://" + base.Host
	code := pairingPattern.FindString(log.String())
	if code == "" {
		t.Fatal("fixture precondition: lowered launcher printed no pairing code")
	}

	newBrowser := func() func(method, path string, value any) apiResult {
		jar, _ := cookiejar.New(nil)
		client := &http.Client{Jar: jar, Timeout: actionTimeout}
		return func(method, path string, value any) apiResult {
			t.Helper()
			var body io.Reader
			if value != nil {
				encoded, _ := json.Marshal(value)
				body = bytes.NewReader(encoded)
			}
			request, err := http.NewRequest(method, base.ResolveReference(&url.URL{Path: path}).String(), body)
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Origin", origin)
			if value != nil {
				request.Header.Set("Content-Type", "application/json")
			}
			response, err := client.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			encoded, _ := io.ReadAll(response.Body)
			return apiResult{Status: response.StatusCode, Body: encoded}
		}
	}
	pair := func(call func(string, string, any) apiResult, code, name string) (apiResult, string) {
		paired := call("POST", "/pair", map[string]any{"code": code, "name": name})
		var parsed struct {
			Path string `json:"authenticated_path"`
		}
		_ = json.Unmarshal(paired.Body, &parsed)
		return paired, parsed.Path
	}
	type view struct {
		Code        *string   `json:"code"`
		ExpiresAt   time.Time `json:"expires_at"`
		WindowMS    int64     `json:"window_ms"`
		RemainingMS int64     `json:"remaining_ms"`
		Locked      bool      `json:"locked"`
	}

	// Browser 1 pairs late in the first window.
	time.Sleep(time.Until(started.Add(paircodeTestWindow * 3 / 4)))
	first := newBrowser()
	paired, path := pair(first, code, "Pairing browser 1")
	pairedAt := time.Since(started)
	if paired.Status != 200 || !strings.HasPrefix(path, "/c/") {
		t.Fatalf("fixture precondition: browser 1 pairs late in the window (at %s): %d %s", pairedAt, paired.Status, paired.Body)
	}
	if pairedAt >= paircodeTestWindow {
		t.Fatalf("fixture precondition: browser 1 paired at %s, after the %s window ended", pairedAt, paircodeTestWindow)
	}
	if activated := first("POST", path+"browser-session:activate", map[string]any{}); activated.Status != 200 {
		t.Fatalf("fixture precondition: activate browser 1: %d %s", activated.Status, activated.Body)
	}

	// The Access tab's countdown: the new code shows its full lifetime.
	read := first("GET", path+"pairing-code", nil)
	var shown view
	read.decode(t, &shown)
	t.Logf("browser 1 paired at %s; view after pairing: remaining_ms=%d window_ms=%d expires_at=%s code_present=%v",
		pairedAt.Round(time.Millisecond), shown.RemainingMS, shown.WindowMS, shown.ExpiresAt.Format(time.RFC3339Nano), shown.Code != nil)
	if shown.Code == nil {
		t.Fatalf("fixture precondition: view after pairing shows no code: %s", read.Body)
	}
	fresh := *shown.Code
	if want := shown.WindowMS - 1500; shown.RemainingMS < want {
		t.Errorf("the code issued after pairing must count down its full lifetime: remaining_ms=%d, want >= %d of window_ms=%d", shown.RemainingMS, want, shown.WindowMS)
	}

	// Browser 2 pairs with the new code after the first window has ended.
	time.Sleep(time.Until(started.Add(paircodeTestWindow + 1500*time.Millisecond)))
	second := newBrowser()
	secondPaired, _ := pair(second, fresh, "Pairing browser 2")
	t.Logf("browser 2 paired at %s with the new code: %d %s", time.Since(started).Round(time.Millisecond), secondPaired.Status, secondPaired.Body)
	if secondPaired.Status != 200 {
		t.Errorf("the new code must still work after the first window ended: got %d %s", secondPaired.Status, fmt.Sprint(string(secondPaired.Body)))
	}
}
