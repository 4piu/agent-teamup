package localroom

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

// system/connector §1 / P4 R-38: a route's transient refusal is not a
// connection failure. In particular Seen cannot replace its own session.
func TestConnectionSeen503DoesNotBootstrap(t *testing.T) {
	calls := 0
	room := testRoom(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return responseWith(503, `{"error":{"code":"unavailable"}}`), nil
	})})
	useConnect(t, func(context.Context, Options) (*http.Client, error) {
		calls++
		return nil, errors.New("unexpected attach")
	})
	err := room.do(context.Background(), "POST", "/v1/inbox:seen", nil, nil, nil)
	if err == nil || calls != 0 || !room.Connected() {
		t.Fatalf("err=%v bootstraps=%d connected=%v", err, calls, room.Connected())
	}
}

func TestConnectionRetiresBeforeBootstrapAnswer(t *testing.T) {
	room := testRoom(&http.Client{})
	started, release := make(chan struct{}), make(chan struct{})
	useConnect(t, func(context.Context, Options) (*http.Client, error) {
		close(started)
		<-release
		return nil, errors.New("offline")
	})
	done := make(chan error, 1)
	go func() { done <- room.establish(context.Background(), 1, "") }()
	<-started
	oldCurrent := room.IsCurrentSession(1)
	oldErr := room.observeEvent(context.Background(), session{generation: 1}, serverEvent{kind: "connection.closed", data: `{"reason":"replaced"}`})
	fenced := room.isClosed()
	close(release)
	<-done
	if oldCurrent || oldErr != nil || fenced {
		t.Fatalf("oldCurrent=%v oldErr=%v fenced=%v", oldCurrent, oldErr, fenced)
	}
}

func TestConnectionCloseDeletesCurrentHeldSessionOnce(t *testing.T) {
	recorder := &recordingClient{}
	room := testRoom(recorder.client())
	if seen := recorder.seen(); len(seen) != 0 {
		t.Fatalf("before exit requests = %v", seen)
	}
	for i := 0; i < 3; i++ {
		if err := room.Close(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	assertExitDelete(t, recorder, "ses_test")
}

// Exit cleanup has its own bounded context even when the caller has expired.
func TestConnectionCloseBoundsHeldSessionCleanup(t *testing.T) {
	calls := 0
	room := testRoom(&http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		calls++
		if request.Method != http.MethodDelete || request.URL.Path != "/v1/session" || request.Header.Get("Authorization") != "TeamupSession ses_test" {
			t.Errorf("exit request = %s %s %s", request.Method, request.URL.Path, request.Header.Get("Authorization"))
		}
		deadline, ok := request.Context().Deadline()
		if !ok || time.Until(deadline) > 2*time.Second {
			t.Errorf("exit cleanup deadline = %v, present=%v", deadline, ok)
		}
		if request.Context().Err() != nil {
			t.Error("exit cleanup inherited the expired caller")
		}
		return responseWith(http.StatusNoContent, ""), nil
	})})
	_ = room.Close(expiredContext())
	_ = room.Close(context.Background())
	if calls != 1 {
		t.Fatalf("exit cleanup calls = %d, want 1", calls)
	}
}

func TestConnectionBackoffIsOneSecondToThirty(t *testing.T) {
	room := &Room{}
	for _, want := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 30 * time.Second, 30 * time.Second} {
		if got := room.nextConnectionBackoff(); got != want {
			t.Fatalf("got=%s want=%s", got, want)
		}
	}
}

func TestConnectionRequestTriggerMatrix(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"success", nil, false}, {"401", &apiError{status: 401}, true},
		{"unknown", &apiError{status: 409, code: "session_unknown"}, true},
		{"stopping", &apiError{status: 503, code: "server_stopping"}, false},
		{"seen503", &apiError{status: 503, code: "unavailable"}, false},
		{"fetch500", &apiError{status: 500}, false},
		{"other4xx", &apiError{status: 429}, false},
		{"ordinaryTransport", &transportError{cause: errors.New("socket")}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := reconnectable(tc.err); got != tc.want {
				t.Fatalf("got=%v want=%v", got, tc.want)
			}
		})
	}
}

