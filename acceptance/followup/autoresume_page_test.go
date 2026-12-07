//go:build acceptance && workerhost

package followup

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// crosses Theo's unchanged fake Claude, the real host and room, CLI and
// Committed page assets. No worker report or browser response is fabricated.
func TestAutoresumePageAndCLILimits(t *testing.T) {
	r := newCsRoom(t)
	f := r.f
	framed := r.worker("A8Frames")
	reset := time.Now().Add(2 * time.Hour).Unix()
	if err := os.WriteFile(filepath.Join(r.records, "ratelimit-events.json"), []byte(fmt.Sprintf(`{"five_hour":0.06,"seven_day":0.17,"resets_5h":%d,"resets_7d":%d}`, reset, reset+86400)), 0600); err != nil {
		t.Fatal(err)
	}
	r.mail(framed, "Observe free turn with usage windows")
	f.waitFor(60*time.Second, func() bool {
		files, _ := filepath.Glob(filepath.Join(r.records, "result-"+framed+"-*.json"))
		return len(files) > 0
	}, "fake Claude completed the framed free turn")
	r.waitIdle(framed, 30*time.Second)
	if err := os.Remove(filepath.Join(r.records, "ratelimit-events.json")); err != nil {
		t.Fatal(err)
	}
	plain := r.worker("A8Unreported")
	r.mail(plain, "Observe free turn without usage windows")
	f.waitFor(60*time.Second, func() bool {
		files, _ := filepath.Glob(filepath.Join(r.records, "result-"+plain+"-*.json"))
		return len(files) > 0
	}, "fake Claude completed the unreported free turn")
	r.waitIdle(plain, 30*time.Second)
	// Preserve projection and native frame records alongside independent UI/CLI results.
	t.Logf("Usage fixture framed=%s unreported=%s reset=%d", framed, plain, reset)
	t.Run("CLI", func(t *testing.T) {
		table := f.must("members")
		t.Log(table)
		lines := strings.Split(strings.TrimSpace(table), "\n")
		// Preserve an actually empty middle cell; splitting whitespace would
		// incorrectly shift BRANCH into LIMITS.
		start, end := strings.Index(lines[0], "LIMITS"), strings.Index(lines[0], "BRANCH")
		if start < 0 || end <= start {
			t.Fatal("CLI has no bounded LIMITS column")
		}
		for _, name := range []string{"A8Frames", "A8Unreported"} {
			found := false
			for _, line := range lines[1:] {
				fields := strings.Fields(line)
				if len(fields) > 0 && fields[0] == name {
					if len(line) < end {
						t.Fatalf("truncated member row: %q", line)
					}
					found = true
					cell := strings.TrimSpace(line[start:end])
					if name == "A8Frames" {
						if !strings.Contains(cell, "5h 6% resets in ") || !strings.Contains(cell, "17% resets in ") {
							t.Errorf("CLI limits missing reported windows: %q", cell)
						}
					} else if cell != "" {
						t.Errorf("unreported CLI limits must be empty, got %q", cell)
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
	launcher := exec.Command(entry, "open")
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
	request := filepath.Join(f.root, "resume-browser.json")
	raw, _ := json.Marshal(map[string]any{"url": strings.TrimSpace(string(url)), "reset": reset, "weeklyReset": reset + 86400})
	os.WriteFile(request, raw, 0600)
	node := exec.Command("node", filepath.Join(f.repoRoot(), "acceptance/followup/autoresume-page.mjs"), request)
	node.Dir = f.project
	node.Env = append(append([]string{}, f.env...), "USAGE_PAGE_PLAYWRIGHT="+os.Getenv("USAGE_PAGE_PLAYWRIGHT"), "USAGE_PAGE_PAIRING_CODE="+pairingPattern.FindString(terminal.String()), "PLAYWRIGHT_BROWSERS_PATH="+os.Getenv("PLAYWRIGHT_BROWSERS_PATH"))
	out, err := node.CombinedOutput()
	t.Log(string(out))
	if err != nil {
		t.Errorf("Usage-window page: %v", err)
	}
}
