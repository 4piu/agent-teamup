//go:build linux

package conformance

import (
	"bytes"
	"crypto/sha256"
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
		`TEAMUP_R7D_RUNNER_SHA256=$(sha256sum "$TEAMUP_R7D_RUNNER"`,
		`"$repo/scripts/install.sh" local --project "$TEAMUP_R7D_PROJECT" --binary "$TEAMUP_R7D_SOURCE_BIN"`,
		`run_teamup plugin select "$TEAMUP_R7D_PLUGIN_DIR/manifest.json"`,
		`run_teamup plugin remove "$plugin_id"`,
		`printf '  %s agent %q\n' "$TEAMUP_R7D_RUNNER" "$TEAMUP_R7D_ROOT"`,
		`-u TEAMUP_R7D_DISCORD_TOKEN_FILE`,
		`phase ROOT bridge-restart|server-restart|idle-cycle|bridge-disable`,
		`stamp=$(date -u +%Y%m%dT%H%M%S%NZ)`,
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
	pin := bytes.Index(script, []byte(`"$repo/scripts/install.sh" local --project "$TEAMUP_R7D_PROJECT" --binary "$TEAMUP_R7D_SOURCE_BIN"`))
	install := bytes.Index(script, []byte(`run_teamup connector "$TEAMUP_R7D_AGENT_CONNECTOR" install`))
	start := bytes.Index(script, []byte("run_teamup server up -d"))
	if pin < 0 || install < 0 || start < 0 || pin >= install || install >= start {
		t.Fatalf("project pin and connector install must precede first server start: pin=%d connector=%d start=%d", pin, install, start)
	}
	command := exec.Command("bash", "-n", path)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("live runner syntax: %v\n%s", err, output)
	}

	documentation, err := os.ReadFile(filepath.Join(repository, "dev-notes", "archive", "implementation", "27-r7d-discord-live-evidence.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, required := range []string{
		"TEAMUP_R7D_AGENT_CONNECTOR=codex|copilot",
		"ROOT/bin/r7d-discord-live-gate agent ROOT",
		"phase ROOT bridge-restart",
		"phase ROOT server-restart",
		"phase ROOT idle-cycle",
		"phase ROOT bridge-disable",
		"Exit the disposable Codex/Copilot conversation first",
	} {
		if !strings.Contains(string(documentation), required) {
			t.Errorf("live evidence guide is missing %q", required)
		}
	}
}

