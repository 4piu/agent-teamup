//go:build linux

package runtime

import (
	"context"
	"encoding/json"
	"os"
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
