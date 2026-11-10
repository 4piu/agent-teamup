//go:build linux

package localruntime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestDefaultReadinessTimeout(t *testing.T) {
	if DefaultReadinessTimeout != 10*time.Second {
		t.Fatalf("readiness timeout = %s, want 10s", DefaultReadinessTimeout)
	}
}

func TestInstanceNonceDeterministicReader(t *testing.T) {
	nonce, err := newInstanceNonceFrom(bytes.NewReader(bytes.Repeat([]byte{0xab}, 16)))
	if err != nil {
		t.Fatal(err)
	}
	if nonce != strings.Repeat("ab", 16) {
		t.Fatalf("nonce = %q", nonce)
	}
}

func TestActivatorPublishesAndReadsStrictDescriptor(t *testing.T) {
	paths := testRuntimePaths(t, 0x51)
	lock, err := AcquireLifecycleLock(context.Background(), paths.LifecycleLock)
	if err != nil {
		t.Fatal(err)
	}
	activator, err := NewActivator(paths, lock)
	if err != nil {
		t.Fatal(err)
	}
	descriptor, err := NewDescriptor(paths.ProjectRoot, paths.ProjectID, paths.SocketPath, StateStarting)
	if err != nil {
		t.Fatal(err)
	}
	if err := activator.Publish(descriptor); err != nil {
		t.Fatal(err)
	}
	assertMode(t, paths.DescriptorPath, 0o600)
	got, err := ReadDescriptor(paths.DescriptorPath)
	if err != nil {
		t.Fatal(err)
	}
	if got != descriptor {
		t.Fatalf("descriptor = %#v, want %#v", got, descriptor)
	}
	if err := ValidateLiveProcess(got); err != nil {
		t.Fatal(err)
	}
	if err := activator.Release(); err != nil {
		t.Fatal(err)
	}
	if err := activator.Publish(descriptor); err == nil {
		t.Fatal("released activator published descriptor")
	}
}

func TestDescriptorStrictJSONAndUnsafeFiles(t *testing.T) {
	valid := testDescriptor(t, 0x52)
	encoded, err := json.Marshal(valid)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		data string
	}{
		{name: "unknown", data: strings.TrimSuffix(string(encoded), "}") + `,"extra":true}`},
		{name: "duplicate", data: strings.TrimSuffix(string(encoded), "}") + fmt.Sprintf(`,"project_id":%q}`, valid.ProjectID)},
		{name: "trailing", data: string(encoded) + ` {}`},
		{name: "missing", data: `{"format_version":1}`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := DecodeDescriptor(strings.NewReader(test.data)); err == nil {
				t.Fatal("invalid descriptor accepted")
			}
		})
	}

	path := filepath.Join(t.TempDir(), "runtime.json")
	if err := os.WriteFile(path, encoded, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadDescriptor(path); err == nil {
		t.Fatal("unsafe descriptor permissions accepted")
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "runtime.json")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadDescriptor(link); err == nil {
		t.Fatal("symlink descriptor accepted")
	}
}

func TestStaleDescriptorPIDStartMismatch(t *testing.T) {
	descriptor := testDescriptor(t, 0x53)
	descriptor.ProcessStartTicks++
	if err := ValidateLiveProcess(descriptor); err == nil || !strings.Contains(err.Error(), "stale descriptor") {
		t.Fatalf("mismatch error = %v", err)
	}
}

func TestInspectLiveProcessPreservesProcessStatEvidence(t *testing.T) {
	descriptor := testDescriptor(t, 0x57)
	for _, injected := range []error{syscall.EACCES, syscall.EIO} {
		calls := 0
		state, err := inspectLiveProcessWith(descriptor, func(int) (uint64, error) {
			calls++
			return 0, injected
		})
		if state != LiveProcessUnknown || !errors.Is(err, injected) || calls != 1 {
			t.Fatalf("injected %v => state=%v err=%v calls=%d; want unknown preserving one observation", injected, state, err, calls)
		}
	}
	state, err := inspectLiveProcessWith(descriptor, func(int) (uint64, error) { return 0, os.ErrNotExist })
	if state != LiveProcessAbsent || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ENOENT => state=%v err=%v; want absent preserving error", state, err)
	}
	state, err = inspectLiveProcessWith(descriptor, func(int) (uint64, error) { return descriptor.ProcessStartTicks + 1, nil })
	if state != LiveProcessAbsent || err == nil {
		t.Fatalf("tick mismatch => state=%v err=%v; want absent with legacy error", state, err)
	}
}

