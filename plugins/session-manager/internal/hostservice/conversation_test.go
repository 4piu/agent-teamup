package hostservice

import (
	"context"
	"fmt"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/worker"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

type readRoom struct {
	polls   atomic.Int32
	answers chan teamup.ConversationAnswer
}

func (r *readRoom) ConversationReads(ctx context.Context) ([]teamup.ConversationRead, error) {
	if r.polls.Add(1) == 1 {
		var reads []teamup.ConversationRead
		for i := 0; i < 5; i++ {
			reads = append(reads, teamup.ConversationRead{ReadID: fmt.Sprint(i)})
		}
		return reads, nil
	}
	<-ctx.Done()
	return nil, ctx.Err()
}
func (r *readRoom) AnswerConversation(_ context.Context, _ string, a teamup.ConversationAnswer) error {
	r.answers <- a
	return nil
}
func TestWorkerviewReadConcurrencyAndReceiptTimeout(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	room := &readRoom{answers: make(chan teamup.ConversationAnswer, 5)}
	var active, peak, called atomic.Int32
	done := make(chan struct{})
	go func() {
		defer close(done)
		serveConversationReads(ctx, room, func(ctx context.Context, _ teamup.ConversationRead) teamup.ConversationAnswer {
			called.Add(1)
			n := active.Add(1)
			defer active.Add(-1)
			for old := peak.Load(); n > old; old = peak.Load() {
				if peak.CompareAndSwap(old, n) {
					break
				}
			}
			<-ctx.Done()
			return teamup.ConversationAnswer{}
		}, 50*time.Millisecond)
	}()
	for i := 0; i < 5; i++ {
		select {
		case a := <-room.answers:
			if a.Error == nil || a.Error.Text != "Reading the conversation took too long. Try again." {
				t.Fatal(a)
			}
		case <-time.After(time.Second):
			t.Fatal("read deadline includes waiting")
		}
	}
	cancel()
	<-done
	if peak.Load() != 4 || called.Load() != 4 {
		t.Fatalf("peak=%d called=%d", peak.Load(), called.Load())
	}
}
func TestWorkerviewMissingLocalWorker(t *testing.T) {
	ctx := context.Background()
	store, err := worker.OpenHostStore(ctx, filepath.Join(t.TempDir(), "host.db"), "project", "host")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	answer := readConversation(ctx, store, nil, teamup.ConversationRead{MemberID: "missing"})
	if answer.Error == nil || answer.Error.Text != "This machine has no record of this worker." {
		t.Fatal(answer)
	}
}
