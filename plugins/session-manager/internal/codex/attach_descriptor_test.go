//go:build linux || darwin

package codex

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const attachTestBinding = "bnd_000102030405060708090a0b0c0d0e0f"

func TestAttachRegistryPublishesLoadsAndRemovesWithProcess(t *testing.T) {
	stateDirectory := privateDir(t)
	registry, err := NewAttachRegistry(filepath.Join(stateDirectory, "manager.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	socketDirectory := privateDir(t)
	listener, socketPath := attachSocket(t, socketDirectory)
	defer listener.Close()
	binary := attachExecutable(t, stateDirectory)
	workspace := privateDir(t)
	processDone := make(chan struct{})
	lease, err := registry.Publish(attachTestBinding, socketPath, binary, PinnedVersion, workspace, processDone)
	if err != nil {
		t.Fatal(err)
	}
	descriptor, err := registry.Load(attachTestBinding)
	if err != nil {
		t.Fatal(err)
	}
	if descriptor.BindingID != attachTestBinding || descriptor.SocketPath != socketPath || descriptor.CodexBinary != binary ||
		descriptor.CodexVersion != PinnedVersion || descriptor.Workspace != workspace || descriptor.Generation == "" {
		t.Fatalf("descriptor=%+v", descriptor)
	}
	rootInfo, err := os.Stat(registry.root)
	if err != nil {
		t.Fatalf("stat registry: %v", err)
	}
	if rootInfo.Mode().Perm() != 0o700 {
		t.Fatalf("registry mode=%v", rootInfo.Mode())
	}
	descriptorInfo, err := os.Stat(registry.descriptorPath(attachTestBinding))
	if err != nil {
		t.Fatalf("stat descriptor: %v", err)
	}
	if descriptorInfo.Mode().Perm() != 0o600 {
		t.Fatalf("descriptor mode=%v", descriptorInfo.Mode())
	}
	for path, mode := range map[string]os.FileMode{registry.root: 0o755, registry.descriptorPath(attachTestBinding): 0o644} {
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
	}
	if current, err := registry.Load(attachTestBinding); err != nil || current != descriptor {
		t.Fatalf("load after changing registry permissions = %+v, %v", current, err)
	}
	if err = os.Remove(binary); err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(workspace); err != nil {
		t.Fatal(err)
	}
	close(processDone)
	if !waitForAttachCondition(time.Second, func() bool {
		_, statErr := os.Lstat(registry.descriptorPath(attachTestBinding))
		return errors.Is(statErr, os.ErrNotExist)
	}) {
		t.Fatal("descriptor survived process completion")
	}
	if err = lease.Close(); err != nil {
		t.Fatalf("repeated lease close: %v", err)
	}
}

func TestAttachRegistryRefusesLiveReplacementAndStaleSocket(t *testing.T) {
	stateDirectory := privateDir(t)
	registry, err := NewAttachRegistry(filepath.Join(stateDirectory, "manager.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	listener, socketPath := attachSocket(t, privateDir(t))
	binary := attachExecutable(t, stateDirectory)
	workspace := privateDir(t)
	processDone := make(chan struct{})
	lease, err := registry.Publish(attachTestBinding, socketPath, binary, PinnedVersion, workspace, processDone)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	if _, err = registry.Publish(attachTestBinding, socketPath, binary, PinnedVersion, workspace, make(chan struct{})); err == nil {
		t.Fatal("live descriptor was replaced")
	}
	if err = listener.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = registry.Load(attachTestBinding); err == nil {
		t.Fatal("stale socket descriptor was accepted")
	}
	close(processDone)
}

func TestAttachRegistryRejectsInvalidInputs(t *testing.T) {
	if _, err := NewAttachRegistry("relative"); err == nil {
		t.Fatal("relative state path accepted")
	}
	stateDirectory := privateDir(t)
	registry, err := NewAttachRegistry(filepath.Join(stateDirectory, "manager.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = registry.Load("../other"); err == nil {
		t.Fatal("invalid binding accepted")
	}
}

func attachSocket(t *testing.T, directory string) (net.Listener, string) {
	t.Helper()
	path := filepath.Join(directory, "app.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(path, 0o600); err != nil {
		listener.Close()
		t.Fatal(err)
	}
	return listener, path
}

func attachExecutable(t *testing.T, directory string) string {
	t.Helper()
	path := filepath.Join(directory, "codex")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func waitForAttachCondition(timeout time.Duration, condition func() bool) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if condition() {
			return true
		}
		time.Sleep(time.Millisecond)
	}
	return condition()
}
