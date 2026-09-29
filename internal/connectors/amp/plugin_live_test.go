package amp

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLivePinnedAmpLoadsProjectPluginModelFree(t *testing.T) {
	if os.Getenv("TEAMUP_RUN_AMP_PLUGIN_LIVE") != "1" {
		t.Skip("set TEAMUP_RUN_AMP_PLUGIN_LIVE=1 to run the exact model-free Amp plugin gate")
	}
	binary := os.Getenv("TEAMUP_AMP_BINARY")
	if binary == "" {
		binary = "amp"
	}
	resolved, err := exec.LookPath(binary)
	if err != nil {
		t.Fatal(err)
	}
	resolved, err = filepath.Abs(resolved)
	if err != nil {
		t.Fatal(err)
	}
	root, profile := filepath.Clean(t.TempDir()), filepath.Clean(t.TempDir())
	plan, err := PlanBootstrap(root, "/bin/true", "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	if err = ApplyBootstrap(root, plan); err != nil {
		t.Fatal(err)
	}
	environment := append(os.Environ(),
		"HOME="+profile,
		"XDG_CONFIG_HOME="+filepath.Join(profile, "config"),
		"XDG_DATA_HOME="+filepath.Join(profile, "data"),
		"XDG_CACHE_HOME="+filepath.Join(profile, "cache"),
	)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	version := exec.CommandContext(ctx, resolved, "version")
	version.Dir, version.Env = root, environment
	versionOutput, err := version.CombinedOutput()
	if err != nil || !strings.HasPrefix(strings.TrimSpace(string(versionOutput)), PinnedVersion+" ") {
		t.Fatalf("version=%q err=%v", versionOutput, err)
	}
	command := exec.CommandContext(ctx, resolved, "plugins", "exec", plan.Changes[0].Path, "tool.result", "--data", `{"toolUseID":"fixture","tool":"fixture","input":{},"status":"done","thread":{"id":"T-f9941a55-3765-421e-972f-05dc1138c3a3"}}`)
	command.Dir, command.Env = root, environment
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("plugin execution failed: %v\n%s", err, output)
	}
}
