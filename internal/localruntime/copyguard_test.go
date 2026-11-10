//go:build linux

package localruntime

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCopyguardDescriptorIdentityWire(t *testing.T) {
	paths := testRuntimePaths(t, 0x71)
	descriptor, err := NewDescriptor(paths.ProjectRoot, paths.ProjectID, paths.SocketPath, StateReady)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(descriptor)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]any
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	if wire["protocol_version"] != float64(2) {
		t.Fatalf("protocol = %v, want 2", wire["protocol_version"])
	}
	for _, field := range []string{"project_root", "project_root_device", "project_root_inode"} {
		if _, ok := wire[field]; !ok {
			t.Errorf("missing %s", field)
		}
	}
}

func TestCopyguardRootComparison(t *testing.T) {
	root := t.TempDir()
	device, inode, err := RootFileIdentity(root)
	if err != nil {
		t.Fatal(err)
	}
	other := t.TempDir()
	for _, stopping := range []bool{false, true} {
		if err := CheckProjectRoot(root, root, device, inode, stopping); err != nil {
			t.Fatal(err)
		}
		err := CheckProjectRoot(other, root, device, inode, stopping)
		want := "Another copy of this room is running from " + root + ". Stop it there with teamup server down before using this copy."
		if err == nil || err.Error() != want {
			t.Fatalf("copy: %v, want %s", err, want)
		}
	}
	moved := filepath.Join(t.TempDir(), "moved")
	if err := os.Rename(root, moved); err != nil {
		t.Fatal(err)
	}
	if err := CheckProjectRoot(moved, root, device, inode, true); err != nil {
		t.Fatal(err)
	}
	err = CheckProjectRoot(moved, root, device, inode, false)
	want := "This room's folder was moved from " + root + " while its server ran. Stop it with teamup server down, then use it again."
	if err == nil || err.Error() != want {
		t.Fatalf("moved: %v, want %s", err, want)
	}
}

func TestCopyguardOldProtocolIncompatible(t *testing.T) {
	descriptor := testDescriptor(t, 0x72)
	descriptor.ProtocolVersion = 1
	if err := descriptor.Validate(); !errors.Is(err, ErrIncompatibleVersion) {
		t.Fatalf("old descriptor: %v", err)
	}
	descriptor.ProtocolVersion = ProtocolVersion
	health := HealthIdentity{ProtocolVersion: 1, ProjectID: descriptor.ProjectID, InstanceNonce: descriptor.InstanceNonce, ProjectRoot: descriptor.ProjectRoot, ProjectRootDevice: descriptor.ProjectRootDevice, ProjectRootInode: descriptor.ProjectRootInode}
	if err := ValidateHealthIdentity(descriptor, health); err == nil {
		t.Fatal("old health accepted")
	}
	raw, err := json.Marshal(descriptor)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"project_root", "project_root_device", "project_root_inode"} {
		var wire map[string]any
		if err := json.Unmarshal(raw, &wire); err != nil {
			t.Fatal(err)
		}
		delete(wire, field)
		incomplete, _ := json.Marshal(wire)
		if _, err := DecodeDescriptor(strings.NewReader(string(incomplete))); err == nil {
			t.Fatalf("missing %s accepted", field)
		}
	}
}
