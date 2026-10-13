//go:build linux

package runtime

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/localruntime"
)

func TestStatusDoesNotClaimLiveDataFromUnreachableProcess(t *testing.T) {
	root := t.TempDir()
	selected, err := Init(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	paths, err := localruntime.ResolvePaths(selected.Root, selected.Binding.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	descriptor, err := localruntime.NewDescriptor(selected.Binding.ProjectID, paths.SocketPath, localruntime.StateReady)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(descriptor)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.DescriptorPath, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	status, err := GetStatus(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if status.State != "stale" || status.Reachable || status.LiveDataAvailable ||
		status.PID != os.Getpid() || status.ProcessStartTicks != descriptor.ProcessStartTicks ||
		status.Compatibility != "compatible" {
		t.Fatalf("unreachable status = %#v", status)
	}
}

func TestServerStderrLogReplacesASymlinkWithoutTouchingItsTarget(t *testing.T) {
	logDir := t.TempDir()
	target := filepath.Join(t.TempDir(), "unrelated.txt")
	if err := os.WriteFile(target, []byte("keep this unrelated file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(logDir, serverStderrLog)); err != nil {
		t.Fatal(err)
	}
	file, err := openServerStderr(logDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString("teamup: server child: a long reason " + strings.Repeat("é", 3000) + "\n"); err != nil {
		t.Fatal(err)
	}
	file.Close()
	if kept, _ := os.ReadFile(target); string(kept) != "keep this unrelated file" {
		t.Fatalf("symlink target changed: %q", kept)
	}
	info, err := os.Lstat(filepath.Join(logDir, serverStderrLog))
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		t.Fatalf("log = %v, %v", info, err)
	}
	// The whole last line comes back, without the child's own prefix.
	if got := serverStartupFailure(logDir); got != "server child: a long reason "+strings.Repeat("é", 3000) {
		t.Fatalf("failure line has %d bytes", len(got))
	}
}
