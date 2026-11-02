package localroom

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/settings"
)

// Tool adapters read presentation policy before executing the room operation.
// That first read must admit foreground recovery rather than validate the
// settings cleared when the preceding generation was retired.
func TestPresentationSettingsForegroundRecoversBeforeTool(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		core := newFakeCore(t)
		core.running = false
		room := testRoom(core.client())
		room.attachment.MemberID = dormantMember
		room.retireGeneration()
		room.ctx, room.cancel = context.WithCancel(context.Background())
		defer room.Close(context.Background())
		room.connectSession = core.connect
		room.group.Add(1)
		go func() { defer room.group.Done(); room.connectionLoop(connectorchat.Passive(room.ctx)) }()
		synctest.Wait()

		start := time.Now()
		policy, err := room.PresentationSettings(context.Background())
		if err != nil {
			t.Fatalf("foreground tool policy: %v", err)
		}
		if policy.MaxToolResultBytes != settings.Defaults().MaxToolResultBytes {
			t.Fatalf("recovered policy = %+v", policy)
		}
		if _, err := room.Snapshot(context.Background()); err != nil {
			t.Fatalf("tool after policy: %v", err)
		}
		if time.Since(start) != 0 {
			t.Fatalf("tool waited for background backoff: %s", time.Since(start))
		}
		_, ensures, _, _ := core.counts()
		if ensures == 0 || !room.Connected() || room.Attachment().MemberID != dormantMember {
			t.Fatalf("ensures=%d connected=%v member=%s", ensures, room.Connected(), room.Attachment().MemberID)
		}
	})
}

func TestPresentationSettingsDisconnectedForegroundDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		room := testRoom(&http.Client{})
		room.retireGeneration()
		start := time.Now()
		_, err := room.PresentationSettings(context.Background())
		if !errors.Is(err, errRoomUnreachable) || time.Since(start) != 30*time.Second {
			t.Fatalf("policy error=%v waited=%s", err, time.Since(start))
		}
	})
}

func TestPresentationSettingsPassiveDoesNotWakeRecovery(t *testing.T) {
	room := testRoom(&http.Client{})
	room.retireGeneration()
	if _, err := room.PresentationSettings(connectorchat.Passive(context.Background())); err == nil {
		t.Fatal("retired settings accepted")
	}
	if room.foregroundPending || len(room.attemptNow) != 0 {
		t.Fatal("passive presentation read requested foreground recovery")
	}
}

func TestPresentationSettingsStoppedPreservesRefusal(t *testing.T) {
	room := testRoom(&http.Client{})
	room.markFenced(ErrNotEnrolled)
	if _, err := room.PresentationSettings(context.Background()); !errors.Is(err, ErrNotEnrolled) {
		t.Fatalf("stopped policy=%v", err)
	}
}
