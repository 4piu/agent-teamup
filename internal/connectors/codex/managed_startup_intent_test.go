package codex

import (
	"context"
	"errors"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
)

type passiveStartupDriver struct{}

func (passiveStartupDriver) Execute(context.Context, string, string, string) (ManagedDriverResponse, error) {
	return ManagedDriverResponse{}, errors.New("not used")
}

func (passiveStartupDriver) ManagedBootstrapContext(context.Context) (connectorchat.ManagedContext, error) {
	return connectorchat.ManagedContext{SessionHandle: "ses_managed"}, nil
}

// The real managed constructor attaches passively: it probes and never
// ensures, so a manager-owned worker cannot start the server. The BYOC
// constructor through the same path still ensures.
func TestManagedCodexConstructorStartsPassively(t *testing.T) {
	var probes, ensures int
	originalProbe, originalEnsure := probeRuntime, ensureRuntime
	t.Cleanup(func() { probeRuntime, ensureRuntime = originalProbe, originalEnsure })
	probeRuntime = func(context.Context, string) (runtimecore.Status, error) {
		probes++
		return runtimecore.Status{}, runtimecore.ErrNotRunning
	}
	ensureRuntime = func(context.Context, string) (runtimecore.Status, error) {
		ensures++
		return runtimecore.Status{}, errors.New("ensure refused by test")
	}
	const subject = "123e4567-e89b-12d3-a456-426614174000"
	room, err := newLocalRoomWithManagedDriverAndProfile(context.Background(), subject, "true", passiveStartupDriver{}, codexBYOCProfile())
	if err == nil {
		_ = room.Close(context.Background())
		t.Fatal("managed startup attached to a stopped server")
	}
	if probes != 1 || ensures != 0 {
		t.Fatalf("managed startup: err=%v probes=%d ensures=%d", err, probes, ensures)
	}
	room, err = newLocalRoom(context.Background(), subject, "true", "")
	if err == nil {
		_ = room.Close(context.Background())
		t.Fatal("BYOC startup attached through a refused ensure")
	}
	if probes != 1 || ensures != 1 {
		t.Fatalf("BYOC startup: err=%v probes=%d ensures=%d", err, probes, ensures)
	}
}
