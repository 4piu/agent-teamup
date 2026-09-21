//go:build linux

package conformance

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestR7DLiveRunnerPreservesEvidenceAndAgentIsolation(t *testing.T) {
	repository := gitOutput(t, "rev-parse", "--show-toplevel")
	path := filepath.Join(repository, "dev-notes", "probes", "r7d_discord_live_gate.sh")
	script, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, required := range []string{
		"TEAMUP_R7D_AGENT_CONNECTOR",
		"status --porcelain=v1 --untracked-files=all",
		`run_teamup connector "$TEAMUP_R7D_AGENT_CONNECTOR" install`,
		`grep -Fq -- "$TEAMUP_R7D_TEAMUP_BIN" "$connector_config"`,
		`HOME="$provider_home" CODEX_HOME="$provider_state"`,
		`HOME="$provider_home" COPILOT_HOME="$provider_state"`,
		`runner=$(realpath -e -- "${BASH_SOURCE[0]}")`,
		`temp_parent=$(realpath -e -- /tmp)`,
		`TEAMUP_R7D_PREPARE_DONE=0`,
		`if ((TEAMUP_R7D_PREPARE_DONE == 0))`,
		`printf '  %s agent %q\n' "$runner" "$TEAMUP_R7D_ROOT"`,
		`executable_is_live "$TEAMUP_R7D_TEAMUP_BIN"`,
		`root_has_live_cwd "$root"`,
	} {
		if !bytes.Contains(script, []byte(required)) {
			t.Errorf("live runner is missing contract fragment %q", required)
		}
	}
	if bytes.Contains(script, []byte("pgrep -f")) {
		t.Error("live runner must compare executable paths literally, not as pgrep regular expressions")
	}
	install := bytes.Index(script, []byte(`run_teamup connector "$TEAMUP_R7D_AGENT_CONNECTOR" install`))
	start := bytes.Index(script, []byte("run_teamup server up -d"))
	if install < 0 || start < 0 || install >= start {
		t.Fatalf("connector install must precede first server start: install=%d start=%d", install, start)
	}
	command := exec.Command("bash", "-n", path)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("live runner syntax: %v\n%s", err, output)
	}

	documentation, err := os.ReadFile(filepath.Join(repository, "dev-notes", "implementation", "27-r7d-discord-live-evidence.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, required := range []string{
		"TEAMUP_R7D_AGENT_CONNECTOR=codex|copilot",
		"r7d_discord_live_gate.sh agent ROOT",
		"Exit the disposable Codex/Copilot conversation first",
	} {
		if !strings.Contains(string(documentation), required) {
			t.Errorf("live evidence guide is missing %q", required)
		}
	}
}

func TestR7DLiveRunnerRefusesPurgeFromInsideDisposableRoot(t *testing.T) {
	repository := gitOutput(t, "rev-parse", "--show-toplevel")
	runner := filepath.Join(repository, "dev-notes", "probes", "r7d_discord_live_gate.sh")
	root := filepath.Join(t.TempDir(), "teamup-live.[literal-path]")
	project := filepath.Join(root, "project")
	pluginDirectory := filepath.Join(root, "plugin")
	teamup := filepath.Join(root, "bin", "teamup")
	evidence := filepath.Join(root, "evidence.md")

	for _, directory := range []string{
		project, pluginDirectory, filepath.Dir(teamup), filepath.Join(root, "home"),
		filepath.Join(root, "xdg", "config"), filepath.Join(root, "xdg", "data"),
		filepath.Join(root, "xdg", "state"), filepath.Join(root, "xdg", "cache"),
		filepath.Join(root, "xdg", "runtime"),
	} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, ".teamup-r7d-live-owned"), []byte("teamup-r7d-discord-live-v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(teamup, []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(evidence, []byte("# test evidence\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	context := fmt.Sprintf(`TEAMUP_R7D_ROOT=%q
TEAMUP_R7D_PROJECT=%q
TEAMUP_R7D_TEAMUP_BIN=%q
TEAMUP_R7D_PLUGIN_DIR=%q
TEAMUP_R7D_CONFIG=%q
TEAMUP_R7D_EVIDENCE=%q
TEAMUP_R7D_AGENT_CONNECTOR=codex
TEAMUP_R7D_HOME=%q
TEAMUP_R7D_XDG_CONFIG=%q
TEAMUP_R7D_XDG_DATA=%q
TEAMUP_R7D_XDG_STATE=%q
TEAMUP_R7D_XDG_CACHE=%q
TEAMUP_R7D_XDG_RUNTIME=%q
`, root, project, teamup, pluginDirectory, filepath.Join(root, "config.json"), evidence,
		filepath.Join(root, "home"), filepath.Join(root, "xdg", "config"),
		filepath.Join(root, "xdg", "data"), filepath.Join(root, "xdg", "state"),
		filepath.Join(root, "xdg", "cache"), filepath.Join(root, "xdg", "runtime"))
	if err := os.WriteFile(filepath.Join(root, "context.env"), []byte(context), 0o600); err != nil {
		t.Fatal(err)
	}

	command := exec.Command("bash", "-c", `cd "$1" && exec "$2" cleanup "$1" --purge`, "r7d-cwd-test", root, runner)
	output, err := command.CombinedOutput()
	if err == nil {
		t.Fatalf("cleanup unexpectedly purged its own working directory:\n%s", output)
	}
	if !bytes.Contains(output, []byte("a process still has its working directory inside the disposable root")) {
		t.Fatalf("cleanup returned the wrong refusal:\n%s", output)
	}
	if _, err := os.Stat(root); err != nil {
		t.Fatalf("cleanup did not retain the guarded root: %v", err)
	}
}
