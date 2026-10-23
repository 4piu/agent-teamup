package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/localruntime"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
)

func TestSettingsDoesNotCallStaleDescriptorAbsent(t *testing.T) {
	selected, err := runtimecore.Init(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(selected.Root)
	paths, err := localruntime.ResolvePaths(selected.Root, selected.Binding.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	descriptor, err := localruntime.NewDescriptor(selected.Binding.ProjectID, paths.SocketPath, localruntime.StateReady)
	if err != nil {
		t.Fatal(err)
	}
	descriptor.ProcessStartTicks++
	data, _ := json.Marshal(descriptor)
	if err := os.WriteFile(paths.DescriptorPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := runSettings([]string{"--json"}, &stdout, &stderr)
	if code != ExitFailure || !strings.Contains(stdout.String(), `"server":"unknown"`) {
		t.Fatalf("stale descriptor reported as absence: exit=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
}

func TestProbeGetterCannotLabelDefaultAsSaved(t *testing.T) {
	selected, err := runtimecore.Init(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(selected.Root)
	if err := os.WriteFile(filepath.Join(selected.Root, ".teamup", "config.json"), []byte(`{"format_version":1,"on_demand":true,"dormant_probe_interval_ms":"bad"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := runServer([]string{"probe-interval"}, &stdout, &stderr)
	if code != ExitFailure || strings.Contains(stdout.String(), "Saved: 2s") {
		t.Fatalf("invalid interval silently defaulted: exit=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
}
