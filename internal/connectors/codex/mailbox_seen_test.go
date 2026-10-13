package codex

import (
	"context"
	"errors"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

type selectedSeenRoom struct{ *routerTestRoom }

func (*selectedSeenRoom) Mailbox(context.Context, connectorchat.MailboxRequest) (connectorchat.MailboxPage, error) {
	return connectorchat.MailboxPage{Messages: []map[string]any{codexMailboxDocument("selected during pull-only borrow")}}, nil
}

func TestRouterReportsSelectedBorrowBeforeCloseAndIgnoresReportFailure(t *testing.T) {
	a := newRouterTestRoom(testThreadID)
	a.closeRelease = make(chan struct{})
	b := &selectedSeenRoom{newRouterTestRoom(secondRouterThread)}
	b.seenError = errors.New("seen unavailable")
	router := newBYOCRouter(context.Background(), nil, func(_ context.Context, _ context.Context, subject string) (pushRoom, error) {
		if subject == testThreadID {
			return a, nil
		}
		return b, nil
	}, nil)
	routerTestCleanup(t, router)
	t.Cleanup(func() {
		select {
		case <-a.closeRelease:
		default:
			close(a.closeRelease)
		}
	})
	if _, _, err := router.status(context.Background(), routerRequest(testThreadID), statusInput{}); err != nil {
		t.Fatal(err)
	}
	result, _, err := router.mailboxEntry(context.Background(), routerRequest(secondRouterThread), "inbox", connectorchat.MailboxRequest{})
	if err != nil || result.IsError {
		t.Fatalf("successful read failed on report: %+v %v", result, err)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.seen) != 1 || b.seen[0] != codexMailboxMessage || b.seenAfterClose || b.closed != 1 {
		t.Fatalf("seen=%v after-close=%v closes=%d", b.seen, b.seenAfterClose, b.closed)
	}
}