func TestDescriptorMetadataRejectsWrongOwnerAndAccess(t *testing.T) {
	base := syscall.Stat_t{Mode: syscall.S_IFREG | 0o600, Uid: 1000}
	if err := validateDescriptorMetadata(&base, 1000); err != nil {
		t.Fatalf("secure metadata rejected: %v", err)
	}
	wrongOwner := base
	wrongOwner.Uid = 1001
	if err := validateDescriptorMetadata(&wrongOwner, 1000); err == nil {
		t.Fatal("wrong descriptor owner accepted")
	}
	unsafeMode := base
	unsafeMode.Mode = syscall.S_IFREG | 0o640
	if err := validateDescriptorMetadata(&unsafeMode, 1000); err == nil {
		t.Fatal("group-readable descriptor accepted")
	}
}

func TestHealthIdentityValidation(t *testing.T) {
	descriptor := testDescriptor(t, 0x54)
	health := HealthIdentity{
		ProjectRoot: descriptor.ProjectRoot, ProjectRootDevice: descriptor.ProjectRootDevice, ProjectRootInode: descriptor.ProjectRootInode,
		ProtocolVersion: descriptor.ProtocolVersion,
		ProjectID:       descriptor.ProjectID,
		InstanceNonce:   descriptor.InstanceNonce,
	}
	if err := ValidateHealthIdentity(descriptor, health); err != nil {
		t.Fatal(err)
	}
	health.InstanceNonce = strings.Repeat("0", 32)
	if err := ValidateHealthIdentity(descriptor, health); err == nil {
		t.Fatal("mismatched health identity accepted")
	}
}

func TestActivatorRejectsUnrelatedLock(t *testing.T) {
	paths := testRuntimePaths(t, 0x56)
	lock, err := AcquireLifecycleLock(context.Background(), filepath.Join(paths.RuntimeDir, "other.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	if _, err := NewActivator(paths, lock); err == nil {
		t.Fatal("activator accepted an unrelated lifecycle lock")
	}
}

func TestDescriptorReadersNeverObservePartialPublication(t *testing.T) {
	paths := testRuntimePaths(t, 0x55)
	lock, err := AcquireLifecycleLock(context.Background(), paths.LifecycleLock)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	activator, err := NewActivator(paths, lock)
	if err != nil {
		t.Fatal(err)
	}
	descriptor := testDescriptorForPaths(t, paths)
	if err := activator.Publish(descriptor); err != nil {
		t.Fatal(err)
	}

	errorsFound := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 100 {
			if _, err := ReadDescriptor(paths.DescriptorPath); err != nil {
				errorsFound <- err
				return
			}
		}
	}()
	for index := range 100 {
		if index%2 == 0 {
			descriptor.State = StateReady
		} else {
			descriptor.State = StateStarting
		}
		if err := activator.Publish(descriptor); err != nil {
			t.Fatal(err)
		}
	}
	<-done
	select {
	case err := <-errorsFound:
		t.Fatalf("reader observed partial descriptor: %v", err)
	default:
	}
}

func testRuntimePaths(t *testing.T, value byte) Paths {
	t.Helper()
	id := testProjectID(t, value)
	paths, err := ResolvePaths(testProjectRoot(t, id), id)
	if err != nil {
		t.Fatal(err)
	}
	return paths
}

func testDescriptor(t *testing.T, value byte) Descriptor {
	t.Helper()
	paths := testRuntimePaths(t, value)
	return testDescriptorForPaths(t, paths)
}

func testDescriptorForPaths(t *testing.T, paths Paths) Descriptor {
	t.Helper()
	descriptor, err := NewDescriptor(paths.ProjectRoot, paths.ProjectID, paths.SocketPath, StateReady)
	if err != nil {
		t.Fatal(err)
	}
	return descriptor
}
