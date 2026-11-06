//go:build acceptance && (p6one || p62a)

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
	launcher := exec.Command(entry, "webui")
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
	node := exec.Command("node", filepath.Join(f.repoRoot(), "plugins/webui/browser-tests/nextmodel-journey.mjs"), request)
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

// The room timestamps command completion and each received worker report.
// Check the same committed fields used by the page, after the first idle.
func nmPageOrder(t *testing.T, f *fixture, owner, member, command string) {
	t.Helper()
	var c struct {
		State    string `json:"state"`
		Finished string `json:"finished_at"`
	}
	f.do("GET", "/v1/workers/"+member+"/commands/"+command, owner, nil).decode(t, &c)
	var m struct {
		Worker struct {
			State    string `json:"state"`
			Sub      string `json:"sub_state"`
			Reported string `json:"reported_at"`
		} `json:"worker"`
	}
	f.do("GET", "/v1/members/"+member, owner, nil).decode(t, &m)
	if c.State != "done" || m.Worker.State != "running" || m.Worker.Sub != "idle" {
		t.Fatalf("completion/idle: %+v %+v", c, m)
	}
	done, e := time.Parse(time.RFC3339Nano, c.Finished)
	if e != nil {
		t.Fatal(e)
	}
	reported, e := time.Parse(time.RFC3339Nano, m.Worker.Reported)
	if e != nil {
		t.Fatal(e)
	}
	if done.After(reported) {
		t.Fatalf("command completed after idle report: %s > %s", c.Finished, m.Worker.Reported)
	}
	t.Logf("command %s done %s <= idle report %s", command, c.Finished, m.Worker.Reported)
}

// Observe the command state in the same transaction as every post-release idle
// write. A later heartbeat cannot hide an earlier idle published while pending.
// These audit objects exist only in this disposable scratch room.
func nmAuditIdle(t *testing.T, f *fixture, member, command string) func() {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(f.teamup(), "data/room.sqlite3")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	statements := []string{
		`CREATE TABLE nm_page_idle_audit (seq INTEGER PRIMARY KEY, member TEXT, command TEXT, outcome TEXT, reported INTEGER)`,
		`CREATE TRIGGER nm_page_idle_update AFTER UPDATE ON worker_reports WHEN NEW.state='running' AND NEW.sub_state='idle' BEGIN INSERT INTO nm_page_idle_audit(member,command,outcome,reported) SELECT NEW.member_id,command_id,state,NEW.reported_at_us FROM worker_commands WHERE member_id=NEW.member_id AND kind='change_model'; END`,
	}
	for _, statement := range statements {
		if _, err = db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	return func() {
		t.Helper()
		rows, err := db.Query(`SELECT outcome,reported FROM nm_page_idle_audit WHERE member=? AND command=? ORDER BY seq`, member, command)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var observations []map[string]any
		for rows.Next() {
			var state string
			var at int64
			if err := rows.Scan(&state, &at); err != nil {
				t.Fatal(err)
			}
			observations = append(observations, map[string]any{"state": state, "reported_at_us": at})
			if state != "done" {
				t.Errorf("idle report published while command %s was %s", command, state)
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if len(observations) == 0 {
			t.Error("no idle report observed after release")
		}
		raw, _ := json.Marshal(observations)
		os.WriteFile(filepath.Join(f.root, "nm-idle-order.json"), raw, 0600)
	}
}
