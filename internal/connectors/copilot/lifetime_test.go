package copilot

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/roomtest"
)

func copilotLifetimeRoom(t *testing.T, wire *roomtest.Wire, attached bool) *copilotRoom {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	const testCopilotSessionID = "123e4567-e89b-12d3-a456-426614174000"
	room := &copilotRoom{ctx: ctx, cancel: cancel, subject: testCopilotSessionID, fenced: make(chan struct{})}
	room.dormantWake = make(chan struct{}, 1)
	room.dormantProbeInterval = 5 * time.Millisecond
	if attached {
		room.attachment = attachment{MemberID: "mem_test", AuthorityEpoch: 1, NativeSubject: testCopilotSessionID}
		room.session = roomSession{client: wire.Client("old"), handle: "ses_old", generation: 1}
		room.connected = true
	}
	room.bootstrapSession = func(ctx context.Context) (*http.Client, bootstrapResponse, error) {
		if err := wire.Discover(ctx); err != nil {
			return nil, bootstrapResponse{}, err
		}
		client := wire.Client("new")
		var response bootstrapResponse
		room.mu.RLock()
		pin := room.pinnedMember
		room.mu.RUnlock()
		body, err := connectorchat.BootstrapBodyWithAuthority(copilotBYOCProfile(), room.subject, nil, pin)
		if err != nil {
			return nil, response, err
		}
		if err := roomRequest(ctx, client, "POST", "/v1/sessions/agent", body, "", nil, &response); err != nil {
			return nil, response, err
		}
		return client, response, nil
	}
	return room
}

func copilotLifetimeFixture(t *testing.T, wire *roomtest.Wire, attached bool) roomtest.Adapter {
	room := copilotLifetimeRoom(t, wire, attached)
	ctx := room.ctx
	call := func(ctx context.Context) error { return room.request(ctx, "GET", "/v1/project", nil, nil, nil) }
	return roomtest.Adapter{
		Call: call, Establish: func(ctx context.Context) error { return room.establish(ctx, room.currentSession().generation, false) },
		Initialize: func(ctx context.Context) (bool, error) { err := room.initialize(ctx); return err == nil, err },
		Close:      room.Close, Fenced: room.Fenced, Cause: room.TerminalCause, Connected: room.connectedForTest,
		Handle: func() string { return room.currentSession().handle },
		Closed: func(err error) bool { return errors.Is(err, errCopilotRoomClosed) }, Retryable: reconnectableRoomError,
		SetupDone: ctx.Done(), BootstrapDone: wire.BootstrapDone, HoldLock: func() func() { room.mu.Lock(); return room.mu.Unlock },
		Generation: func() uint64 { return room.currentSession().generation },
		RetryScheduled: func() bool {
			room.reconnectMu.Lock()
			defer room.reconnectMu.Unlock()
			return !room.nextRetry.IsZero() && room.retryDelay > 0
		},
		EstablishObserved: func(ctx context.Context, generation uint64) error { return room.establish(ctx, generation, false) },
		SetPin: func(pin connectorchat.PinnedMember) {
			room.mu.Lock()
			defer room.mu.Unlock()
			room.pinnedMember = &pin
			room.attachment.MemberID, room.attachment.AuthorityEpoch = pin.MemberID, pin.AuthorityEpoch
		},
		Pin: func() connectorchat.PinnedMember { room.mu.RLock(); defer room.mu.RUnlock(); return *room.pinnedMember },
		Incarnation: func() connectorchat.PinnedMember {
			value := room.Attachment()
			return connectorchat.PinnedMember{MemberID: value.MemberID, AuthorityEpoch: value.AuthorityEpoch}
		},
		StartDormant: func() <-chan struct{} {
			done := make(chan struct{})
			room.group.Add(1)
			go func() { defer room.group.Done(); defer close(done); room.dormant(ctx) }()
			return done
		},
		Worker: func() <-chan struct{} {
			done := make(chan struct{})
			room.group.Add(1)
			go func() { defer room.group.Done(); defer close(done); _ = call(ctx) }()
			return done
		},
	}
}

func TestCopilotRoomLifetimeContract(t *testing.T) {
	roomtest.RunLifetime(t, copilotLifetimeFixture, roomtest.Sentinels{NotEnrolled: localroom.ErrNotEnrolled, Dismissed: localroom.ErrMemberDismissed, ManagedOwned: localroom.ErrManagedOwned})
}

func TestCopilotRoomRecoveryContract(t *testing.T) {
	roomtest.RunRecovery(t, copilotLifetimeFixture, roomtest.Sentinels{NotEnrolled: localroom.ErrNotEnrolled, Dismissed: localroom.ErrMemberDismissed, ManagedOwned: localroom.ErrManagedOwned})
}

func (room *copilotRoom) connectedForTest() bool {
	room.mu.RLock()
	defer room.mu.RUnlock()
	return room.connected
}

func TestCopilotBackground401DoesNotFenceOrReattach(t *testing.T) {
	wire := roomtest.NewWire()
	room := copilotLifetimeRoom(t, wire, true)
	wire.Set("old", "GET", "/v1/project", roomtest.Unauthorized())
	wire.Set("new", "POST", "/v1/sessions/agent", roomtest.Refusal("not_enrolled"))
	t.Cleanup(func() {
		wire.ReleaseAll()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := room.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	err := room.requestAttached(context.Background(), "GET", "/v1/project", nil, nil, nil)
	if localroom.APIErrorCode(err) != "unauthenticated" || room.connectedForTest() {
		t.Fatalf("background 401 = %v", err)
	}
	select {
	case <-room.Fenced():
		t.Fatal("background 401 fenced without a reattach decision")
	default:
	}
	if room.TerminalCause() != nil || wire.Count("new", "POST", "/v1/sessions/agent") != 0 || wire.Count("old", "DELETE", "/v1/session") != 0 {
		t.Fatal("background path attached or fenced")
	}
	err = room.request(context.Background(), "GET", "/v1/project", nil, nil, nil)
	if !errors.Is(err, localroom.ErrNotEnrolled) || reconnectableRoomError(err) {
		t.Fatalf("foreground decision = %v", err)
	}
	roomtest.Await(t, room.Fenced(), "foreground terminal fence")
	if wire.Count("new", "POST", "/v1/sessions/agent") != 1 {
		t.Fatal("foreground terminal decision retried")
	}
}
