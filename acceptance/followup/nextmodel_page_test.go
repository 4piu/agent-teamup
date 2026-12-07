//go:build acceptance && (workerhost || managedagents)

package followup

import (
	"database/sql"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// nmBrowser launches shipping assets against the caller's scratch room. The
// browser driver owns page oracles; the caller owns app records and turn control.
func nmBrowser(t *testing.T, f *fixture, values map[string]any) (string, func(string) map[string]any, func(string)) {
	t.Helper()
	bundle := filepath.Join(f.root, "nm-web-bundle")
	if err := os.MkdirAll(bundle, 0700); err != nil {
		t.Fatal(err)
	}
	f.goBuild("plugins/webui", filepath.Join(bundle, "teamup-webui"), "./cmd/teamup-webui")
	for _, name := range []string{"manifest.json", "THIRD_PARTY_NOTICES.txt"} {
		raw, err := os.ReadFile(filepath.Join(f.repoRoot(), "plugins/webui", name))
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(bundle, name), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	entry := filepath.Join(f.root, "teamup-entry")
	if err := execIn(f, entry, "install", bundle); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(f.root, "nm-browser-bin")
	if err := os.MkdirAll(bin, 0700); err != nil {
		t.Fatal(err)
	}
	urlFile := filepath.Join(f.root, "nm-browser-url")
	if err := os.WriteFile(filepath.Join(bin, "xdg-open"), []byte("#!/bin/sh\nprintf '%s\\n' \"$1\" > '"+urlFile+"'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	launcher := exec.Command(entry, "open")
	launcher.Dir = f.project
	launcher.Env = append(append([]string{}, f.env...), "PATH="+bin+":"+os.Getenv("PATH"))
	launcher.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var terminal lockedLauncherLog
	launcher.Stdout, launcher.Stderr = &terminal, &terminal
	if err := launcher.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { syscall.Kill(-launcher.Process.Pid, syscall.SIGTERM); launcher.Wait() })
	f.waitFor(10*time.Second, func() bool {
		raw, e := os.ReadFile(urlFile)
		return e == nil && len(raw) > 0 && pairingPattern.MatchString(terminal.String())
	}, "scratch Web UI launch")
	rawURL, _ := os.ReadFile(urlFile)
	signals := filepath.Join(f.root, "nm-browser-signals")
	if err := os.MkdirAll(signals, 0700); err != nil {
		t.Fatal(err)
	}
	values["url"], values["signals"] = strings.TrimSpace(string(rawURL)), signals
	request := filepath.Join(f.root, "nm-browser-request.json")
	raw, err := json.Marshal(values)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(request, raw, 0600); err != nil {
		t.Fatal(err)
	}
	driver := "nextmodel-journey.mjs"
	if value, ok := values["driver"].(string); ok && value != "" {
		driver = value
	}
	node := exec.Command("node", filepath.Join(f.repoRoot(), "plugins/webui/browser-tests", driver), request)
	node.Dir = f.project
	cache := os.Getenv("PLAYWRIGHT_BROWSERS_PATH")
	if cache == "" {
		home, _ := os.UserHomeDir()
		cache = filepath.Join(home, ".cache/ms-playwright")
	}
	node.Env = append(append([]string{}, f.env...), "NEXTMODEL_CODE="+pairingPattern.FindString(terminal.String()), "PLAYWRIGHT_BROWSERS_PATH="+cache)
	node.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var output lockedLauncherLog
	node.Stdout, node.Stderr = &output, &output
	if err = node.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- node.Wait() }()
	t.Cleanup(func() {
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			syscall.Kill(-node.Process.Pid, syscall.SIGTERM)
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				syscall.Kill(-node.Process.Pid, syscall.SIGKILL)
				<-done
			}
		}
		os.WriteFile(filepath.Join(signals, "browser.log"), []byte(pairingPattern.ReplaceAllString(output.String(), "[redacted]")), 0600)
	})
	wait := func(stage string) map[string]any {
		t.Helper()
		var value map[string]any
		f.waitFor(65*time.Second, func() bool {
			if raw, e := os.ReadFile(filepath.Join(signals, "failed.json")); e == nil {
				t.Fatalf("NEXTMODEL page failed: %s\n%s", raw, output.String())
			}
			select {
			case e := <-done:
				done <- e
				if stage != "done" || e != nil {
					t.Fatalf("browser exited before %s: %v\n%s", stage, e, output.String())
				}
			default:
			}
			raw, e := os.ReadFile(filepath.Join(signals, stage+".json"))
			return e == nil && json.Unmarshal(raw, &value) == nil
		}, "browser "+stage)
		return value
	}
	signal := func(stage string) {
		t.Helper()
		p := filepath.Join(signals, stage+".json")
		if err := os.WriteFile(p+".tmp", []byte(`{}`), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(p+".tmp", p); err != nil {
			t.Fatal(err)
		}
	}
	return signals, wait, signal
}

// Result delivery and the idle report are independent (design review e1ad9d4).
// Both must eventually complete; no timing comparison is made between them.
func nmPageCompletion(t *testing.T, f *fixture, owner, member, command string) {
	t.Helper()
	var c struct {
		State string `json:"state"`
	}
	f.waitFor(60*time.Second, func() bool {
		f.do("GET", "/v1/workers/"+member+"/commands/"+command, owner, nil).decode(t, &c)
		return c.State != "pending"
	}, "eventual model command result")
	var m struct {
		Worker struct {
			State string `json:"state"`
			Sub   string `json:"sub_state"`
		} `json:"worker"`
	}
	f.do("GET", "/v1/members/"+member, owner, nil).decode(t, &m)
	if c.State != "done" || m.Worker.State != "running" || m.Worker.Sub != "idle" {
		t.Fatalf("completion/idle: %+v %+v", c, m)
	}
}

// Capture the first idle report atomically, so a later heartbeat cannot hide
// an idle report with the old pair. The audit never reads command-result state.
// These audit objects exist only in this disposable scratch room.
func nmAuditIdle(t *testing.T, f *fixture, member, model string, effort any) func() {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(f.teamup(), "data/room.sqlite3")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	statements := []string{
		`CREATE TABLE nm_page_idle_audit (seq INTEGER PRIMARY KEY, member TEXT, detail TEXT, reported INTEGER)`,
		`CREATE TRIGGER nm_page_idle_update AFTER UPDATE ON worker_reports WHEN NEW.state='running' AND NEW.sub_state='idle' BEGIN INSERT INTO nm_page_idle_audit(member,detail,reported) VALUES(NEW.member_id,NEW.detail_json,NEW.reported_at_us); END`,
	}
	for _, statement := range statements {
		if _, err = db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	return func() {
		t.Helper()
		var raw string
		var at int64
		if err := db.QueryRow(`SELECT detail,reported FROM nm_page_idle_audit WHERE member=? ORDER BY seq LIMIT 1`, member).Scan(&raw, &at); err != nil {
			t.Fatalf("first idle report missing: %v", err)
		}
		var pair struct {
			Model  string `json:"model"`
			Effort any    `json:"effort"`
		}
		if err := json.Unmarshal([]byte(raw), &pair); err != nil {
			t.Fatal(err)
		}
		if pair.Model != model || pair.Effort != effort {
			t.Errorf("first idle pair %s/%v, want %s/%v", pair.Model, pair.Effort, model, effort)
		}
		evidence, _ := json.Marshal(map[string]any{"model": pair.Model, "effort": pair.Effort, "reported_at_us": at})
		if err := os.WriteFile(filepath.Join(f.root, "nm-first-idle-pair.json"), evidence, 0600); err != nil {
			t.Fatal(err)
		}
	}
}