func TestConnectionAttachFailurePrecedence(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want attachmentAction
	}{
		{"transport", &transportError{cause: errors.New("socket")}, retryAttachmentStep},
		{"timeout", context.DeadlineExceeded, retryAttachmentStep},
		{"500", &apiError{status: 500}, retryAttachmentStep},
		{"503other", &apiError{status: 503, code: "other"}, retryAttachmentStep},
		{"401", &apiError{status: 401}, freshAttachment},
		{"unknown", &apiError{status: 409, code: "session_unknown"}, freshAttachment},
		{"stopping", &apiError{status: 503, code: "server_stopping"}, freshAttachment},
		{"updated", &apiError{status: 409, code: "teamup_updated"}, stopAttachment},
		{"notEnrolled", &apiError{status: 409, code: "not_enrolled"}, stopAttachment},
		{"removed", &apiError{status: 403, code: "forbidden"}, stopAttachment},
		{"other4xx", &apiError{status: 429}, stopAttachment},
		{"pinConflict", connectorchat.ErrPinConflict, stopAttachment},
		{"wrappedPinConflict", fmt.Errorf("reattach: %w", connectorchat.ErrPinConflict), stopAttachment},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := attachmentFailureAction(tc.err); got != tc.want {
				t.Fatalf("got=%v want=%v", got, tc.want)
			}
		})
	}
}

func TestConnectionCommitDifferentMemberIsPinConflict(t *testing.T) {
	room := testRoom(&http.Client{})
	current := room.currentSession()
	var response connectorchat.BootstrapResponse
	response.Member.ID = "mem_other"
	err := room.commitSession(&http.Client{}, response, connectorchat.ContextSnapshot{}, current)
	if !errors.Is(err, connectorchat.ErrPinConflict) {
		t.Fatalf("different-member reattach error = %v, want ErrPinConflict", err)
	}
	if got := room.Attachment().MemberID; got != "mem_test" {
		t.Fatalf("pinned member changed to %q", got)
	}
}

func TestConnectionOldResponseCannotTriggerAnotherAttempt(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	room := testRoom(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		close(started)
		<-release
		return responseWith(401, `{"error":{"code":"session_unknown"}}`), nil
	})})
	room.connectionSignal = make(chan connectionSignal, 1)
	done := make(chan error, 1)
	go func() { done <- room.do(context.Background(), "GET", "/v1/project", nil, nil, nil) }()
	<-started
	room.retireGeneration()
	close(release)
	if err := <-done; !errors.Is(err, errSessionRetired) {
		t.Fatalf("late response=%v", err)
	}
	if len(room.connectionSignal) != 0 {
		t.Fatal("retired response requested reconnect")
	}
}

