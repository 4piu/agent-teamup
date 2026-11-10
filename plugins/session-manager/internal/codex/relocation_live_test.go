//go:build linux

package codex

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// Diagnostic only: inspect the native app-server fields without Teamup's
// version/response gates. One cheapest-model turn makes the thread durable;
// state is isolated and removed with the temporary directory.
func TestLiveNativeResumeAfterWorkspaceMove(t *testing.T) {
	if os.Getenv("TEAMUP_CODEX_RELOCATION_LIVE") != "1" {
		t.Skip("set TEAMUP_CODEX_RELOCATION_LIVE=1")
	}
	bin, err := exec.LookPath("codex")
	if err != nil {
		t.Skip("codex unavailable")
	}
	root := t.TempDir()
	a, b := filepath.Join(root, "before"), filepath.Join(root, "after")
	home := filepath.Join(root, "codex-home")
	for _, directory := range []string{a, home} {
		if err := os.Mkdir(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	sourceHome := os.Getenv("CODEX_HOME")
	if sourceHome == "" {
		userHome, err := os.UserHomeDir()
		if err != nil {
			t.Fatal(err)
		}
		sourceHome = filepath.Join(userHome, ".codex")
	}
	auth, err := os.ReadFile(filepath.Join(sourceHome, "auth.json"))
	if err != nil {
		t.Skip("Codex auth unavailable for disposable test")
	}
	if err := os.WriteFile(filepath.Join(home, "auth.json"), auth, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	launch := func(directory string) (*Controller, func()) {
		cmd := exec.Command(bin, "app-server")
		cmd.Dir = directory
		cmd.Env = append(os.Environ(), "CODEX_HOME="+home)
		stdin, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		cmd.Stderr = io.Discard
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		controller := newController(newLineTransport(stdout, stdin), "", time.Second, false)
		go controller.readLoop()
		var initialized map[string]any
		if err := controller.call(ctx, "initialize", map[string]any{"clientInfo": map[string]string{"name": "teamup-relocation-probe", "version": "1"}, "capabilities": map[string]any{"experimentalApi": true}}, &initialized, false); err != nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			t.Fatal(err)
		}
		if err := controller.write(ctx, map[string]any{"method": "initialized", "params": map[string]any{}}); err != nil {
			t.Fatal(err)
		}
		return controller, func() {
			_ = stdin.Close()
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}
	first, closeFirst := launch(a)
	var started controllerEnvelope
	if err := first.call(ctx, "thread/start", map[string]any{"cwd": a, "model": "gpt-5.6-luna", "ephemeral": false, "sessionStartSource": "startup", "approvalPolicy": "never", "sandbox": "danger-full-access", "config": map[string]string{"model_reasoning_effort": "low"}}, &started, true); err != nil {
		closeFirst()
		t.Fatal(err)
	}
	var created Thread
	if err := json.Unmarshal(started.Thread, &created); err != nil {
		closeFirst()
		t.Fatal(err)
	}
	var begun struct {
		Turn Turn `json:"turn"`
	}
	if err := first.call(ctx, "turn/start", map[string]any{
		"threadId": created.ID, "clientUserMessageId": "teamup-relocation-disposable",
		"input": []map[string]string{{"type": "text", "text": "Reply OK."}},
		"model": "gpt-5.6-luna", "effort": "low", "approvalPolicy": "never",
		"sandboxPolicy": started.Sandbox,
	}, &begun, true); err != nil {
		closeFirst()
		t.Fatal(err)
	}
	terminal, err := first.WaitTurnTerminal(ctx, created.ID, begun.Turn.ID)
	if err != nil || terminal.Status != "completed" {
		closeFirst()
		t.Fatalf("disposable turn status=%q error=%v", terminal.Status, err)
	}
	closeFirst()
	if err := os.Rename(a, b); err != nil {
		t.Fatal(err)
	}
	second, closeSecond := launch(b)
	defer closeSecond()
	var resumed controllerEnvelope
	if err := second.call(ctx, "thread/resume", map[string]any{"threadId": created.ID, "cwd": b, "excludeTurns": false, "approvalPolicy": "never", "sandbox": "danger-full-access", "model": "gpt-5.6-luna", "config": map[string]string{"model_reasoning_effort": "low"}}, &resumed, true); err != nil {
		t.Fatal(err)
	}
	var loaded Thread
	if err := json.Unmarshal(resumed.Thread, &loaded); err != nil {
		t.Fatal(err)
	}
	t.Logf("created id=%q cwd=%q; resumed id=%q thread.cwd=%q envelope.cwd=%q; requested=%q", created.ID, created.CWD, loaded.ID, loaded.CWD, resumed.CWD, b)
	if loaded.ID != created.ID {
		t.Fatalf("resumed different native ID %q", loaded.ID)
	}
	if loaded.CWD != b || resumed.CWD != b {
		t.Fatalf("native effective cwd changed: thread=%q envelope=%q want=%q", loaded.CWD, resumed.CWD, b)
	}
	foundTurn := false
	for _, turn := range loaded.Turns {
		foundTurn = foundTurn || turn.ID == begun.Turn.ID && turn.Status == "completed"
	}
	if !foundTurn {
		t.Fatal("resumed conversation did not include the completed disposable turn")
	}
}
