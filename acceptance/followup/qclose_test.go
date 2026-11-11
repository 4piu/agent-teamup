//go:build acceptance

package followup

// QCLOSE (AT-302, implementation/2026-11-07-qclose-dismissal-closes-questions-
// contract-claude.md §Acceptance A-2; A-1 is the developer's unit and A-3 the
// install rehearsal). A real server: two agents each ask Hooman a question batch.
// `teamup chat dismiss` removes one of them. Hooman's open question-batch list
// holds one batch instead of two, the dismissed agent's batch reads withdrawn,
// and the page's Questions badge drops from "2 questions" to "1 question" in a
// paired browser that was watching. No model.
//
// Run: go test -tags acceptance -count=1 -timeout 15m -run '^TestQcloseA2' -v ./acceptance/followup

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

type qcRoom struct {
	f       *fixture
	human   string
	humanID string
	channel string
}

// ask has the agent send Hooman a one-question batch and returns the message ID.
func (r *qcRoom) ask(agent connection, text string) string {
	r.f.t.Helper()
	res := r.f.do(http.MethodPost, "/v1/messages", agent.Handle, map[string]any{
		"channel_id": r.channel, "recipient_member_ids": []string{r.humanID}, "priority": "normal",
		"content":        map[string]any{"format": "text/plain", "text": text},
		"question_batch": map[string]any{"answerer_member_id": r.humanID, "questions": []map[string]any{{"id": "q", "prompt": "Proceed?"}}},
	})
	if res.Status != http.StatusCreated {
		r.f.t.Fatalf("fixture precondition: %s asks Hooman a question batch: %d %s", text, res.Status, res.Body)
	}
	var out struct {
		Message struct {
			ID string `json:"id"`
		} `json:"message"`
	}
	res.decode(r.f.t, &out)
	return out.Message.ID
}

// listed is the IDs of Hooman's question batches in state ("open" or "withdrawn").
func (r *qcRoom) listed(state string) []string {
	r.f.t.Helper()
	res := r.f.do(http.MethodGet, "/v1/members/"+r.humanID+"/question-batches?state="+state+"&limit=100", r.human, nil)
	if res.Status != http.StatusOK {
		r.f.t.Fatalf("GET question-batches?state=%s = %d %s", state, res.Status, res.Body)
	}
	var page struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	res.decode(r.f.t, &page)
	var ids []string
	for _, item := range page.Items {
		ids = append(ids, item.ID)
	}
	return ids
}

func qcHas(ids []string, id string) bool {
	for _, got := range ids {
		if got == id {
			return true
		}
	}
	return false
}

