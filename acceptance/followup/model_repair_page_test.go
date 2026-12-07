//go:build acceptance && workerhost

package followup

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Shipping Web UI, real scratch room, pinned browser container. The page makes
// the model change; Go checks that it stayed needs_you, then presses Start.
func modelRepairRepairPage(t *testing.T, h *managedRealHost, member, previous, model, expectedReason string) {
	t.Helper()
	f := h.f
	bundle := filepath.Join(f.root, "model-repair-web")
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
	bin := filepath.Join(f.root, "browser-bin")
	if err := os.MkdirAll(bin, 0700); err != nil {
		t.Fatal(err)
	}
	urlFile := filepath.Join(f.root, "browser-url")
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
	f.waitFor(15*time.Second, func() bool {
		raw, err := os.ReadFile(urlFile)
		return err == nil && len(raw) > 0 && pairingPattern.MatchString(terminal.String())
	}, "scratch shipping web UI")
	rawURL, _ := os.ReadFile(urlFile)
	request := filepath.Join(f.root, "page-request.json")
	raw, _ := json.Marshal(map[string]any{"url": strings.TrimSpace(string(rawURL)), "code": pairingPattern.FindString(terminal.String()), "name": "model-repair-opencode", "member": member, "model": model, "previous": previous, "expectedReason": expectedReason, "output": f.root})
	if err := os.WriteFile(request, raw, 0600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(request) })
	var pkg struct {
		DevDependencies map[string]string `json:"devDependencies"`
	}
	raw, err := os.ReadFile(filepath.Join(f.repoRoot(), "plugins/webui/package.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(raw, &pkg); err != nil {
		t.Fatal(err)
	}
	image := "mcr.microsoft.com/playwright:v" + pkg.DevDependencies["@playwright/test"] + "-noble"
	deps, err := filepath.EvalSymlinks(filepath.Join(f.repoRoot(), "plugins/webui/node_modules"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("docker", "run", "--rm", "--network=host", "--memory=2g", "--cpus=2", "--shm-size=512m", "-v", f.repoRoot()+":/work:ro", "-v", deps+":/work/plugins/webui/node_modules:ro", "-v", f.root+":"+f.root, "-w", "/work/plugins/webui", image, "node", "browser-tests/model-repair-journey.mjs", request)
	out, err := cmd.CombinedOutput()
	_ = os.WriteFile(filepath.Join(f.root, "page-browser.log"), out, 0600)
	if err != nil {
		t.Fatalf("real page: %v\n%s", err, out)
	}
	// Erase the transient pairing code from retained fixture input.
	_ = os.Remove(request)
}
