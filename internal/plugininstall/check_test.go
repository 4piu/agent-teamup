//go:build !windows

package plugininstall

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"syscall"
	"testing"
)

func TestPKGCHECKCheckBundlePreservesStorageFailure(t *testing.T) {
	// Exhaust descriptors only in a child test process, with its limit restored
	// before assertions/logging, so concurrent workers cannot be affected.
	if os.Getenv("PKGCHECK_STORAGE_CHILD") != "1" {
		command := exec.Command(os.Args[0], "-test.run=^TestPKGCHECKCheckBundlePreservesStorageFailure$")
		command.Env = append(os.Environ(), "PKGCHECK_STORAGE_CHILD=1")
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("storage child: %v\n%s", err, output)
		}
		return
	}
	bundle := testBundle(t, "1.0.0")
	var previous syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &previous); err != nil {
		t.Fatal(err)
	}
	limit := previous
	limit.Cur = 0
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &limit); err != nil {
		t.Fatal(err)
	}
	_, err := CheckBundle(context.Background(), bundle)
	restoreErr := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &previous)
	if restoreErr != nil {
		t.Fatal(restoreErr)
	}
	var content *ContentError
	if !errors.Is(err, syscall.EMFILE) || errors.As(err, &content) {
		t.Fatalf("real storage failure classified as content: %T %v", err, err)
	}
}