func TestR7DLiveRunnerRefusesPurgeFromInsideDisposableRoot(t *testing.T) {
	repository := gitOutput(t, "rev-parse", "--show-toplevel")
	sourceRunner := filepath.Join(repository, "dev-notes", "probes", "r7d_discord_live_gate.sh")
	root := filepath.Join(t.TempDir(), "teamup-live.[literal-path]")
	project := filepath.Join(root, "project")
	pluginDirectory := filepath.Join(root, "plugin")
	sourceTeamup := filepath.Join(root, "bin", "teamup-core")
	teamup := filepath.Join(project, ".teamup", "bin", "teamup-core")
	runner := filepath.Join(root, "bin", "r7d-discord-live-gate")
	evidence := filepath.Join(root, "evidence.md")

	for _, directory := range []string{
		project, pluginDirectory, filepath.Dir(sourceTeamup), filepath.Dir(teamup), filepath.Join(root, "home"),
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
	runnerData, err := os.ReadFile(sourceRunner)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(runner, runnerData, 0o700); err != nil {
		t.Fatal(err)
	}
	runnerDigest := fmt.Sprintf("%x", sha256.Sum256(runnerData))
	if err := os.WriteFile(evidence, []byte("# test evidence\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	context := fmt.Sprintf(`TEAMUP_R7D_ROOT=%q
TEAMUP_R7D_PROJECT=%q
TEAMUP_R7D_SOURCE_BIN=%q
TEAMUP_R7D_TEAMUP_BIN=%q
TEAMUP_R7D_RUNNER=%q
TEAMUP_R7D_RUNNER_SHA256=%q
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
`, root, project, sourceTeamup, teamup, runner, runnerDigest, pluginDirectory, filepath.Join(root, "config.json"), evidence,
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

func TestR7DLiveRunnerNamedPhasesUsePreparedEnvironment(t *testing.T) {
	repository := gitOutput(t, "rev-parse", "--show-toplevel")
	sourceRunner := filepath.Join(repository, "dev-notes", "probes", "r7d_discord_live_gate.sh")
	root := filepath.Join(t.TempDir(), "teamup-r7d-phases")
	project := filepath.Join(root, "project")
	pluginDirectory := filepath.Join(root, "plugin")
	sourceTeamup := filepath.Join(root, "bin", "teamup-core")
	teamup := filepath.Join(project, ".teamup", "bin", "teamup-core")
	runner := filepath.Join(root, "bin", "r7d-discord-live-gate")
	evidence := filepath.Join(root, "evidence.md")
	logPath := filepath.Join(root, "teamup-calls.log")

	for _, directory := range []string{
		project, pluginDirectory, filepath.Dir(sourceTeamup), filepath.Dir(teamup), filepath.Join(root, "home"),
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
	fakeTeamup := `#!/bin/sh
printf '%s\n' "$*" >>"$TEAMUP_R7D_TEST_LOG"
if [ "$1 $2" = "service operations" ]; then
  printf '%s\n' '{"availability":"ready"}'
elif [ "$1 $2 $3" = "server status --json" ]; then
  printf '%s\n' '{"state":"not_running"}'
else
  printf '%s\n' '{}'
fi
`
	if err := os.WriteFile(teamup, []byte(fakeTeamup), 0o700); err != nil {
		t.Fatal(err)
	}
	runnerData, err := os.ReadFile(sourceRunner)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(runner, runnerData, 0o700); err != nil {
		t.Fatal(err)
	}
	runnerDigest := fmt.Sprintf("%x", sha256.Sum256(runnerData))
	if err := os.WriteFile(evidence, []byte("# test evidence\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	context := fmt.Sprintf(`TEAMUP_R7D_ROOT=%q
TEAMUP_R7D_PROJECT=%q
TEAMUP_R7D_SOURCE_BIN=%q
TEAMUP_R7D_TEAMUP_BIN=%q
TEAMUP_R7D_RUNNER=%q
TEAMUP_R7D_RUNNER_SHA256=%q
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
`, root, project, sourceTeamup, teamup, runner, runnerDigest, pluginDirectory, filepath.Join(root, "config.json"), evidence,
		filepath.Join(root, "home"), filepath.Join(root, "xdg", "config"),
		filepath.Join(root, "xdg", "data"), filepath.Join(root, "xdg", "state"),
		filepath.Join(root, "xdg", "cache"), filepath.Join(root, "xdg", "runtime"))
	if err := os.WriteFile(filepath.Join(root, "context.env"), []byte(context), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, phase := range []string{"bridge-restart", "server-restart", "idle-cycle", "bridge-disable"} {
		command := exec.Command(runner, "phase", root, phase)
		command.Env = append(os.Environ(), "TEAMUP_R7D_TEST_LOG="+logPath)
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("phase %s: %v\n%s", phase, err, output)
		}
	}
	calls, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	wantCalls := `plugin status teamup.discord-bridge --json
plugin restart teamup.discord-bridge --json
service operations teamup.discord-bridge --json
plugin status teamup.discord-bridge --json
server down
server up -d
service operations teamup.discord-bridge --json
server status --json
server down
server ensure --json
service operations teamup.discord-bridge --json
server status --json
server up -d
service operations teamup.discord-bridge --json
server status --json
plugin disable teamup.discord-bridge --json
plugin status teamup.discord-bridge --json
`
	if string(calls) != wantCalls {
		t.Errorf("named lifecycle phase command order:\n%s\nwant:\n%s", calls, wantCalls)
	}
	evidenceData, err := os.ReadFile(evidence)
	if err != nil {
		t.Fatal(err)
	}
	for _, heading := range []string{
		"## Explicit bridge restart",
		"## Server start after explicit restart",
		"## On-demand idle shutdown completed",
		"## Explicit bridge disable",
	} {
		if !bytes.Contains(evidenceData, []byte(heading)) {
			t.Errorf("named lifecycle phase did not record %q", heading)
		}
	}
}
