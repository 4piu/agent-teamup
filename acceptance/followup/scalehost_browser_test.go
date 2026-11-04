//go:build acceptance && p62a

package followup

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A-4 crosses the actual native app, host, authenticated route and shipping
// page. The browser uses a new context and is paired only to this scratch room.
func TestSCALEHOSTA4ActualCodexConversationAppearsInOpenDialog(t *testing.T) {
	r := newP62Room(t)
	f := r.f
	bundle := filepath.Join(f.root, "web-bundle")
	os.MkdirAll(bundle, 0700)
	f.goBuild("plugins/webui", filepath.Join(bundle, "teamup-webui"), "./cmd/teamup-webui")
	for _, name := range []string{"manifest.json", "THIRD_PARTY_NOTICES.txt"} {
		b, e := os.ReadFile(filepath.Join(f.repoRoot(), "plugins", "webui", name))
		if e != nil {
			t.Fatal(e)
		}
		if e = os.WriteFile(filepath.Join(bundle, name), b, 0600); e != nil {
			t.Fatal(e)
		}
	}
	if e := execIn(f, filepath.Join(f.root, "teamup-entry"), "install", bundle); e != nil {
		t.Fatal(e)
	}
	bin := filepath.Join(f.root, "browser-bin")
	os.MkdirAll(bin, 0700)
	launchFile := filepath.Join(f.root, "browser-url")
	if e := os.WriteFile(filepath.Join(bin, "xdg-open"), []byte("#!/bin/sh\nprintf '%s\\n' \"$1\" > '"+launchFile+"'\n"), 0700); e != nil {
		t.Fatal(e)
	}
	launcher := exec.Command(filepath.Join(f.root, "teamup-entry"), "webui")
	launcher.Dir = f.project
	launcher.Env = append(append([]string{}, f.env...), "PATH="+bin+":"+os.Getenv("PATH"))
	launcher.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var terminal lockedLauncherLog
	launcher.Stdout = &terminal
	launcher.Stderr = &terminal
	if e := launcher.Start(); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() {
		syscall.Kill(-launcher.Process.Pid, syscall.SIGTERM)
		launcher.Wait()
		os.WriteFile(filepath.Join(f.root, "browser-launcher-redacted.log"), []byte(pairingPattern.ReplaceAllString(terminal.String(), "[redacted]")), 0600)
	})
	f.waitFor(10*time.Second, func() bool {
		b, e := os.ReadFile(launchFile)
		return e == nil && len(b) > 0 && pairingPattern.MatchString(terminal.String())
	}, "owned Web UI launch and pairing code")
	url, _ := os.ReadFile(launchFile)
	ready := filepath.Join(f.root, "browser-ready")
	trigger := filepath.Join(f.root, "browser-trigger.json")
	request := filepath.Join(f.root, "browser-request.json")
	raw, _ := json.Marshal(map[string]string{"url": strings.TrimSpace(string(url)), "ready": ready, "trigger": trigger})
	os.WriteFile(request, raw, 0600)
	script := filepath.Join(f.repoRoot(), "acceptance", "followup", "scalehost-browser.mjs")
	node := exec.Command("node", script, request)
	node.Dir = f.project
	node.Env = append(append([]string{}, f.env...), "SCALE_PLAYWRIGHT="+filepath.Join(f.repoRoot(), "plugins", "webui", "node_modules", "playwright", "index.mjs"), "SCALE_CODE="+pairingPattern.FindString(terminal.String()))
	browserHome, _ := os.UserHomeDir()
	browserCache := os.Getenv("PLAYWRIGHT_BROWSERS_PATH")
	if browserCache == "" {
		browserCache = filepath.Join(browserHome, ".cache", "ms-playwright")
	}
	node.Env = append(node.Env, "PLAYWRIGHT_BROWSERS_PATH="+browserCache)
	node.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var out lockedLauncherLog
	node.Stdout = &out
	node.Stderr = &out
	if e := node.Start(); e != nil {
		t.Fatal(e)
	}
	done := make(chan error, 1)
	go func() { done <- node.Wait() }()
	t.Cleanup(func() {
		if node.ProcessState == nil {
			syscall.Kill(-node.Process.Pid, syscall.SIGKILL)
		}
		os.WriteFile(filepath.Join(f.root, "browser-result.log"), []byte(pairingPattern.ReplaceAllString(out.String(), "[redacted]")), 0600)
	})
	f.waitFor(30*time.Second, func() bool { _, e := os.Stat(ready); return e == nil }, "scratch browser paired and ready")
	// Ensure the original capability list was already published before creation.
	f.waitFor(60*time.Second, func() bool {
		res := f.do(http.MethodGet, "/v1/hosts", r.owner, nil)
		return res.Status == 200 && strings.Contains(string(res.Body), "codex-app-server")
	}, "Codex host before native creation")
	native := r.native(r.f.project)
	var created struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	result := native.call("thread/start", map[string]any{"cwd": r.f.project, "approvalPolicy": "never", "sandbox": "read-only"})
	if e := json.Unmarshal([]byte(result), &created); e != nil || created.Thread.ID == "" {
		t.Fatalf("fixture create native conversation: %s", result)
	}
	r.threads[created.Thread.ID] = true
	result = native.call("turn/start", map[string]any{"threadId": created.Thread.ID, "input": []map[string]any{{"type": "text", "text": "Reply OK."}}})
	if strings.HasPrefix(result, "error:") {
		t.Fatalf("fixture persist created native conversation: %s", result)
	}
	native.waitMethod("turn/completed", 120*time.Second)
	at := time.Now()
	time.Sleep(5 * time.Second)
	raw, _ = json.Marshal(map[string]any{"thread": created.Thread.ID, "created_at_ms": at.UnixMilli()})
	if e := os.WriteFile(trigger, raw, 0600); e != nil {
		t.Fatal(e)
	}
	select {
	case e := <-done:
		os.WriteFile(filepath.Join(f.root, "browser-result.log"), []byte(out.String()), 0600)
		if e != nil {
			t.Fatalf("A-4 browser: %v\n%s", e, out.String())
		}
		t.Log(out.String())
	case <-time.After(35 * time.Second):
		t.Fatalf("A-4 observer exceeded 20s oracle + setup/exit margin: %s", out.String())
	}
}
