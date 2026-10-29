package localroom

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

// The real connection actor owns recovery. Only discovery and HTTP are faked;
// requests retain their own result and never attach or replay inline.
type actorLifetimeFixture struct {
	room        *Room
	mu          sync.Mutex
	requests    []string
	intents     []string
	writers     []*io.PipeWriter
	bootstraps  int
	onBootstrap func(context.Context) (*http.Response, error)
	callStatus  int
	callCode    string
}

func newActorLifetimeFixture(t *testing.T) *actorLifetimeFixture {
	t.Helper()
	f := &actorLifetimeFixture{}
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		f.mu.Lock()
		f.requests = append(f.requests, request.Method+" "+request.URL.Path+" "+request.Header.Get("Authorization"))
		f.intents = append(f.intents, request.Header.Get(connectorchat.IntentHeader))
		if request.URL.Path == "/v1/sessions/agent" {
			f.bootstraps++
		}
		f.mu.Unlock()
		switch request.URL.Path {
		case "/v1/events":
			reader, writer := io.Pipe()
			f.mu.Lock()
			f.writers = append(f.writers, writer)
			f.mu.Unlock()
			response := responseWith(http.StatusOK, "")
			response.Header.Set("Content-Type", "text/event-stream")
			response.Body = reader
			return response, nil
		case "/v1/sessions/agent":
			var body struct {
				Pin connectorchat.PinnedMember `json:"pinned_member"`
			}
			if err := json.NewDecoder(request.Body).Decode(&body); err != nil || body.Pin.MemberID != "mem_00000000000000000000000004" {
				t.Errorf("bootstrap lost the pinned identity: %+v, %v", body.Pin, err)
			}
			if f.onBootstrap != nil {
				return f.onBootstrap(request.Context())
			}
			return responseWith(http.StatusCreated, `{"room_instructions":`+roomPolicyFixtureJSON+`,"session_handle":"ses_new","member":{"id":"mem_00000000000000000000000004","authority_epoch":1}}`), nil
		case "/v1/snapshot":
			return responseWith(http.StatusOK, `{"room_instructions":`+roomPolicyFixtureJSON+`}`), nil
		case "/v1/project":
			return responseWith(f.callStatus, `{"error":{"code":"`+f.callCode+`"}}`), nil
		default:
			return responseWith(http.StatusOK, `{}`), nil
		}
	})}
	f.room = testRoom(client)
	f.room.attachment.MemberID = "mem_00000000000000000000000004"
	f.room.ctx, f.room.cancel = context.WithCancel(context.Background())
	f.room.eventsConnected = false
	f.room.eventsGeneration = 0
	f.room.options.PinnedMember = &connectorchat.PinnedMember{MemberID: "mem_00000000000000000000000004", AuthorityEpoch: 1}
	f.room.connectSession = func(ctx context.Context, _ Options) (*http.Client, error) {
		if !connectorchat.IsPassive(ctx) {
			t.Error("recovery discovery was not passive")
		}
		return client, nil
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		f.mu.Lock()
		beforeClose := len(f.requests)
		alreadyClosed := f.room.isClosed()
		f.mu.Unlock()
		if err := f.room.Close(ctx); err != nil {
			t.Errorf("fixture Close = %v", err)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		for _, writer := range f.writers {
			_ = writer.Close()
		}
		for _, request := range f.requests[:beforeClose] {
			if !alreadyClosed && strings.HasPrefix(request, "DELETE ") {
				t.Errorf("connector deleted a session before exit: %s", request)
			}
		}
	})
	return f
}

func (f *actorLifetimeFixture) start(t *testing.T) {
	t.Helper()
	f.room.group.Add(1)
	go func() {
		defer f.room.group.Done()
		f.room.connectionLoop(connectorchat.Passive(f.room.ctx))
	}()
	waitDormant(t, "actor stream", f.room.Connected)
}

func (f *actorLifetimeFixture) assertIdentity(t *testing.T) {
	t.Helper()
	attachment := f.room.Attachment()
	f.room.mu.RLock()
	pin := *f.room.options.PinnedMember
	f.room.mu.RUnlock()
	if attachment.MemberID != "mem_00000000000000000000000004" || attachment.AuthorityEpoch != 1 || pin != (connectorchat.PinnedMember{MemberID: "mem_00000000000000000000000004", AuthorityEpoch: 1}) {
		t.Fatalf("recovery changed pinned identity: %+v pin=%+v", attachment, pin)
	}
}

