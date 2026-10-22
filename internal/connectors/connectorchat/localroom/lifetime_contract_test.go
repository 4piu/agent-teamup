package localroom

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/roomtest"
)

func sharedLifetimeFixture(t *testing.T, wire *roomtest.Wire, attached bool) roomtest.Adapter {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	options := testOptions()
	if err := options.normalize(); err != nil {
		t.Fatal(err)
	}
	room := &Room{options: options, ctx: ctx, cancel: cancel, fenced: make(chan struct{}), status: options.InitialStatus}
	room.dormantWake = make(chan struct{}, 1)
	room.options.DormantProbeInterval = 5 * time.Millisecond
	room.connectSession = func(ctx context.Context, _ Options) (*http.Client, error) {
		if err := wire.Discover(ctx); err != nil {
			return nil, err
		}
		return wire.Client("new"), nil
	}
	if attached {
		room.attachment = connectorchat.Attachment{MemberID: "mem_test", AuthorityEpoch: 1, NativeSubject: options.Subject}
		room.session = session{client: wire.Client("old"), handle: "ses_old", generation: 1}
		room.connected = true
	}
	call := func(ctx context.Context) error { return room.do(ctx, "GET", "/v1/project", nil, nil, nil) }
	return roomtest.Adapter{
		Call: call, Establish: func(ctx context.Context) error { return room.establish(ctx, room.currentSession().generation, false) },
		Initialize: func(ctx context.Context) (bool, error) { err := room.initialize(ctx); return err == nil, err },
		Close:      room.Close, Fenced: room.Fenced, Cause: room.TerminalCause, Connected: room.sessionConnected,
		Handle: func() string { return room.currentSession().handle },
		Closed: func(err error) bool { return errors.Is(err, errClosed) }, Retryable: reconnectable,
		SetupDone: ctx.Done(), BootstrapDone: wire.BootstrapDone, HoldLock: func() func() { room.mu.Lock(); return room.mu.Unlock },
		Generation: room.SessionGeneration,
		RetryScheduled: func() bool {
			room.reconnectMu.Lock()
			defer room.reconnectMu.Unlock()
			return !room.nextRetry.IsZero() && room.retryDelay > 0
		},
		EstablishObserved: func(ctx context.Context, generation uint64) error { return room.establish(ctx, generation, false) },
		SetPin: func(pin connectorchat.PinnedMember) {
			room.mu.Lock()
			defer room.mu.Unlock()
			room.options.PinnedMember = &pin
			room.attachment.MemberID, room.attachment.AuthorityEpoch = pin.MemberID, pin.AuthorityEpoch
		},
		Pin: func() connectorchat.PinnedMember {
			room.mu.RLock()
			defer room.mu.RUnlock()
			return *room.options.PinnedMember
		},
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

func TestSharedRoomLifetimeContract(t *testing.T) {
	roomtest.RunLifetime(t, sharedLifetimeFixture, roomtest.Sentinels{NotEnrolled: ErrNotEnrolled, Dismissed: ErrMemberDismissed, ManagedOwned: ErrManagedOwned})
}

func TestSharedRoomRecoveryContract(t *testing.T) {
	roomtest.RunRecovery(t, sharedLifetimeFixture, roomtest.Sentinels{NotEnrolled: ErrNotEnrolled, Dismissed: ErrMemberDismissed, ManagedOwned: ErrManagedOwned})
}
