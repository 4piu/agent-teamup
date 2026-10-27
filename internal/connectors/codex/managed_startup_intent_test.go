package codex

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
)

type passiveStartupDriver struct{}

func (passiveStartupDriver) Execute(context.Context, string, string, string) (ManagedDriverResponse, error) {
	return ManagedDriverResponse{}, errors.New("not used")
}

func (passiveStartupDriver) ManagedBootstrapContext(context.Context) (connectorchat.ManagedContext, error) {
	return (fakeManagedDriver{}).ManagedBootstrapContext(context.Background())
}

// The real managed constructor attaches passively: it probes and never
// ensures, so a manager-owned worker cannot start the server. The BYOC
// constructor through the same path still ensures. Its test project deliberately
// has no selected core executable: reaching that validation proves Ensure was
// selected without ever being able to spawn a process from the test binary.
func TestManagedCodexConstructorStartsPassively(t *testing.T) {
	root := t.TempDir()
	if _, err := runtimecore.Init(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	paths, err := runtimecore.ProjectPaths(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runtimecore.WriteStoppedConfig(paths.ConfigDir, "settings", map[string]json.RawMessage{"on_demand": json.RawMessage("false")}); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	const subject = testThreadID
	room, err := newLocalRoomWithManagedDriverAndProfile(context.Background(), subject, "true", passiveStartupDriver{}, codexBYOCProfile())
	if err == nil {
		_ = room.Close(context.Background())
		t.Fatal("managed startup attached to a stopped server")
	}
	if !errors.Is(err, runtimecore.ErrNotRunning) {
		t.Fatalf("managed startup did not Probe: %v", err)
	}
	if room != nil {
		t.Fatal("failed managed constructor returned a typed-nil room interface")
	}
	prepared, err := newPreparedRoom(connectorchat.Passive(context.Background()), context.Background(), subject, "true", "")
	if !errors.Is(err, runtimecore.ErrNotRunning) || prepared != nil {
		t.Fatalf("failed prepared constructor: room=%#v err=%v", prepared, err)
	}
	room, err = newLocalRoom(context.Background(), subject, "true", "")
	if err == nil {
		_ = room.Close(context.Background())
		t.Fatal("BYOC startup attached through a refused ensure")
	}
	if !strings.Contains(err.Error(), "inspect project executable directory") {
		t.Fatalf("BYOC startup did not Ensure: %v", err)
	}
	if room != nil {
		t.Fatal("failed BYOC constructor returned a typed-nil room interface")
	}
}
