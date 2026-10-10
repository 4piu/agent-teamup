package codex

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/roomtest"
)

func codexLifetimeRoom(t *testing.T, wire *roomtest.Wire, attached bool) *localRoom {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	room := &localRoom{ctx: ctx, cancel: cancel, subject: testThreadID, fenced: make(chan struct{})}
	if attached {
		room.attachment = Attachment{MemberID: "mem_test", AuthorityEpoch: 1, NativeSubject: testThreadID}
		room.session = roomSession{client: wire.Client("old"), handle: "ses_old", generation: 1}
		room.connected = true
	}
	room.bootstrapSession = func(ctx context.Context) (*http.Client, bootstrapResponse, error) {
		wire.RecordBootstrapContext(ctx)
		client := wire.Client("new")
		var response bootstrapResponse
		if err := localRequest(ctx, client, "POST", "/v1/sessions/agent", nil, "", &response); err != nil {
			return nil, response, err
		}
		return client, response, nil
	}
	return room
}

func codexLifetimeFixture(t *testing.T, wire *roomtest.Wire, attached bool) roomtest.Adapter {
	room := codexLifetimeRoom(t, wire, attached)
	ctx := room.ctx
	call := func(ctx context.Context) error { return room.request(ctx, "GET", "/v1/project", nil, nil, nil) }
	return roomtest.Adapter{
		Call: call, Establish: func(ctx context.Context) error { return room.establish(ctx, room.currentSession().generation, false) },
		Initialize: func(ctx context.Context) (bool, error) { err := room.initialize(ctx); return err == nil, err },
		Close:      room.Close, Fenced: room.Fenced, Cause: room.TerminalCause, Connected: room.isConnected,
		Handle: func() string { return room.currentSession().handle },
		Closed: func(err error) bool { return errors.Is(err, errLocalRoomClosed) }, Retryable: reconnectableLocalError,
		SetupDone: ctx.Done(), BootstrapDone: wire.BootstrapDone, HoldLock: func() func() { room.mu.Lock(); return room.mu.Unlock },
		Worker: func() <-chan struct{} {
			done := make(chan struct{})
			room.group.Add(1)
			go func() { defer room.group.Done(); defer close(done); _ = call(ctx) }()
			return done
		},
	}
}

func TestCodexRoomLifetimeContract(t *testing.T) {
	roomtest.RunLifetime(t, codexLifetimeFixture, roomtest.Sentinels{NotEnrolled: localroom.ErrNotEnrolled, Dismissed: localroom.ErrMemberDismissed, ManagedOwned: localroom.ErrManagedOwned})
}

// Exercise the real native-delivery loop, not only a synthetic grouped caller.
// The fake managed driver plus fresh refresh timestamp avoids any rollout read
// or native executable; the first delivery discovery is the terminal request.
func TestCodexDeliveryWorkerStopsOnTerminalReattach(t *testing.T) {
	wire := roomtest.NewWire()
	room := codexLifetimeRoom(t, wire, true)
	room.managedDriver = fakeManagedDriver{}
	room.lastStatusRefresh = time.Now()
	wire.Set("old", "GET", "/v1/deliveries", roomtest.Unauthorized())
	wire.Set("new", "POST", "/v1/sessions/agent", roomtest.Refusal("member_dismissed"))
	done := make(chan struct{})
	// S1: the delivery loop is passive, so the dormant loop performs the
	// reattach that meets the terminal outcome.
	room.dormantWake = make(chan struct{}, 1)
	room.group.Add(2)
	go func() { defer room.group.Done(); defer close(done); room.deliveries(room.ctx) }()
	go func() { defer room.group.Done(); room.dormant(room.ctx) }()
	t.Cleanup(func() {
		wire.ReleaseAll()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := room.Close(ctx); err != nil {
			t.Error(err)
		}
		roomtest.Await(t, done, "delivery worker cleanup")
	})
	roomtest.Await(t, done, "terminal delivery worker")
	if !errors.Is(room.TerminalCause(), localroom.ErrMemberDismissed) || room.isConnected() {
		t.Fatal("delivery worker did not permanently fence its attachment")
	}
	if wire.Count("new", "POST", "/v1/sessions/agent") != 1 || wire.Count("old", "DELETE", "/v1/session") != 1 {
		t.Fatal("delivery worker retried or missed cleanup")
	}
}
