package copilot

import (
	"context"
	"errors"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
)

// The production hold (Amp, Copilot BYOC) room constructor carries a passive
// setup into its first attachment, and a use setup into Ensure.
func TestNewBYOCHoldRoomFollowsSetupIntent(t *testing.T) {
	var probes, ensures int
	restore := localroom.ReplaceDiscoveryForTest(
		func(context.Context, string) (runtimecore.Status, error) {
			probes++
			return runtimecore.Status{}, runtimecore.ErrNotRunning
		},
		func(context.Context, string) (runtimecore.Status, error) {
			ensures++
			return runtimecore.Status{}, errors.New("ensure refused in test")
		})
	t.Cleanup(restore)
	options := localroom.Options{
		Profile: connectorchat.Profile{AdapterID: "teamup.fixture", AdapterVersion: "1", SubjectNamespace: "fixture/v1", DisplayPrefix: "Fixture", Description: "Fixture conversation"},
		Subject: "123e4567-e89b-12d3-a456-426614174000", NativeSupport: connectorchat.NativeSupport{Queue: true},
	}
	if _, err := newBYOCHoldRoom(connectorchat.Passive(context.Background()), context.Background(), options); !errors.Is(err, runtimecore.ErrNotRunning) || probes != 1 || ensures != 0 {
		t.Fatalf("passive setup: err=%v probes=%d ensures=%d", err, probes, ensures)
	}
	if _, err := newBYOCHoldRoom(context.Background(), context.Background(), options); err == nil || ensures != 1 {
		t.Fatalf("use setup: err=%v ensures=%d", err, ensures)
	}
}