// A real held reader (without a server/model) exercises the connection actor's
// serialization and session retention, including a stream ending mid-flight.
func TestConnectionActorStreamFailurePrecedence(t *testing.T) {
	for _, tc := range []struct {
		name        string
		status      int
		code        string
		fresh, stop bool
	}{
		{"transport", 0, "", false, false}, {"500", 500, "fault", false, false},
		{"503other", 503, "unavailable", false, false}, {"401", 401, "session_unknown", true, false},
		{"stopping", 503, "server_stopping", true, false}, {"429", 429, "limit", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var attaches, opens, deletes atomic.Int32
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				switch req.URL.Path {
				case "/v1/sessions/agent":
					attaches.Add(1)
					return responseWith(201, `{"room_instructions":`+roomPolicyFixtureJSON+`,"session_handle":"ses_new","member":{"id":"mem_test","authority_epoch":1}}`), nil
				case "/v1/events":
					if opens.Add(1) == 1 {
						if tc.status == 0 {
							return nil, errors.New("socket lost")
						}
						return responseWith(tc.status, `{"error":{"code":"`+tc.code+`","message":"refused"}}`), nil
					}
					reader, writer := io.Pipe()
					go func() { <-req.Context().Done(); writer.CloseWithError(req.Context().Err()) }()
					response := responseWith(200, "")
					response.Header.Set("Content-Type", "text/event-stream")
					response.Body = reader
					return response, nil
				case "/v1/snapshot":
					return responseWith(200, `{"room_instructions":`+roomPolicyFixtureJSON+`}`), nil
				case "/v1/session":
					if req.Method == "DELETE" {
						deletes.Add(1)
					}
				}
				return responseWith(200, `{}`), nil
			})}
			room := testRoom(client)
			room.ctx = ctx
			room.cancel = cancel
			room.connected = false
			room.connectSession = func(context.Context, Options) (*http.Client, error) { return client, nil }
			room.group.Add(1)
			go func() { defer room.group.Done(); room.connectionLoop(ctx) }()
			if tc.stop {
				waitDormant(t, "terminal refusal", room.isClosed)
			} else {
				waitDormant(t, "stream retry", room.Connected)
			}
			if deletes.Load() != 0 {
				t.Fatalf("DELETE before exit: %d", deletes.Load())
			}
			wantDeletes := int32(0)
			if room.currentSession().handle != "" {
				wantDeletes = 1
			}
			if err := room.Close(context.Background()); err != nil {
				t.Fatal(err)
			}
			wantAttach := int32(0)
			if tc.fresh {
				wantAttach = 1
			}
			if attaches.Load() != wantAttach || deletes.Load() != wantDeletes {
				t.Fatalf("attaches=%d want=%d deletes=%d", attaches.Load(), wantAttach, deletes.Load())
			}
			if !tc.fresh && !tc.stop && room.currentSession().handle != "ses_test" {
				t.Fatal("stream retry replaced issued session")
			}
		})
	}
}

func TestConnectionActorCoalescesAndDiscardsRetiredFrames(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var attaches, deletes atomic.Int32
	var room *Room
	issued, release := make(chan struct{}), make(chan struct{})
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/v1/sessions/agent":
			attaches.Add(1)
			close(issued)
			<-release
			return responseWith(201, `{"room_instructions":`+roomPolicyFixtureJSON+`,"session_handle":"ses_new","member":{"id":"mem_test","authority_epoch":1}}`), nil
		case "/v1/events":
			response := responseWith(200, "")
			response.Header.Set("Content-Type", "text/event-stream")
			if req.Header.Get("Authorization") == "TeamupSession ses_test" {
				return response, nil
			}
			reader, writer := io.Pipe()
			go func() { <-req.Context().Done(); writer.CloseWithError(req.Context().Err()) }()
			response.Body = reader
			return response, nil
		case "/v1/snapshot":
			return responseWith(200, `{"room_instructions":`+roomPolicyFixtureJSON+`}`), nil
		case "/v1/session":
			if req.Method == "DELETE" {
				deletes.Add(1)
			}
		}
		return responseWith(200, `{}`), nil
	})}
	room = testRoom(client)
	room.ctx = ctx
	room.cancel = cancel
	room.connectSession = func(context.Context, Options) (*http.Client, error) { return client, nil }
	room.group.Add(1)
	go func() { defer room.group.Done(); room.connectionLoop(ctx) }()
	<-issued
	old := session{generation: 1}
	room.signalConnection(1, "the event stream ended")
	room.signalConnection(room.SessionGeneration(), "the event stream ended")
	if err := room.observeEvent(ctx, old, serverEvent{kind: "connection.closed", data: `{"reason":"replaced"}`}); err != nil {
		t.Fatal(err)
	}
	if room.IsCurrentSession(1) || room.isClosed() {
		t.Fatal("generation was not retired before bootstrap")
	}
	close(release)
	waitDormant(t, "new stream", room.Connected)
	if err := room.observeEvent(ctx, old, serverEvent{kind: "connection.closed", data: `{"reason":"replaced"}`}); err != nil || room.isClosed() {
		t.Fatalf("late replaced=%v", err)
	}
	if err := room.observeEvent(ctx, room.currentSession(), serverEvent{kind: "connection.closed", data: `{"reason":"replaced"}`}); !errors.Is(err, ErrReplaced) {
		t.Fatalf("current replaced=%v", err)
	}
	if deletes.Load() != 0 {
		t.Fatalf("DELETE during reconnect: %d", deletes.Load())
	}
	wantDeletes := int32(0)
	if room.currentSession().handle != "" {
		wantDeletes = 1
	}
	if err := room.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if attaches.Load() != 1 || deletes.Load() != wantDeletes {
		t.Fatalf("attaches=%d deletes=%d", attaches.Load(), deletes.Load())
	}
}

