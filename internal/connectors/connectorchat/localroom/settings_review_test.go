package localroom

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/settings"
)

func TestLeaveRecordsActualServingSnapshot(t *testing.T) {
	room := testRoom(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return responseWith(http.StatusOK, `{"result":"dismissed","dismissal_id":"dsm_probe","member":{"id":"mem_00000000000000000000000004","membership":"dismissed","authority_epoch":2},"cleanup":{"state":"none"}}`), nil
	})})
	if !room.Connected() {
		t.Fatal("fixture did not begin with a committed connected session")
	}
	room.attachment.MemberID = "mem_00000000000000000000000004"
	ctx, resolve := connectorchat.BindOperationSettings(context.Background(), room)
	changed := settings.Defaults()
	changed.MaxToolResultBytes *= 2
	snapshot, _ := settings.NewSnapshot(changed)
	room.mu.Lock()
	room.session.settings = snapshot
	room.session.generation++
	room.mu.Unlock()
	if _, err := room.Leave(ctx, connectorchat.LeaveInput{IdempotencyKey: "leave-probe"}); err != nil {
		t.Fatal(err)
	}
	actual, err := resolve()
	if err != nil || actual.MaxToolResultBytes != changed.MaxToolResultBytes {
		t.Fatalf("leave rendered with stale snapshot: %+v, %v", actual, err)
	}
}

func TestCommitReadySettingsCopiesTheValidatedCurrentSession(t *testing.T) {
	httpCalls := 0
	room := testRoom(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		httpCalls++
		return responseWith(http.StatusInternalServerError, `{}`), nil
	})})
	chosen := settings.Defaults()
	chosen.MaxMessageBytes, chosen.MaxToolResultBytes, chosen.MaxMessageAttachments = 1024, 8192, 1
	chosen.LandMessageBytes = 512
	first, err := settings.NewSnapshot(chosen)
	if err != nil {
		t.Fatal(err)
	}
	room.session.settings = first
	actual, err := room.CommitReadySettings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	replacement := settings.Defaults()
	second, _ := settings.NewSnapshot(replacement)
	room.mu.Lock()
	room.session.settings = second
	room.session.generation++
	room.mu.Unlock()
	if actual.MaxToolResultBytes != chosen.MaxToolResultBytes {
		t.Fatalf("captured settings changed with replacement: got %d", actual.MaxToolResultBytes)
	}
	if httpCalls != 0 {
		t.Fatalf("readiness capture made %d HTTP requests", httpCalls)
	}
}

func TestCommitReadySettingsRejectsClosedDisconnectedAndInvalidSessions(t *testing.T) {
	t.Run("closed", func(t *testing.T) {
		room := testRoom(&http.Client{})
		room.closed = true
		if _, err := room.CommitReadySettings(context.Background()); !errors.Is(err, errClosed) {
			t.Fatalf("error = %v", err)
		}
	})
	t.Run("disconnected", func(t *testing.T) {
		room := testRoom(&http.Client{})
		if !room.Connected() {
			t.Fatal("fixture did not begin connected")
		}
		room.setConnected(false)
		if _, err := room.CommitReadySettings(context.Background()); err == nil {
			t.Fatal("retained old session was reported ready while reconnect is pending")
		}
	})
	t.Run("invalid", func(t *testing.T) {
		room := testRoom(&http.Client{})
		room.session.settings.Values.MaxToolResultBytes = 0
		if _, err := room.CommitReadySettings(context.Background()); err == nil {
			t.Fatal("invalid session settings were reported ready")
		}
	})
}
