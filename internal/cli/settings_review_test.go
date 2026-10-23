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

func TestSettingsDoesNotCallInvalidDescriptorAbsent(t *testing.T) {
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
	descriptor.InstanceNonce = "invalid"
	data, _ := json.Marshal(descriptor)
	if err := os.WriteFile(paths.DescriptorPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := runSettings([]string{"--json"}, &stdout, &stderr)
	if code != ExitFailure || !strings.Contains(stdout.String(), `"server":"unknown"`) {
		t.Fatalf("invalid descriptor reported as absence: exit=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
}

func TestIdleTimeoutDoesNotCallInvalidDescriptorAbsent(t *testing.T) {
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
	descriptor.InstanceNonce = "invalid"
	data, _ := json.Marshal(descriptor)
	if err := os.WriteFile(paths.DescriptorPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := runServer([]string{"idle-timeout"}, &stdout, &stderr)
	if code != ExitFailure || !strings.Contains(stderr.String(), "Can't reach the running server") || strings.Contains(stdout.String(), "Saved:") {
		t.Fatalf("invalid descriptor reported as absence: exit=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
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

func TestUnknownOnDemandIsOmittedWithWarning(t *testing.T) {
	status := runtimecore.Status{
		ProjectID: "prj_test", State: "not_running", Compatibility: "unknown",
		OnDemand: true, OnDemandUnknown: true, LifecycleWarning: "open project config: permission denied",
	}
	var stdout, stderr bytes.Buffer
	if !writeServerStatus(&stdout, &stderr, status, false) {
		t.Fatal("status write failed")
	}
	writeDownFooter(&stdout, status)
	if strings.Contains(stdout.String(), "On-demand") || strings.Contains(stdout.String(), "next Teamup use") {
		t.Fatalf("unknown lifecycle value was presented: %s", stdout.String())
	}
	if got := stderr.String(); got != "teamup: warning: open project config: permission denied\n" {
		t.Fatalf("warning = %q", got)
	}

	stdout.Reset()
	stderr.Reset()
	if !writeServerStatus(&stdout, &stderr, status, true) {
		t.Fatal("JSON status write failed")
	}
	if strings.Contains(stdout.String(), `"on_demand"`) || !strings.Contains(stdout.String(), `"state":"not_running"`) {
		t.Fatalf("JSON status = %s", stdout.String())
	}
}