func TestConnectionHeartbeatTransportSignalsButOtherRequestDoesNot(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	room := testRoom(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("socket") })})
	room.options.HeartbeatInterval = time.Second
	room.connectionSignal = make(chan connectionSignal, 1)
	_ = room.do(ctx, "GET", "/v1/project", nil, nil, nil)
	if len(room.connectionSignal) != 0 {
		t.Fatal("ordinary transport signalled reconnect")
	}
	done := make(chan struct{})
	go func() { defer close(done); room.heartbeat(ctx) }()
	select {
	case signal := <-room.connectionSignal:
		if signal.generation != 1 {
			t.Fatal(signal)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("heartbeat did not signal")
	}
	cancel()
	<-done
}

func TestConnectionIssuedSessionSurvivesStatusAndSnapshotRetry(t *testing.T) {
	for _, path := range []string{"/v1/session/agent-status", "/v1/snapshot"} {
		t.Run(path, func(t *testing.T) {
			var attaches, steps, deletes int
			client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if req.Method == "DELETE" {
					deletes++
				}
				if req.URL.Path == "/v1/sessions/agent" {
					attaches++
					return responseWith(201, `{"room_instructions":`+roomPolicyFixtureJSON+`,"session_handle":"issued","member":{"id":"mem_test","authority_epoch":1}}`), nil
				}
				if req.Header.Get("Authorization") != "TeamupSession issued" {
					t.Error("retry lost issued handle")
				}
				if req.URL.Path == path {
					steps++
					if steps == 1 {
						return responseWith(500, `{"error":{"code":"fault"}}`), nil
					}
				}
				if req.URL.Path == "/v1/snapshot" {
					return responseWith(200, `{"room_instructions":`+roomPolicyFixtureJSON+`}`), nil
				}
				return responseWith(200, `{}`), nil
			})}
			room := testRoom(client)
			room.connectSession = func(context.Context, Options) (*http.Client, error) { return client, nil }
			if err := room.establish(context.Background(), 1, ""); err != nil {
				t.Fatal(err)
			}
			if attaches != 1 || steps != 2 || deletes != 0 || room.SessionGeneration() != 2 {
				t.Fatalf("attaches=%d steps=%d deletes=%d generation=%d", attaches, steps, deletes, room.SessionGeneration())
			}
		})
	}
}

func TestConnectionEveryFailedAttemptAdvancesGeneration(t *testing.T) {
	room := testRoom(&http.Client{})
	room.connectSession = func(context.Context, Options) (*http.Client, error) { return nil, errors.New("offline") }
	for generation := uint64(1); generation < 4; generation++ {
		if err := room.establish(context.Background(), generation, ""); err == nil {
			t.Fatal("offline attach succeeded")
		}
		if room.SessionGeneration() != generation+1 || room.IsCurrentSession(generation) {
			t.Fatal("failed attempt reused retired generation")
		}
	}
}
