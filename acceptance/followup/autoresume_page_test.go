//go:build acceptance && p6one

package followup

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A-8 crosses Theo's unchanged fake Claude, the real host and room, CLI and
// committed page assets. No worker report or browser response is fabricated.
func TestAutoresumeA8PageAndCLILimits(t *testing.T) {
	r := newCsRoom(t)
	f := r.f
	framed := r.worker("A8Frames")
	reset := time.Now().Add(2 * time.Hour).Unix()
	if err := os.WriteFile(filepath.Join(r.records, "ratelimit-events.json"), []byte(fmt.Sprintf(`{"five_hour":0.06,"seven_day":0.17,"resets_5h":%d,"resets_7d":%d}`, reset, reset+86400)), 0600); err != nil {
		t.Fatal(err)
	}
	r.mail(framed, "A8 free turn with usage windows")
	f.waitFor(60*time.Second, func() bool {
		files, _ := filepath.Glob(filepath.Join(r.records, "result-"+framed+"-*.json"))
		return len(files) > 0
	}, "fake Claude completed the framed free turn")
	r.waitIdle(framed, 30*time.Second)
	if err := os.Remove(filepath.Join(r.records, "ratelimit-events.json")); err != nil {
		t.Fatal(err)
	}
	plain := r.worker("A8Unreported")
	r.mail(plain, "A8 free turn without usage windows")
	f.waitFor(60*time.Second, func() bool {
		files, _ := filepath.Glob(filepath.Join(r.records, "result-"+plain+"-*.json"))
		return len(files) > 0
	}, "fake Claude completed the unreported free turn")
	r.waitIdle(plain, 30*time.Second)
	// Preserve projection and native frame records alongside independent UI/CLI results.
	t.Logf("A8 framed=%s unreported=%s reset=%d", framed, plain, reset)
	t.Run("CLI", func(t *testing.T) {
		table := f.must("chat", "members")
		t.Log(table)
		lines := strings.Split(strings.TrimSpace(table), "\n")
		split := regexp.MustCompile(`\s{2,}`)
		header := split.Split(strings.TrimSpace(lines[0]), -1)
		index := -1
		for i, c := range header {
			if c == "LIMITS" {
				index = i
			}
		}
		if index < 0 {
			t.Fatal("CLI has no LIMITS column")
		}
		for _, name := range []string{"A8Frames", "A8Unreported"} {
			found := false
			for _, line := range lines[1:] {
				cells := split.Split(strings.TrimSpace(line), -1)
				if len(cells) > index && cells[0] == name {
					found = true
					cell := cells[index]
					if name == "A8Frames" {
						if !strings.Contains(cell, "5h 6% resets in ") || !strings.Contains(cell, "17% resets in ") {
							t.Errorf("A8 CLI limits missing reported windows: %q", cell)
						}
					} else if cell != "-" && cell != "" {
						t.Errorf("unreported CLI limits must be empty (table placeholder -), got %q", cell)
					}
				}
			}
			if !found {
				t.Errorf("member row absent: %s", name)
			}
		}
	})
	bundle := filepath.Join(f.root, "web-bundle")
	if err := os.MkdirAll(bundle, 0700); err != nil {
		t.Fatal(err)
	}
	f.goBuild("plugins/webui", filepath.Join(bundle, "teamup-webui"), "./cmd/teamup-webui")
	for _, name := range []string{"manifest.json", "THIRD_PARTY_NOTICES.txt"} {
		raw, err := os.ReadFile(filepath.Join(f.repoRoot(), "plugins", "webui", name))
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
	bin := filepath.Join(f.root, "browser-bin")
	os.MkdirAll(bin, 0700)
	urlFile := filepath.Join(f.root, "browser-url")
	if err := os.WriteFile(filepath.Join(bin, "xdg-open"), []byte("#!/bin/sh\nprintf '%s\\n' \"$1\" > '"+urlFile+"'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	launcher := exec.Command(entry, "webui")
	launcher.Dir = f.project
	launcher.Env = append(append([]string{}, f.env...), "PATH="+bin+":"+os.Getenv("PATH"))
	launcher.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var terminal lockedLauncherLog
	launcher.Stdout = &terminal
	launcher.Stderr = &terminal
	if err := launcher.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { syscall.Kill(-launcher.Process.Pid, syscall.SIGTERM); launcher.Wait() })
	f.waitFor(10*time.Second, func() bool {
		raw, err := os.ReadFile(urlFile)
		return err == nil && len(raw) > 0 && pairingPattern.MatchString(terminal.String())
	}, "owned page launch and pairing code")
	url, _ := os.ReadFile(urlFile)
	request := filepath.Join(f.root, "a8-browser.json")
	raw, _ := json.Marshal(map[string]any{"url": strings.TrimSpace(string(url)), "reset": reset, "weeklyReset": reset + 86400})
	os.WriteFile(request, raw, 0600)
	node := exec.Command("node", filepath.Join(f.repoRoot(), "acceptance/followup/autoresume-page.mjs"), request)
	node.Dir = f.project
	node.Env = append(append([]string{}, f.env...), "A8_PLAYWRIGHT="+os.Getenv("A8_PLAYWRIGHT"), "A8_CODE="+pairingPattern.FindString(terminal.String()), "PLAYWRIGHT_BROWSERS_PATH="+os.Getenv("PLAYWRIGHT_BROWSERS_PATH"))
	out, err := node.CombinedOutput()
	t.Log(string(out))
	if err != nil {
		t.Errorf("A8 page: %v", err)
	}
}
