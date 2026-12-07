package codex

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/roomtest"
)

func TestOwnQueueIdleDiagnosticOncePerProcess(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the queue fixture is an executable POSIX shell script")
	}
	const diagnostic = "Codex reads new Teamup messages at once while this conversation is open in Codex. While it isn't open, they wait until you next send it a message there."
	// A child process gives the process-lifetime diagnostic its own lifetime,
	// independent of other queue tests and repeated test runs.
	if os.Getenv("TEAMUP_IDLE_DIAGNOSTIC_TEST_CHILD") != "1" {
		binary, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), localRequestTimeout)
		defer cancel()
		cmd := exec.CommandContext(ctx, binary, "-test.run=^TestOwnQueueIdleDiagnosticOncePerProcess$", "-test.count=1")
		cmd.Env = append(os.Environ(), "TEAMUP_IDLE_DIAGNOSTIC_TEST_CHILD=1")
		var stderr strings.Builder
		cmd.Stderr = &stderr
		stdout, err := cmd.Output()
		if err != nil {
			t.Fatalf("diagnostic unit child: %v\n%s\n%s", err, stdout, stderr.String())
		}
		if got := strings.Count(stderr.String(), diagnostic); got != 1 {
			t.Fatalf("stderr diagnostic count = %d, want 1: %s", got, stderr.String())
		}
		return
	}

	wire := newCodexWire()
	server := roomtest.NewWireServer(t, wire, "room")
	newRoom := func() *localRoom {
		t.Helper()
		room, err := newCodexRoom(context.Background(), connectorchat.Passive(context.Background()), codexTestQueueProgram(), localroom.Options{
			Profile: codexBYOCProfile(), Subject: testThreadID,
			ProjectRoot: server.ProjectRoot, ExpectedRoomID: server.ProjectID,
		}, true)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = room.Close(context.Background()) })
		return room
	}
	first := newRoom()
	first.codexBinary = ownQueueScript(t, "exit 7")
	if got := (ownQueuePort{room: first}).Submit(context.Background(), connectorchat.Prompt{Text: "first mail"}, false); got.Outcome != localroom.DeliveryRefused {
		t.Fatalf("refused handover = %+v", got)
	}
	if got := first.RecentProblems(); len(got) != 0 {
		t.Fatalf("diagnostic before successful handover = %q", got)
	}
	first.codexBinary = ownQueueScript(t, "printf 'Queued message receipt-1\\n'")
	if got := (ownQueuePort{room: first}).Submit(context.Background(), connectorchat.Prompt{Text: "first mail"}, false); got.Outcome != localroom.DeliveryAccepted {
		t.Fatalf("first successful handover = %+v", got)
	}
	if got := strings.Count(strings.Join(first.RecentProblems(), "\n"), diagnostic); got != 1 {
		t.Fatalf("first handover recent diagnostic count = %d, want 1", got)
	}
	// Replacing the room inside the same connector process must not repeat it.
	second := newRoom()
	second.codexBinary = first.codexBinary
	if got := (ownQueuePort{room: second}).Submit(context.Background(), connectorchat.Prompt{Text: "second mail"}, false); got.Outcome != localroom.DeliveryAccepted {
		t.Fatalf("second successful handover = %+v", got)
	}
	if got := strings.Count(strings.Join(append(first.RecentProblems(), second.RecentProblems()...), "\n"), diagnostic); got != 1 {
		t.Fatalf("two handovers recent diagnostic count = %d, want 1", got)
	}
	log, err := os.ReadFile(filepath.Join(server.ProjectRoot, ".teamup", "logs", "connectors", codexFixtureMember+".log"))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(log), diagnostic); got != 1 {
		t.Fatalf("two handovers log diagnostic count = %d, want 1: %s", got, log)
	}
}
