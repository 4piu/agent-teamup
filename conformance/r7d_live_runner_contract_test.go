//go:build linux

package conformance

import (
	"bytes"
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
		`pgrep -f -- "$TEAMUP_R7D_TEAMUP_BIN"`,
		`root_has_live_cwd "$root"`,
	} {
		if !bytes.Contains(script, []byte(required)) {
			t.Errorf("live runner is missing contract fragment %q", required)
		}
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
