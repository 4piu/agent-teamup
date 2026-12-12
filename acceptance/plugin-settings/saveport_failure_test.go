//go:build acceptance

package pluginsettings

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

type lockedLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// the room refuses the port write (a proxy answers 500 for that one
// request). The real launcher talks to the real room through the proxy; every
// other request is passed through unchanged. The page serves, the stated line
// prints, and the file keeps port 0.
func TestRefusedPortWriteKeepsServing(t *testing.T) {
	s := newSandbox(t)
	s.installPlugins("session-manager", "webui")
	s.must("start")
	var status struct {
		ProjectID  string `json:"project_id"`
		SocketPath string `json:"socket_path"`
	}
	if err := json.Unmarshal([]byte(s.must("status", "--json")), &status); err != nil || status.SocketPath == "" || status.ProjectID == "" {
		t.Fatalf("fixture precondition: room has no socket: %v", err)
	}
	// The proxy listens where the launcher is told the room is: an abstract
	// endpoint named for a different project id, as the launcher test does.
	first := "0"
	if status.ProjectID[4] == '0' {
		first = "1"
	}
	proxyID := "prj_" + first + status.ProjectID[5:]
	endpoint := fmt.Sprintf("@teamup-v1-u%d-%s", os.Geteuid(), proxyID)
	listener, err := net.Listen("unix", endpoint)
	if err != nil {
		t.Fatal(err)
	}
	upstream := &http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", status.SocketPath)
	}}}
	var mu sync.Mutex
	var refusedBodies []string
	proxy := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Method == http.MethodPut && r.URL.Path == "/v1/config/plugins/teamup.webui" {
			mu.Lock()
			refusedBodies = append(refusedBodies, string(body))
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":{"code":"internal","message":"injected refusal"}}`))
			return
		}
		request, err := http.NewRequestWithContext(r.Context(), r.Method, "http://room"+r.URL.RequestURI(), bytes.NewReader(body))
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
		for k, v := range response.Header {
			w.Header()[k] = v
		}
		w.WriteHeader(response.StatusCode)
		_, _ = io.Copy(w, response.Body)
	})}
	go func() { _ = proxy.Serve(listener) }()
	t.Cleanup(func() { _ = proxy.Close(); _ = listener.Close() })

	// A browser-opener stub records the address the launcher opens.
	bin := filepath.Join(s.root, "ob")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	launchFile := filepath.Join(s.root, "opened-url")
	stub := "#!/bin/sh\nprintf '%s\\n' \"$1\" > '" + launchFile + "'\n"
	if err := os.WriteFile(filepath.Join(bin, "xdg-open"), []byte(stub), 0o700); err != nil {
		t.Fatal(err)
	}
	data := filepath.Join(s.project, ".teamup", "data", "plugins", "teamup.webui")
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	bootstrap, _ := json.Marshal(map[string]any{"protocol_version": 2, "project_id": proxyID, "project_root": s.project,
		"socket_path": endpoint, "plugin_id": "teamup.webui", "config_path": data, "data_path": data})
	input, output, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	schema, err := filepath.Abs(filepath.Join("..", "..", "plugins", "webui", "schemas", "plugin.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	// The launcher reads the project's saved settings and checks them against the
	// installed schema, as the manager launches it.
	if err := os.MkdirAll(filepath.Join(s.project, ".teamup", "config"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.project, ".teamup", "config", "plugin.webui.json"), []byte(`{"listen_host":"127.0.0.1","port":0,"public_url":""}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(pluginPrograms["webui"])
	cmd.Dir = s.project
	cmd.Env = append(append([]string{}, s.env...), "TEAMUP_WEBUI_SETTINGS_SCHEMA="+schema, "TEAMUP_CLIENT_BOOTSTRAP_FD=3", "PATH="+bin+":"+os.Getenv("PATH"))
	cmd.ExtraFiles = []*os.File{input}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var log, stderrLog lockedLog
	cmd.Stdout, cmd.Stderr = &log, io.MultiWriter(&log, &stderrLog)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_ = input.Close()
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	t.Cleanup(func() {
		select {
		case <-done:
		default:
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
				<-done
			}
		}
		t.Logf("launcher output:\n%s", regexp.MustCompile(`[A-Z0-9]{4}-[A-Z0-9]{4}`).ReplaceAllString(log.String(), "[code]"))
	})
	if _, err := output.Write(bootstrap); err != nil {
		t.Fatal(err)
	}
	_ = output.Close()

	var opened string
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if raw, err := os.ReadFile(launchFile); err == nil && len(bytes.TrimSpace(raw)) > 0 {
			opened = strings.TrimSpace(string(raw))
			break
		}
		select {
		case <-done:
			t.Fatalf("launcher exited before serving:\n%s", log.String())
		case <-time.After(100 * time.Millisecond):
		}
	}
	if opened == "" {
		t.Fatalf("launcher opened no address:\n%s", log.String())
	}
	m := regexp.MustCompile(`^http://[^:/]+:(\d+)/`).FindStringSubmatch(opened)
	if m == nil {
		t.Fatalf("unexpected opened address %q", opened)
	}
	bound, _ := strconv.Atoi(m[1])
	if code, body := httpGet(t, "http://127.0.0.1:"+m[1]+"/"); code != 200 {
		t.Fatalf("the page does not serve after the refusal: %d\n%.200s", code, body)
	}
	line := regexp.MustCompile(fmt.Sprintf(`Couldn't save port %d in plugin\.webui\.json: .+\. The next start picks a free port again\.`, bound))
	deadline = time.Now().Add(10 * time.Second)
	for !line.MatchString(stderrLog.String()) && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
	}
	if !line.MatchString(stderrLog.String()) {
		t.Fatalf("launcher printed no `Couldn't save port %d in plugin.webui.json: <reason>. The next start picks a free port again.` on stderr:\nstderr:\n%s\nstdout and stderr:\n%s", bound, stderrLog.String(), log.String())
	}
	mu.Lock()
	seen := append([]string(nil), refusedBodies...)
	mu.Unlock()
	if len(seen) == 0 {
		t.Fatal("the launcher never asked the room to save the port, so the fault was not exercised")
	}
	if !strings.Contains(seen[0], fmt.Sprintf(`"port":%d`, bound)) {
		t.Fatalf("port write body %s does not carry port %d", seen[0], bound)
	}
	if got := portOf(t, s.fileJSON("plugin.webui.json")); got != 0 {
		t.Fatalf("file keeps port %d, want 0", got)
	}
}
