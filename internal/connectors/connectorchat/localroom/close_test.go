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
	mu        sync.Mutex
	requests  []string
	deleteErr error
}

func (recorder *recordingClient) client() *http.Client {
	return &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		recorder.mu.Lock()
		recorder.requests = append(recorder.requests, request.Method+" "+request.URL.Path+" "+request.Header.Get("Authorization"))
		failure := recorder.deleteErr
		recorder.mu.Unlock()
		if request.Method == http.MethodDelete && failure != nil {
			return nil, failure
		}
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
	if seen := recorder.seen(); len(seen) != 1 || seen[0] != "DELETE /v1/session TeamupSession ses_test" {
		t.Fatalf("close requests = %v", seen)
	}
	_, err := room.Send(context.Background(), connectorchat.SendRequest{IdempotencyKey: "k", ChannelID: "chn", RecipientMemberIDs: []string{"mem"}, Text: "x"})
	if !errors.Is(err, errClosed) {
		t.Fatalf("send after close = %v, want errClosed", err)
	}
	if err := room.establish(context.Background(), room.currentSession().generation, false); !errors.Is(err, errClosed) {
		t.Fatalf("establish after close = %v, want errClosed without bootstrap", err)
	}
	if reconnectable(errClosed) {
		t.Fatal("errClosed is reconnectable")
	}
	if seen := recorder.seen(); len(seen) != 1 {
		t.Fatalf("requests after close = %v", seen)
	}
}

// Commit-point guard: a bootstrap that finishes after Close fenced the room
// must delete the session it created rather than install it, even when
// Close's caller context expired. Bootstrap itself runs through runtime
// discovery and ensure, which this package cannot interpose without a new
// seam, so the guard is exercised at commitSession; establish's pre-bootstrap
// fence is covered by TestClosedRoomNeverReattaches.
func TestLateBootstrapAfterCloseDeletesItsSession(t *testing.T) {
	original := &recordingClient{}
	room := testRoom(original.client())
	if err := room.Close(expiredContext()); err != nil && !strings.Contains(err.Error(), "loops did not stop") {
		t.Fatalf("close with an expired caller = %v", err)
	}
	if seen := original.seen(); len(seen) != 1 || !strings.HasPrefix(seen[0], "DELETE /v1/session") {
		t.Fatalf("expired caller skipped cleanup: %v", seen)
	}
	late := &recordingClient{}
	current := room.currentSession()
	err := room.commitSession(late.client(), connectorchat.BootstrapResponse{SessionHandle: "ses_late"}, connectorchat.ContextSnapshot{}, current)
	if !errors.Is(err, errClosed) {
		t.Fatalf("late commit = %v, want errClosed", err)
	}
	if seen := late.seen(); len(seen) != 1 || seen[0] != "DELETE /v1/session TeamupSession ses_late" {
		t.Fatalf("late session not deleted: %v", seen)
	}
	if room.currentSession().handle != "ses_test" {
		t.Fatal("late session was installed after close")
	}
}

// A session committed before the fence is in Close's snapshot and deleted.
func TestPreFenceCommitIsDeletedByClose(t *testing.T) {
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
	if seen := replacement.seen(); len(seen) != 1 || seen[0] != "DELETE /v1/session TeamupSession ses_new" {
		t.Fatalf("pre-fence session not deleted: %v", seen)
	}
}

// A failed DELETE does not skip the drain, and when the drain also times out
// both failures are reported; the room is fenced either way.
func TestCloseReportsFailedDeleteAndStuckDrain(t *testing.T) {
	recorder := &recordingClient{deleteErr: errors.New("server gone")}
	room := testRoom(recorder.client())
	release := make(chan struct{})
	room.group.Add(1)
	go func() { defer room.group.Done(); <-release }()
	defer close(release)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	started := time.Now()
	err := room.Close(ctx)
	if !errors.Is(err, recorder.deleteErr) || !strings.Contains(err.Error(), "loops did not stop") {
		t.Fatalf("close error = %v, want both failures", err)
	}
	// Bounded by the cleanup allowance plus the caller's drain bound.
	if elapsed := time.Since(started); elapsed > room.options.RequestTimeout+time.Second {
		t.Fatalf("close took %v", elapsed)
	}
	if !room.isClosed() {
		t.Fatal("room not fenced after a failed close")
	}
}

// A late session whose deletion fails is reported, still matches errClosed so
// nothing reconnects, and is never installed.
func TestLateBootstrapDeleteFailureIsReported(t *testing.T) {
	room := testRoom((&recordingClient{}).client())
	if err := room.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	late := &recordingClient{deleteErr: errors.New("server unreachable")}
	err := room.commitSession(late.client(), connectorchat.BootstrapResponse{SessionHandle: "ses_late"}, connectorchat.ContextSnapshot{RoomInstructions: roomPolicyFixture(1, "base policy")}, room.currentSession())
	if !errors.Is(err, errClosed) || !strings.Contains(err.Error(), "delete late Teamup session") || !errors.Is(err, late.deleteErr) {
		t.Fatalf("late delete failure = %v", err)
	}
	if reconnectable(err) {
		t.Fatal("a closed room's late-cleanup failure is reconnectable")
	}
	if room.currentSession().handle != "ses_test" {
		t.Fatal("late session was installed after a failed delete")
	}
}
