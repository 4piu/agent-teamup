package opencode

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
)

type discoveryCounts struct{ probes, ensures atomic.Int32 }

func countDiscovery(t *testing.T) *discoveryCounts {
	t.Helper()
	counts := &discoveryCounts{}
	restore := localroom.ReplaceDiscoveryForTest(
		func(context.Context, string) (runtimecore.Status, error) {
			counts.probes.Add(1)
			return runtimecore.Status{}, runtimecore.ErrNotRunning
		},
		func(context.Context, string) (runtimecore.Status, error) {
			counts.ensures.Add(1)
			return runtimecore.Status{}, errors.New("ensure refused in test")
		})
	t.Cleanup(restore)
	return counts
}

// The production OpenCode room constructor carries a passive setup into its
// first attachment, and a use setup into Ensure.
func TestNewBYOCRoomFollowsSetupIntent(t *testing.T) {
	counts := countDiscovery(t)
	if _, err := newBYOCRoom(connectorchat.Passive(context.Background()), context.Background(), testSessionID, ""); !errors.Is(err, runtimecore.ErrNotRunning) {
		t.Fatalf("passive setup = %v", err)
	}
	if counts.probes.Load() != 1 || counts.ensures.Load() != 0 {
		t.Fatalf("passive setup: probes=%d ensures=%d", counts.probes.Load(), counts.ensures.Load())
	}
	if _, err := newBYOCRoom(context.Background(), context.Background(), testSessionID, ""); err == nil {
		t.Fatal("use setup succeeded without a server")
	}
	if counts.ensures.Load() != 1 {
		t.Fatalf("use setup: ensures=%d", counts.ensures.Load())
	}
}

// Startup through the real factory while the room is down only probes, keeps
// waiting, and Close ends the wait.
func TestOwnerStartupThroughRealFactoryNeverEnsures(t *testing.T) {
	shortStartProbe(t)
	counts := countDiscovery(t)
	owner := newBYOCOwner(context.Background(), testSessionID, func(setup, lifetime context.Context) (ownedRoom, error) {
		room, err := newBYOCRoom(setup, lifetime, testSessionID, "")
		if err != nil {
			return nil, err
		}
		return room, nil
	}, func(context.Context, string) (localroom.JoinResult, error) {
		return localroom.JoinResult{}, errors.New("unexpected enrollment")
	})
	owner.start()
	deadline := time.Now().Add(5 * time.Second)
	for counts.probes.Load() < 3 {
		if time.Now().After(deadline) {
			t.Fatal("startup did not keep probing while the room was down")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if counts.ensures.Load() != 0 {
		t.Fatalf("startup called Ensure %d times", counts.ensures.Load())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := owner.Close(ctx); errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("Close did not end the startup wait")
	}
}
