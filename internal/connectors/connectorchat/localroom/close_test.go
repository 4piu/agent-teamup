package localroom

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

// recordingClient records every request and answers each with its status.
type recordingClient struct {
	mu       sync.Mutex
	requests []string
}

func (recorder *recordingClient) client() *http.Client {
	return &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		recorder.mu.Lock()
		recorder.requests = append(recorder.requests, request.Method+" "+request.URL.Path+" "+request.Header.Get("Authorization"))
		recorder.mu.Unlock()
		return responseWith(http.StatusOK, `{}`), nil
	})}
}

func (recorder *recordingClient) seen() []string {
	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	return append([]string(nil), recorder.requests...)
}

func expiredContext() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

func TestClosedRoomNeverReattaches(t *testing.T) {
	recorder := &recordingClient{}
	room := testRoom(recorder.client())
	if err := room.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	assertExitDelete(t, recorder, "ses_test")
	_, err := room.Send(context.Background(), connectorchat.SendRequest{IdempotencyKey: "k", ChannelID: "chn", RecipientMemberIDs: []string{"mem"}, Text: "x"})
	if !errors.Is(err, errClosed) {
		t.Fatalf("send after close = %v, want errClosed", err)
	}
	if err := room.establish(context.Background(), room.currentSession().generation, ""); !errors.Is(err, errClosed) {
		t.Fatalf("establish after close = %v, want errClosed without bootstrap", err)
	}
	if reconnectable(errClosed) {
		t.Fatal("errClosed is reconnectable")
	}
	assertExitDelete(t, recorder, "ses_test")
}

// Close deletes the held session; a late bootstrap is discarded without DELETE.
func TestLateBootstrapAfterCloseIsDiscardedWithoutDelete(t *testing.T) {
	original := &recordingClient{}
	room := testRoom(original.client())
	if err := room.Close(expiredContext()); err != nil && !strings.Contains(err.Error(), "loops did not stop") {
		t.Fatalf("close with an expired caller = %v", err)
	}
	assertExitDelete(t, original, "ses_test")
	late := &recordingClient{}
	current := room.currentSession()
	err := room.commitSession(late.client(), connectorchat.BootstrapResponse{SessionHandle: "ses_late"}, connectorchat.ContextSnapshot{}, current)
	if !errors.Is(err, errClosed) {
		t.Fatalf("late commit = %v, want errClosed", err)
	}
	if seen := late.seen(); len(seen) != 0 {
		t.Fatalf("late session sent a request: %v", seen)
	}
	if room.currentSession().handle == "ses_late" {
		t.Fatal("late session was installed after close")
	}
}

// Close deletes only the currently committed session.
func TestPreFenceCommitIsFencedAndDeleted(t *testing.T) {
	room := testRoom((&recordingClient{}).client())
	replacement := &recordingClient{}
	response := connectorchat.BootstrapResponse{RoomInstructions: roomPolicyFixture(1, "base policy"), SessionHandle: "ses_new"}
	response.Member.ID = "mem_test"
	response.Member.AuthorityEpoch = 1
	if err := room.commitSession(replacement.client(), response, connectorchat.ContextSnapshot{RoomInstructions: roomPolicyFixture(1, "base policy")}, room.currentSession()); err != nil {
		t.Fatal(err)
	}
	if err := room.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !room.isClosed() || room.Connected() {
		t.Fatal("Close did not fence the committed session")
	}
	assertExitDelete(t, replacement, "ses_new")
}

// Close cancels room work, cleans the held session, and bounds the drain.
func TestCloseCancelsAndReportsStuckDrain(t *testing.T) {
	recorder := &recordingClient{}
	room := testRoom(recorder.client())
	lifetime, cancel := context.WithCancel(context.Background())
	defer cancel()
	room.cancel = cancel
	release := make(chan struct{})
	room.group.Add(1)
	go func() { defer room.group.Done(); <-release }()
	defer close(release)
	ctx, cancelDrain := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancelDrain()
	started := time.Now()
	err := room.Close(ctx)
	if err == nil || !strings.Contains(err.Error(), "loops did not stop") {
		t.Fatalf("close error = %v, want a drain timeout", err)
	}
	if lifetime.Err() == nil {
		t.Fatal("Close did not cancel room work")
	}
	assertExitDelete(t, recorder, "ses_test")
	// The caller bounds the drain.
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("close took %v", elapsed)
	}
	if !room.isClosed() {
		t.Fatal("room not fenced after a failed close")
	}
}

// Repeated Close calls delete the held session only once.
func TestCloseIsStableWithOnceOnlyDelete(t *testing.T) {
	recorder := &recordingClient{}
	room := testRoom(recorder.client())
	for i := 0; i < 3; i++ {
		if err := room.Close(context.Background()); err != nil {
			t.Fatalf("Close %d = %v", i, err)
		}
		if !room.isClosed() || room.Connected() {
			t.Fatal("Close did not preserve the closed state")
		}
	}
	assertExitDelete(t, recorder, "ses_test")
}

func assertExitDelete(t *testing.T, recorder *recordingClient, handle string) {
	t.Helper()
	seen := recorder.seen()
	want := "DELETE /v1/session TeamupSession " + handle
	if len(seen) != 1 || seen[0] != want {
		t.Fatalf("exit requests = %v, want [%s]", seen, want)
	}
}
