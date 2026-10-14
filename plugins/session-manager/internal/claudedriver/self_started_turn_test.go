package claudedriver

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claude"
)

// Claude Code starts a turn of its own when a background task finishes. That
// turn has no input and its result carries no user_message_uuid. A wake-up
// sent after it must still reach Claude (live misses at 19:31 and 21:49 on
// 2026-10-14 followed exactly such turns).
func TestSelfStartedTurnKeepsDriverAdmittingWakes(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	controller, err := claude.Launch(ctx, claude.LaunchOptions{
		Executable: buildClaudeStreamFixture(t), Args: []string{"--scenario", "self-started-turn", "--session", testSession},
		Directory: t.TempDir(), ExpectedSessionID: testSession, CloseGrace: 500 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = controller.Close(context.Background()) })
	server := listenTestServer(t, newTestDriver(t, controller))

	first := wakeRequest(t, "inp_00000000000000000000000000")
	if response := roundTrip(t, server.Path(), first); response.Outcome != "succeeded" {
		t.Fatalf("first wake-up = %+v", response)
	}
	// The fixture reports the turn Claude finished by itself just before the
	// next input's frames, as Claude's stream orders them.
	second := wakeRequest(t, "inp_00000000000000000000000004")
	response := roundTrip(t, server.Path(), second)
	alive := true
	select {
	case <-controller.Done():
		alive = false
	default:
	}
	if response.Outcome != "succeeded" {
		t.Fatalf("wake-up after a self-started turn = %s:%s; controller activity=%s, native process alive=%t",
			response.Outcome, response.Code, controller.Activity(), alive)
	}
}

func wakeRequest(t *testing.T, inputID string) Request {
	t.Helper()
	command, err := CommandUUID(testSession, inputID)
	if err != nil {
		t.Fatal(err)
	}
	return Request{Version: ProtocolVersion, BindingID: testBinding, NativeSessionID: testSession,
		InputID: inputID, CommandUUID: command, Text: "Teamup: 1 unread. Read inbox."}
}

func buildClaudeStreamFixture(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate fixture source")
	}
	output := filepath.Join(t.TempDir(), "fixture-claude-stream")
	command := exec.Command("go", "build", "-o", output, ".")
	command.Dir = filepath.Clean(filepath.Join(filepath.Dir(file), "../../../../conformance/fixture-claude-stream"))
	command.Env = append(os.Environ(), "GOWORK=off")
	if combined, err := command.CombinedOutput(); err != nil {
		t.Fatalf("build Claude stream fixture: %v\n%s", err, combined)
	}
	return output
}
