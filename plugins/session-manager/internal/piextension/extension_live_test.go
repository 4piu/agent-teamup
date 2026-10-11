package piextension

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/pirpc"
)

func TestLivePiExtensionRootIdentityModelFree(t *testing.T) {
	if os.Getenv("TEAMUP_RUN_PI_EXTENSION_LIVE") != "1" {
		t.Skip("set TEAMUP_RUN_PI_EXTENSION_LIVE=1 to run the exact model-free Pi extension gate")
	}
	executable := os.Getenv("TEAMUP_PI_BINARY")
	if executable == "" {
		executable = "pi"
	}
	resolved, err := exec.LookPath(executable)
	if err != nil {
		t.Fatal(err)
	}
	resolved, err = filepath.Abs(resolved)
	if err != nil {
		t.Fatal(err)
	}
	workspace, profile, extensionDirectory := filepath.Join(t.TempDir(), "workspace"), filepath.Join(t.TempDir(), "profile"), filepath.Join(t.TempDir(), "extension")
	for _, directory := range []string{workspace, profile, extensionDirectory} {
		if err = os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	extension, err := Materialize(extensionDirectory)
	if err != nil {
		t.Fatal(err)
	}
	capture := filepath.Join(t.TempDir(), "session-id")
	fakeTeamup := filepath.Join(t.TempDir(), "teamup")
	script := `#!/bin/sh
set -eu
test "$1" = connector
test "$2" = pi
test "$3" = hold
test "$4" = --session-id
printf '%s' "$5" > "$TEAMUP_PI_CAPTURE_PATH"
printf '{"kind":"ready","member_id":"mem_pi_fixture","native_subject":"%s"}\n' "$5"
while IFS= read -r frame; do
  case "$frame" in
    *'"kind":"delivery_enable"'*|*'"kind":"hello"'*|*'"kind":"native_status"'*) ;;
    *) exit 9 ;;
  esac
done
`
	if err = os.WriteFile(fakeTeamup, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	environment := append(os.Environ(),
		"HOME="+profile,
		"XDG_CONFIG_HOME="+filepath.Join(profile, "config"),
		"XDG_DATA_HOME="+filepath.Join(profile, "data"),
		"XDG_CACHE_HOME="+filepath.Join(profile, "cache"),
		"TEAMUP_PI_TEAMUP_BINARY="+fakeTeamup,
		"TEAMUP_PI_CAPTURE_PATH="+capture,
	)
	const sessionID = "77777777-7777-4777-8777-777777777777"
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	controller, launchErr := pirpc.Launch(ctx, pirpc.LaunchOptions{
		Executable: resolved, Directory: workspace, Environment: environment,
		SessionID: sessionID, Extensions: []string{extension}, CloseGrace: 3 * time.Second,
	})
	cancel()
	if launchErr != nil {
		t.Fatal(launchErr)
	}
	stateCtx, cancelState := context.WithTimeout(context.Background(), 5*time.Second)
	state, stateErr := controller.GetState(stateCtx)
	cancelState()
	if stateErr != nil || state.SessionID != sessionID || state.SessionFile == "" {
		t.Fatalf("state=%+v err=%v", state, stateErr)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		captured, readErr := os.ReadFile(capture)
		if readErr == nil && strings.TrimSpace(string(captured)) == state.SessionID {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("extension identity did not match RPC state: captured=%q err=%v state=%s", captured, readErr, state.SessionID)
		}
		time.Sleep(20 * time.Millisecond)
	}
	closeCtx, cancelClose := context.WithTimeout(context.Background(), 5*time.Second)
	closeErr := controller.Close(closeCtx)
	cancelClose()
	if closeErr != nil {
		t.Fatal(closeErr)
	}
}