func TestConnectionActorRecoveryRetiresBeforeBootstrapAndDoesNotReplay(t *testing.T) {
	for _, test := range []struct {
		name   string
		status int
		code   string
	}{{"unknown_session", 401, "session_unknown"}, {"server_stopping", 503, "server_stopping"}} {
		t.Run(test.name, func(t *testing.T) {
			f := newActorLifetimeFixture(t)
			f.callStatus, f.callCode = test.status, test.code
			entered, release := make(chan struct{}), make(chan struct{})
			var releaseOnce sync.Once
			t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
			f.onBootstrap = func(ctx context.Context) (*http.Response, error) {
				close(entered)
				select {
				case <-release:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				return responseWith(201, `{"room_instructions":`+roomPolicyFixtureJSON+`,"session_handle":"ses_new","member":{"id":"mem_00000000000000000000000004","authority_epoch":1}}`), nil
			}
			f.start(t)
			err := f.room.do(context.Background(), http.MethodGet, "/v1/project", nil, nil, nil)
			var failure *apiError
			if !errors.As(err, &failure) || failure.status != test.status || failure.code != test.code {
				t.Fatalf("triggering request result = %v", err)
			}
			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				t.Fatal("actor did not start recovery")
			}
			if f.room.SessionGeneration() != 2 || f.room.IsCurrentSession(1) || f.room.Connected() {
				t.Fatal("old generation remained current during bootstrap")
			}
			if err := f.room.observeEvent(context.Background(), session{generation: 1}, serverEvent{kind: "connection.closed", data: `{"reason":"replaced"}`}); err != nil || f.room.isClosed() {
				t.Fatalf("old replacement frame affected the new attempt: %v", err)
			}
			releaseOnce.Do(func() { close(release) })
			waitDormant(t, "recovered stream", func() bool { return f.room.Connected() && f.room.currentSession().handle == "ses_new" })
			f.assertIdentity(t)
			f.mu.Lock()
			defer f.mu.Unlock()
			calls := 0
			for index, request := range f.requests {
				if strings.HasPrefix(request, "GET /v1/project ") {
					calls++
				}
				if !strings.HasPrefix(request, "GET /v1/project ") && f.intents[index] != connectorchat.IntentPassive {
					t.Errorf("actor request was not passive: %s", request)
				}
			}
			if f.bootstraps != 1 || calls != 1 || f.room.SessionGeneration() != 2 {
				t.Fatalf("bootstraps=%d original calls=%d generation=%d", f.bootstraps, calls, f.room.SessionGeneration())
			}
		})
	}
}

func TestConnectionActorStreamFailureRecoversPassively(t *testing.T) {
	f := newActorLifetimeFixture(t)
	f.start(t)
	f.mu.Lock()
	writer := f.writers[0]
	f.mu.Unlock()
	_ = writer.CloseWithError(errors.New("stream lost"))
	waitDormant(t, "stream recovery", func() bool { return f.room.Connected() && f.room.SessionGeneration() == 2 })
	f.assertIdentity(t)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.bootstraps != 1 || len(f.writers) != 2 {
		t.Fatalf("bootstraps=%d streams=%d", f.bootstraps, len(f.writers))
	}
}

func TestConnectionActorTerminalRecoveryStopsAndCloseDrains(t *testing.T) {
	for _, test := range []struct {
		code  string
		cause error
	}{{"not_enrolled", ErrNotEnrolled}, {"member_dismissed", ErrMemberDismissed}, {"managed_owned", ErrManagedOwned}} {
		t.Run(test.code, func(t *testing.T) {
			f := newActorLifetimeFixture(t)
			f.callStatus, f.callCode = 401, "session_unknown"
			f.onBootstrap = func(context.Context) (*http.Response, error) { return conflict(test.code) }
			f.start(t)
			_ = f.room.do(context.Background(), http.MethodGet, "/v1/project", nil, nil, nil)
			select {
			case <-f.room.Fenced():
			case <-time.After(5 * time.Second):
				t.Fatal("terminal recovery did not fence")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			for i := 0; i < 2; i++ {
				if err := f.room.Close(ctx); err != nil {
					t.Fatalf("Close %d = %v", i, err)
				}
			}
			if !errors.Is(f.room.TerminalCause(), test.cause) || f.room.Connected() || f.room.ctx.Err() == nil {
				t.Fatalf("terminal state=%v connected=%t cancelled=%v", f.room.TerminalCause(), f.room.Connected(), f.room.ctx.Err())
			}
			if err := f.room.do(context.Background(), http.MethodGet, "/v1/project", nil, nil, nil); !errors.Is(err, errClosed) || !errors.Is(err, test.cause) {
				t.Fatalf("request after terminal fence = %v", err)
			}
			f.assertIdentity(t)
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.bootstraps != 1 {
				t.Fatalf("terminal bootstrap attempts=%d", f.bootstraps)
			}
		})
	}
}

func TestConnectionActorCloseCancelsStreamAndPreventsNewRequests(t *testing.T) {
	f := newActorLifetimeFixture(t)
	f.start(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := f.room.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if f.room.ctx.Err() == nil || f.room.Connected() || !f.room.isClosed() {
		t.Fatal("Close did not cancel and fence the actor")
	}
	f.mu.Lock()
	before := len(f.requests)
	f.mu.Unlock()
	if err := f.room.do(context.Background(), http.MethodGet, "/v1/project", nil, nil, nil); !errors.Is(err, errClosed) {
		t.Fatalf("request after Close = %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.requests) != before {
		t.Fatal("closed actor sent another request")
	}
}
