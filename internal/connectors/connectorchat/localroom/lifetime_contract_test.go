package localroom

import (
	"context"
	"errors"
	"net/http"
	"testing"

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
	room.connectSession = func(ctx context.Context, _ Options) (*http.Client, error) {
		wire.RecordBootstrapContext(ctx)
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
		Close:      room.Close, Fenced: room.Fenced, Cause: room.TerminalCause, Connected: room.Connected,
		Handle: func() string { return room.currentSession().handle },
		Closed: func(err error) bool { return errors.Is(err, errClosed) }, Retryable: reconnectable,
		SetupDone: ctx.Done(), BootstrapDone: wire.BootstrapDone, HoldLock: func() func() { room.mu.Lock(); return room.mu.Unlock },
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
