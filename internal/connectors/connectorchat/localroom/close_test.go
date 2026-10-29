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
	if seen := recorder.seen(); len(seen) != 0 {
		t.Fatalf("close requests = %v", seen)
	}
	_, err := room.Send(context.Background(), connectorchat.SendRequest{IdempotencyKey: "k", ChannelID: "chn", RecipientMemberIDs: []string{"mem"}, Text: "x"})
	if !errors.Is(err, errClosed) {
		t.Fatalf("send after close = %v, want errClosed", err)
	}
	if err := room.establish(context.Background(), room.currentSession().generation); !errors.Is(err, errClosed) {
		t.Fatalf("establish after close = %v, want errClosed without bootstrap", err)
	}
	if reconnectable(errClosed) {
		t.Fatal("errClosed is reconnectable")
	}
	if seen := recorder.seen(); len(seen) != 0 {
		t.Fatalf("requests after close = %v", seen)
	}
}

// A bootstrap that finishes after Close is discarded without deleting either
// the held session or the late issued session, even with an expired caller.
func TestLateBootstrapAfterCloseIsDiscardedWithoutDelete(t *testing.T) {
	original := &recordingClient{}
	room := testRoom(original.client())
	if err := room.Close(expiredContext()); err != nil && !strings.Contains(err.Error(), "loops did not stop") {
		t.Fatalf("close with an expired caller = %v", err)
	}
	if seen := original.seen(); len(seen) != 0 {
		t.Fatalf("expired caller sent a request: %v", seen)
	}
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

// Close fences a committed session without deleting it.
func TestPreFenceCommitIsFencedWithoutDelete(t *testing.T) {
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
	if seen := replacement.seen(); len(seen) != 0 {
		t.Fatalf("close sent a request for the committed session: %v", seen)
	}
}

// Close cancels room work and reports a bounded drain failure without HTTP.
func TestCloseCancelsAndReportsStuckDrainWithoutDelete(t *testing.T) {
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
	if seen := recorder.seen(); len(seen) != 0 {
		t.Fatalf("close requests = %v", seen)
	}
	// The caller bounds the drain; no network cleanup runs.
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("close took %v", elapsed)
	}
	if !room.isClosed() {
		t.Fatal("room not fenced after a failed close")
	}
}

// Repeated Close calls remain successful and never contact the server.
func TestCloseIsStableWithoutDelete(t *testing.T) {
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
	if seen := recorder.seen(); len(seen) != 0 {
		t.Fatalf("repeated Close requests = %v", seen)
	}
}
