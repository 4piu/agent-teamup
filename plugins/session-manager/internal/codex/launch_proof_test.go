package codex

import (
	"bufio"
	"context"
	"os"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
)

func TestLaunchProofHelper(t *testing.T) {
	if os.Getenv("TEAMUP_TEST_LAUNCH_PROOF_HELPER") != "yes" {
		return
	}
	// The parent captures identity before writing initialize. Wait for that
	// write, then exit without answering it. No harness or model is run.
	_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
	os.Exit(3)
}

func TestFailedInitializePreservesStartedIdentityAfterCleanup(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	controller, err := Launch(ctx, LaunchOptions{Executable: executable, Args: []string{"-test.run=^TestLaunchProofHelper$"}, Directory: t.TempDir(), Environment: append(os.Environ(), "TEAMUP_TEST_LAUNCH_PROOF_HELPER=yes"), CloseGrace: 100 * time.Millisecond})
	if controller != nil || err == nil || nativeprocess.NeverStarted(err) {
		t.Fatalf("started process misclassified: controller=%v err=%v", controller, err)
	}
	identity, known := nativeprocess.FailedLaunchIdentity(err)
	if !known {
		t.Fatalf("startup cleanup lost exact identity: %v", err)
	}
	if absent, observeErr := nativeprocess.LocalObserver().Absent(identity); observeErr != nil || !absent {
		t.Fatalf("startup cleanup not proved: absent=%v err=%v", absent, observeErr)
	}
}
