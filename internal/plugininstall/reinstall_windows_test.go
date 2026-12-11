package plugininstall

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/4piu/agent-teamup/internal/toolchain"
)

// A file the bundle shares with another name keeps that name's read-only mark
// and bytes when the bundle is repaired.
func TestReinstallKeepsReadOnlyMarkOfOutsideHardLink(t *testing.T) {
	root := testProject(t)
	bundle := testBundle(t, "1.0.0")
	selected, err := InstallLocal(context.Background(), root, bundle)
	if err != nil {
		t.Fatal(err)
	}
	published := filepath.Dir(selected.ManifestPath)
	managed := filepath.Join(published, toolchain.ProgramName("fixture-service"))
	outside := filepath.Join(t.TempDir(), "kept")
	if err := os.Link(managed, outside); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}
	keptBytes, err := os.ReadFile(outside)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(outside, 0o444); err != nil {
		t.Fatal(err)
	}
	// Drift in another file makes the next install repair the bundle.
	notices := filepath.Join(published, "THIRD_PARTY_NOTICES.txt")
	if err := os.Chmod(notices, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(notices, []byte("edited"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallLocal(context.Background(), root, bundle); err != nil {
		t.Fatalf("repair failed: %v", err)
	}
	info, err := os.Stat(outside)
	if err != nil || info.Mode().Perm()&0o200 != 0 {
		t.Fatalf("outside name lost its read-only mark: %v, %v", info, err)
	}
	if got, err := os.ReadFile(outside); err != nil || string(got) != string(keptBytes) {
		t.Fatalf("outside bytes changed: %q, %v", got, err)
	}
}
