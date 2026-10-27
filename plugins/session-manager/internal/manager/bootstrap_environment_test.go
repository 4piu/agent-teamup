package manager

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

const (
	bootstrapServiceReportEnv = "TEAMUP_TEST_BOOTSTRAP_SERVICE_REPORT"
	bootstrapProbeReportEnv   = "TEAMUP_TEST_BOOTSTRAP_PROBE_REPORT"
	bootstrapPipeEnv          = "TEAMUP_TEST_BOOTSTRAP_PIPE"
)

// The service receives its bootstrap the way the plugin host gives it: a pipe
// on fd 3 named by TEAMUP_BOOTSTRAP_FD. A managed harness started through the
// real runtime launch path must see neither the variable nor that pipe.
func TestManagedHarnessDoesNotInheritServiceBootstrap(t *testing.T) {
	report := filepath.Join(t.TempDir(), "probe.txt")
	service := bootstrapTestCommand(t, "^TestBootstrapServiceHelper$", bootstrapServiceReportEnv+"="+report)
	if output, err := service.CombinedOutput(); err != nil {
		t.Fatalf("service helper: %v\n%s", err, output)
	}
	if got, err := os.ReadFile(report); err != nil || string(got) != "variable=unset pipe=closed" {
		t.Fatalf("managed harness inherited service bootstrap: %q, %v", got, err)
	}
}

// The probe must be able to see both leaks, or the test above proves nothing.
func TestBootstrapProbeDetectsInheritedBootstrap(t *testing.T) {
	report := filepath.Join(t.TempDir(), "probe.txt")
	probe := bootstrapTestCommand(t, "^$", bootstrapProbeReportEnv+"="+report)
	if output, err := probe.CombinedOutput(); err != nil {
		t.Fatalf("probe: %v\n%s", err, output)
	}
	if got, err := os.ReadFile(report); err != nil || string(got) != "variable=set pipe=open" {
		t.Fatalf("probe missed an inherited bootstrap: %q, %v", got, err)
	}
}

// bootstrapTestCommand re-executes this test binary with a valid bootstrap
// document on fd 3, as the plugin host starts the service.
func bootstrapTestCommand(t *testing.T, run string, mode string) *exec.Cmd {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reader.Close() })
	info, err := reader.Stat()
	if err != nil {
		t.Fatal(err)
	}
	pipe := fmt.Sprintf("pipe:[%d]", info.Sys().(*syscall.Stat_t).Ino)
	document := fmt.Sprintf(`{"protocol_version":%d,"project_id":"prj_0123456789abcdefghjkmnpqrs",
"socket_path":"@teamup-v1-u%d-prj_0123456789abcdefghjkmnpqrs","plugin_id":"teamup.session-manager",
"service_id":"svc_0123456789abcdefghjkmnpqrs","config_path":"/tmp/manager.json","data_path":"/tmp/manager-data","session_handle":"opaque-secret",
"expires_at":"2030-01-02T03:04:05Z","heartbeat_interval_ms":1000,"max_message_bytes":16384}`, teamup.ProtocolVersion, os.Geteuid())
	if _, err = writer.WriteString(document); err != nil {
		t.Fatal(err)
	}
	_ = writer.Close()
	command := exec.Command(os.Args[0], "-test.run="+run, "-test.count=1")
	command.Env = append(os.Environ(), teamup.BootstrapFDEnv+"=3", bootstrapPipeEnv+"="+pipe, mode)
	command.ExtraFiles = []*os.File{reader}
	return command
}

// TestBootstrapServiceHelper is the fake service: it reads its bootstrap as
// runService does, then builds a runtime from its own environment and starts
// the probe as the managed Claude harness.
func TestBootstrapServiceHelper(t *testing.T) {
	report := os.Getenv(bootstrapServiceReportEnv)
	if report == "" {
		return
	}
	if _, err := teamup.ReadBootstrap(); err != nil {
		t.Fatal(err)
	}
	if err := os.Setenv(bootstrapProbeReportEnv, report); err != nil {
		t.Fatal(err)
	}
	runtime := NewLocalClaudeRuntime(nil)
	profile := config.Profile{
		Adapter: config.ClaudeAdapterID, ClaudeBinary: os.Args[0], Workspace: t.TempDir(),
		Sandbox: "danger-full-access", ApprovalPolicy: "never",
	}
	controller, err := runtime.launch(authorizedContext(), profile, "00000000-0000-4000-8000-000000000001", false, "{}")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(authorizedContext(), 10*time.Second)
	defer cancel()
	defer func() { _ = controller.Close(ctx) }()
	for {
		if _, err := os.Stat(report); err == nil {
			return
		}
		if ctx.Err() != nil {
			t.Fatal("probe did not report")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// runBootstrapProbe reports what a harness child inherited. TestMain calls it
// before parsing the harness arguments. It looks for the bootstrap pipe by
// identity at any descriptor: fd 3 alone proves nothing, because the Go
// runtime opens its own files there when nothing was inherited.
func runBootstrapProbe(report string) int {
	pipe := os.Getenv(bootstrapPipeEnv)
	descriptor := "closed"
	entries, err := os.ReadDir("/proc/self/fd")
	if pipe == "" || err != nil {
		return 1
	}
	for _, entry := range entries {
		if target, err := os.Readlink(filepath.Join("/proc/self/fd", entry.Name())); err == nil && target == pipe {
			descriptor = "open"
		}
	}
	variable := "unset"
	if _, present := os.LookupEnv(teamup.BootstrapFDEnv); present {
		variable = "set"
	}
	// Write then rename so the service never observes a partial report.
	partial := report + ".partial"
	if os.WriteFile(partial, []byte("variable="+variable+" pipe="+descriptor), 0o600) != nil || os.Rename(partial, report) != nil {
		return 1
	}
	return 0
}
