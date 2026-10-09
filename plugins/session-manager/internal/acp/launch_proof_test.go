package acp

import (
	"bufio"
	"context"
	"os"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
)

func TestACPLaunchProofHelper(t *testing.T) {
	if os.Getenv("TEAMUP_TEST_ACP_LAUNCH_PROOF_HELPER") != "yes" {
		return
	}
	_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
	os.Exit(3)
}

func TestStartedACPInitializeFailureKeepsExactProcessForCleanup(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	controller, err := Launch(ctx, LaunchOptions{Executable: executable, Args: []string{"-test.run=^TestACPLaunchProofHelper$"}, Directory: t.TempDir(), Environment: append(os.Environ(), "TEAMUP_TEST_ACP_LAUNCH_PROOF_HELPER=yes"), CloseGrace: 100 * time.Millisecond})
	if err != nil || controller == nil {
		t.Fatalf("owned ACP launch: %v", err)
	}
	defer controller.Close(ctx)
	identity, err := nativeprocess.LocalObserver().Capture(controller.ProcessID())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := controller.Initialize(ctx); err == nil {
		t.Fatal("helper unexpectedly answered initialize")
	}
	_ = controller.Close(ctx)
	if absent, err := nativeprocess.LocalObserver().Absent(identity); err != nil || !absent {
		t.Fatalf("exact ACP process cleanup not proved: absent=%v err=%v", absent, err)
	}
}