func TestQcloseA2DismissClosesTheAgentsQuestions(t *testing.T) {
	f := newFixture(t)
	f.up()
	human := f.sender()
	r := &qcRoom{f: f, human: human, humanID: f.humanID(human), channel: f.channelID(human)}
	leavingID, leaving := f.connectOrFatal("qclose-leaving", "QClose Leaving")
	_, staying := f.connectOrFatal("qclose-staying", "QClose Staying")
	gone := r.ask(leaving, "QCLOSE question from the agent that leaves")
	kept := r.ask(staying, "QCLOSE question from the agent that stays")
	if open := r.listed("open"); !qcHas(open, gone) || !qcHas(open, kept) || len(open) != 2 {
		t.Fatalf("fixture precondition: Hooman has the two open batches, got %v", open)
	}

	// The page: a paired browser watches the Questions badge.
	url, code := startScratchWebUI(t, f)
	signals := filepath.Join(f.root, "qclose-signals")
	if err := os.MkdirAll(signals, 0o700); err != nil {
		t.Fatal(err)
	}
	shotDir := os.Getenv("QCLOSE_SHOTS")
	if shotDir == "" {
		shotDir = f.root
	}
	_ = os.MkdirAll(shotDir, 0o700)
	shot := filepath.Join(shotDir, "qclose-badge-after.png")
	request, _ := json.Marshal(map[string]any{"url": url, "signals": signals, "shot": shot,
		"before": "2 questions waiting for your answer", "after": "1 question waiting for your answer"})
	requestPath := filepath.Join(f.root, "qclose-request.json")
	if err := os.WriteFile(requestPath, request, 0o600); err != nil {
		t.Fatal(err)
	}
	playwright := os.Getenv("QCLOSE_PLAYWRIGHT")
	if playwright == "" {
		t.Fatalf("QCLOSE_SETUP_FAILURE: QCLOSE_PLAYWRIGHT names @playwright/test/index.mjs")
	}
	cache := os.Getenv("PLAYWRIGHT_BROWSERS_PATH")
	if cache == "" {
		home, _ := os.UserHomeDir()
		cache = filepath.Join(home, ".cache/ms-playwright")
	}
	node := exec.Command("node", filepath.Join(f.repoRoot(), "acceptance/followup/qclose-badge.mjs"), requestPath)
	node.Dir = f.project
	node.Env = append(append([]string{}, f.env...), "QCLOSE_CODE="+code, "QCLOSE_PLAYWRIGHT="+playwright, "PLAYWRIGHT_BROWSERS_PATH="+cache)
	node.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var output lockedLauncherLog
	node.Stdout, node.Stderr = &output, &output
	if err := node.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- node.Wait() }()
	t.Cleanup(func() {
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			_ = syscall.Kill(-node.Process.Pid, syscall.SIGKILL)
			<-done
		}
	})
	readSignal := func(stage string) map[string]any {
		var value map[string]any
		f.waitFor(60*time.Second, func() bool {
			if raw, e := os.ReadFile(filepath.Join(signals, "failed.json")); e == nil {
				t.Fatalf("QCLOSE_SETUP_FAILURE: the browser did not see the badge before the dismissal: %s\n%s", raw, output.String())
			}
			raw, e := os.ReadFile(filepath.Join(signals, stage+".json"))
			return e == nil && json.Unmarshal(raw, &value) == nil
		}, "browser "+stage)
		return value
	}
	readSignal("before")

	// The dismissal, from the CLI.
	out, errOut, code2 := f.run("chat", "dismiss", leavingID, "--yes")
	if code2 != 0 {
		t.Fatalf("fixture precondition: teamup chat dismiss exited %d\n%s%s", code2, out, errOut)
	}
	if err := os.WriteFile(filepath.Join(signals, "dismissed.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// Hooman's open list: one batch, the one from the agent that stayed.
	for end := time.Now().Add(10 * time.Second); qcHas(r.listed("open"), gone) && time.Now().Before(end); {
		time.Sleep(300 * time.Millisecond)
	}
	if open := r.listed("open"); qcHas(open, gone) || !qcHas(open, kept) || len(open) != 1 {
		t.Errorf("Q-1: Hooman's open question batches = %v, want only %s (the batch %s left with its agent)", open, kept, gone)
	}
	if withdrawn := r.listed("withdrawn"); !qcHas(withdrawn, gone) {
		t.Errorf("Q-1: the dismissed agent's batch %s is not listed as withdrawn: %v", gone, withdrawn)
	}
	// The page's badge.
	after := readSignal("after")
	label, _ := after["label"].(string)
	if want := "1 question waiting for your answer"; label != want {
		t.Errorf("Q-1: the Questions badge reads %q after the dismissal, want %q (screenshot %s)", label, want, shot)
	}
	t.Logf("badge after: %q; screenshot %s", label, shot)
}

// startScratchWebUI installs the repository's Web UI into the scratch project,
// starts its launcher and returns the entry URL and the pairing code.
func startScratchWebUI(t *testing.T, f *fixture) (entryURL, code string) {
	t.Helper()
	bundle := filepath.Join(f.root, "qc-web-bundle")
	if err := os.MkdirAll(bundle, 0o700); err != nil {
		t.Fatal(err)
	}
	f.goBuild("plugins/webui", filepath.Join(bundle, "teamup-webui"), "./cmd/teamup-webui")
	for _, file := range []string{"manifest.json", "THIRD_PARTY_NOTICES.txt"} {
		raw, err := os.ReadFile(filepath.Join(f.repoRoot(), "plugins/webui", file))
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(bundle, file), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	entry := filepath.Join(f.root, "teamup-entry")
	if _, err := os.Lstat(entry); err != nil {
		f.goBuild("", entry, "./cmd/teamup")
	}
	if err := execIn(f, entry, "install", bundle); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(f.root, "qc-browser-bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	urlFile := filepath.Join(f.root, "qc-browser-url")
	if err := os.WriteFile(filepath.Join(bin, "xdg-open"), []byte("#!/bin/sh\nprintf '%s\\n' \"$1\" > '"+urlFile+"'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	launcher := exec.Command(entry, "webui")
	launcher.Dir = f.project
	launcher.Env = append(append([]string{}, f.env...), "PATH="+bin+":"+os.Getenv("PATH"))
	launcher.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var terminal lockedLauncherLog
	launcher.Stdout, launcher.Stderr = &terminal, &terminal
	if err := launcher.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(-launcher.Process.Pid, syscall.SIGTERM); _ = launcher.Wait() })
	f.waitFor(20*time.Second, func() bool {
		raw, e := os.ReadFile(urlFile)
		return e == nil && len(raw) > 0 && pairingPattern.MatchString(terminal.String())
	}, "scratch Web UI launch")
	raw, _ := os.ReadFile(urlFile)
	return strings.TrimSpace(string(raw)), pairingPattern.FindString(terminal.String())
}
