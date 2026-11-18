//go:build acceptance

package followup

// TIDYTEXT (AT-325, implementation/2026-11-18-tidytext-each-fact-once-contract-
// claude.md, case A-1; U-1 is the developer's). Rule TT-1: a new agent joins
// with no automatic description.
//
// A-1 on a real scratch room: a real `teamup connector claude mcp` (the model-free
// controlled host of connector_test.go) joins as a new Claude BYOC agent.
// Oracle, both halves:
//   1. GET /v1/members: the new agent's `description` is "" (or absent).
//   2. The Web UI card of that member shows no description line
//      (.member-card-description count 0).
// Setup failures are prefixed TIDYTEXT_SETUP_FAILURE and are not product failures.
//
// Run: FU_BINARY=<core> FU_EXPECTED_SHA256=<sha> TT_PLAYWRIGHT=<.../@playwright/test/index.mjs> \
//   go test -tags acceptance -count=1 -timeout 10m -run '^TestTidytextA1' -v ./acceptance/followup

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

type ttMember struct {
	ID          string  `json:"id"`
	Kind        string  `json:"kind"`
	Name        string  `json:"display_name"`
	Description *string `json:"description"`
}

func TestTidytextA1NewClaudeAgentHasNoDescription(t *testing.T) {
	f := newFixture(t)
	f.up()
	op := f.sender()
	host := f.startClaude("7d17e7e0-0325-4000-8000-000000000001")
	host.join("tt-a1-join")

	var list struct {
		Members []ttMember `json:"members"`
	}
	f.do(http.MethodGet, "/v1/members", op, nil).decode(t, &list)
	var agents []ttMember
	for _, m := range list.Members {
		if m.Kind == "agent" {
			agents = append(agents, m)
		}
	}
	if len(agents) != 1 {
		t.Fatalf("TIDYTEXT_SETUP_FAILURE: want exactly the one joined agent, got %d: %+v", len(agents), agents)
	}
	agent := agents[0]
	got := ""
	if agent.Description != nil {
		got = *agent.Description
	}
	t.Logf("member %q description = %q", agent.Name, got)
	if got != "" {
		t.Errorf("TT-1: the new agent's description is %q, want \"\"", got)
	}

	lines, shot := ttCardDescriptionLines(t, f, agent.Name)
	t.Logf("the card of %s shows description lines %q (screenshot %s)", agent.Name, lines, shot)
	if len(lines) != 0 {
		t.Errorf("TT-1: the card shows a description line %q, want none", lines)
	}
}

// ttCardDescriptionLines opens the member's card in a scratch Web UI.
func ttCardDescriptionLines(t *testing.T, f *fixture, name string) ([]string, string) {
	t.Helper()
	playwright := os.Getenv("TT_PLAYWRIGHT")
	if playwright == "" {
		t.Fatalf("TIDYTEXT_SETUP_FAILURE: TT_PLAYWRIGHT names @playwright/test/index.mjs")
	}
	bundle := filepath.Join(f.root, "tt-web-bundle")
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
		f.goBuild(".", entry, "./cmd/teamup")
	}
	if err := execIn(f, entry, "install", bundle); err != nil {
		t.Fatalf("TIDYTEXT_SETUP_FAILURE: install web ui: %v", err)
	}
	bin := filepath.Join(f.root, "tt-browser-bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	urlFile := filepath.Join(f.root, "tt-browser-url")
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
	f.waitFor(30*time.Second, func() bool {
		raw, e := os.ReadFile(urlFile)
		return e == nil && len(raw) > 0 && pairingPattern.MatchString(terminal.String())
	}, "scratch Web UI launch")
	rawURL, _ := os.ReadFile(urlFile)
	shotDir := os.Getenv("TT_SHOTS")
	if shotDir == "" {
		shotDir = f.root
	}
	if err := os.MkdirAll(shotDir, 0o700); err != nil {
		t.Fatal(err)
	}
	shot := filepath.Join(shotDir, "tidytext-a1-card.png")
	out := filepath.Join(f.root, "tt-card.json")
	request, _ := json.Marshal(map[string]any{"url": strings.TrimSpace(string(rawURL)), "name": name, "shot": shot, "out": out})
	requestPath := filepath.Join(f.root, "tt-card-request.json")
	if err := os.WriteFile(requestPath, request, 0o600); err != nil {
		t.Fatal(err)
	}
	node := exec.Command("node", filepath.Join(f.repoRoot(), "acceptance/followup/tidytext-card.mjs"), requestPath)
	node.Dir = f.project
	cache := os.Getenv("PLAYWRIGHT_BROWSERS_PATH")
	if cache == "" {
		home, _ := os.UserHomeDir()
		cache = filepath.Join(home, ".cache/ms-playwright")
	}
	node.Env = append(append([]string{}, f.env...), "TT_CODE="+pairingPattern.FindString(terminal.String()), "TT_PLAYWRIGHT="+playwright, "PLAYWRIGHT_BROWSERS_PATH="+cache)
	if combined, err := node.CombinedOutput(); err != nil {
		t.Fatalf("TIDYTEXT_SETUP_FAILURE: the card script failed: %v\n%s", err, combined)
	}
	raw, _ := os.ReadFile(out)
	var res struct {
		Lines []string `json:"descriptionLines"`
		Error string   `json:"error"`
	}
	_ = json.Unmarshal(raw, &res)
	if res.Error != "" {
		t.Fatalf("TIDYTEXT_SETUP_FAILURE: the card of %s did not open: %s", name, res.Error)
	}
	return res.Lines, shot
}
