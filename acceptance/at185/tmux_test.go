//go:build acceptance

package at185

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRealTmuxPaneReceivesCompleteIdleWakeAndUsesInstalledHookReceipt(t *testing.T) {
	r := newRoom(t)
	r.retainEvidence = true
	manager := requiredBuild(t, "AT185_MANAGER_BINARY")
	bin := filepath.Join(r.root, "bin")
	if err := os.MkdirAll(bin, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(manager, filepath.Join(bin, "teamup")); err != nil {
		t.Fatal(err)
	}
	r.env = append(r.env, "PATH="+bin+":"+os.Getenv("PATH"))
	r.must("connector", "claude", "install", "--compatibility-submit", "on")
	native, err := nativeHostSources.ReadFile("native_hosts/tmux-controlled.py")
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(r.root, "tmux-controlled.py")
	writeFixture(t, script, native, 0600)
	const subject = "18500029-0000-4000-8000-000000000029"
	roomID, _ := r.status()
	socket := filepath.Join(r.root, "tmux.sock")
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'" }
	command := "python3 " + quote(script) + " " + quote(r.executable()) + " " + quote(r.path) + " " + quote(subject) + " " + quote(r.root)
	cmd := exec.Command("tmux", "-S", socket, "new-session", "-d", "-s", "at185", "-c", r.path, command)
	cmd.Env = append(append([]string{}, r.env...), "CLAUDE_CODE_SESSION_ID="+subject, "CLAUDE_PROJECT_DIR="+r.path, "TEAMUP_EXPECTED_ROOM_ID="+roomID)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("owned tmux launch: %v\n%s", err, output)
	}
	t.Cleanup(func() {
		close := exec.Command("tmux", "-S", socket, "kill-server")
		close.Env = r.env
		if output, err := close.CombinedOutput(); err != nil {
			t.Errorf("owned tmux cleanup: %v %s", err, output)
		}
	})
	awaitFile := func(name string) []byte {
		t.Helper()
		deadline := time.Now().Add(20 * time.Second)
		for {
			if data, err := os.ReadFile(filepath.Join(r.root, name)); err == nil {
				return data
			}
			if data, err := os.ReadFile(filepath.Join(r.root, "tmux-error.txt")); err == nil {
				t.Fatalf("real terminal peer failed: %s", data)
			}
			if time.Now().After(deadline) {
				t.Fatalf("real terminal peer never produced %s", name)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	ready := awaitFile("tmux-ready.json")
	var stopped struct{ Content []struct{ Text string } }
	decode(t, string(ready), &stopped)
	var stopText []string
	for _, part := range stopped.Content {
		stopText = append(stopText, part.Text)
	}
	var observation struct{ Observed, Root bool }
	decode(t, strings.Join(stopText, "\n"), &observation)
	if !observation.Observed || !observation.Root {
		t.Fatalf("FIXTURE: pane did not establish exact native Stop evidence: %s", ready)
	}
	member := r.onlyAgent()
	r.awaitActivity(member, "idle")
	const body = "AT185_TMUX complete idle task café"
	id := r.send(member, body, "urgent")
	prompt := string(awaitFile("tmux-observed-prompt.txt"))
	t.Logf("real tmux bracketed-paste plus Enter (%d bytes): %s", len(prompt), prompt)
	containsAll(t, prompt, id, body)
	var hook struct {
		Code           int
		Stdout, Stderr string
		Results        []struct {
			Code           int
			Stdout, Stderr string
		}
	}
	decode(t, string(awaitFile("tmux-hook-result.json")), &hook)
	if hook.Code != 0 {
		t.Fatalf("installed UserPromptSubmit hook refused actual terminal input: %+v", hook)
	}
	r.observeDurable("tmux-observed-input-and-installed-hook")
	if state := r.state(id, member); state.State != "unread" || state.SeenAt != nil {
		t.Fatalf("real terminal presentation changed seen/ack: %+v", state)
	}
}
