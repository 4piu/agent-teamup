package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/project"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
)

func TestMenuAgentReadsDoNotActivateRoom(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if _, err := project.Init(context.Background(), dir); err != nil {
		t.Fatal(err)
	}
	t.Setenv(AgentMenuPassiveRead, "1")
	for _, args := range [][]string{{"list", "--json"}, {"hosts", "--json"}, {"history", "member", "--json"}} {
		var stdout, stderr bytes.Buffer
		if code := runWorker(t.Context(), args, nil, &stdout, &stderr); code != ExitFailure || stdout.Len() != 0 || !strings.Contains(stderr.String(), "reading never starts it") {
			t.Fatalf("%q returned stdout %q, stderr %q, exit %d", args, stdout.String(), stderr.String(), code)
		}
	}
	_, state, err := runtimecore.InspectPassive(context.Background(), dir)
	if state != runtimecore.PassiveServerAbsent || err != nil {
		t.Fatalf("room state after passive reads: %v, %v", state, err)
	}
}
