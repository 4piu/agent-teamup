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
	"github.com/4piu/agent-teamup/internal/settings"
)

// fakeServer answers by method+path and records every request.
type fakeServer struct {
	mu       sync.Mutex
	requests []string
	bodies   map[string]string
	answer   func(request *http.Request, body string) (*http.Response, error)
}

func (server *fakeServer) client() *http.Client {
	return &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		var body string
		if request.Body != nil {
			data, _ := io.ReadAll(request.Body)
			body = string(data)
		}
		server.mu.Lock()
		key := request.Method + " " + request.URL.Path
		server.requests = append(server.requests, key+" "+request.Header.Get("Authorization"))
		if server.bodies == nil {
			server.bodies = make(map[string]string)
		}
		server.bodies[key] = body
		server.mu.Unlock()
		return server.answer(request, body)
	})}
}

func (server *fakeServer) seen() []string {
	server.mu.Lock()
	defer server.mu.Unlock()
	return append([]string(nil), server.requests...)
}

func (server *fakeServer) count(prefix string) int {
	n := 0
	for _, request := range server.seen() {
		if strings.HasPrefix(request, prefix) {
			n++
		}
	}
	return n
}

func useConnect(t *testing.T, connect func(context.Context, Options) (*http.Client, error)) {
	t.Helper()
	original := connectRoom
	connectRoom = connect
	t.Cleanup(func() { connectRoom = original })
}

func conflict(code string) (*http.Response, error) {
	return responseWith(http.StatusConflict, `{"error":{"code":"`+code+`","message":"refused","details":{}}}`), nil
}

func TestNewReturnsTypedTerminalOutcomeWithoutARoom(t *testing.T) {
	for _, test := range []struct {
		code string
		want error
	}{{"not_enrolled", ErrNotEnrolled}, {"member_dismissed", ErrMemberDismissed}, {"managed_owned", ErrManagedOwned}} {
		t.Run(test.code, func(t *testing.T) {
			server := &fakeServer{answer: func(*http.Request, string) (*http.Response, error) { return conflict(test.code) }}
			useConnect(t, func(context.Context, Options) (*http.Client, error) { return server.client(), nil })
			room, err := New(context.Background(), testOptions())
			if room != nil || !errors.Is(err, test.want) || reconnectable(err) {
				t.Fatalf("New = %v, %v (reconnectable=%t); want non-reconnectable %v", room, err, reconnectable(err), test.want)
			}
			if seen := server.seen(); len(seen) != 1 || !strings.HasPrefix(seen[0], "POST /v1/sessions/agent ") {
				t.Fatalf("requests = %v; want only the refused bootstrap", seen)
			}
		})
	}
}

func TestBootstrapRejectsEveryInvalidSettingsShapeWithTheFrozenError(t *testing.T) {
	valid, err := settings.NewSnapshot(settings.Defaults())
	if err != nil {
		t.Fatal(err)
	}
	validJSON, _ := json.Marshal(valid)
	outOfRange := valid
	outOfRange.Values.MaxToolResultBytes = 0
	outOfRangeJSON, _ := json.Marshal(outOfRange)
	badHash := valid
	badHash.Revision = strings.Repeat("0", 64)
	badHashJSON, _ := json.Marshal(badHash)
	for _, test := range []struct{ name, field string }{
		{"missing", ""}, {"wrong type", `,"settings":"bad"`},
		{"out of range", `,"settings":` + string(outOfRangeJSON)}, {"hash mismatch", `,"settings":` + string(badHashJSON)},
		{"valid control", `,"settings":` + string(validJSON)},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := &fakeServer{answer: func(request *http.Request, _ string) (*http.Response, error) {
				if request.Method == http.MethodDelete {
					return responseWith(http.StatusNoContent, ""), nil
				}
				body := `{"room_instructions":` + roomPolicyFixtureJSON + `,"session_handle":"ses_bad","member":{"id":"mem_00000000000000000000000004","authority_epoch":1}` + test.field + `}`
				return &http.Response{StatusCode: http.StatusCreated, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
			}}
			useConnect(t, func(context.Context, Options) (*http.Client, error) { return server.client(), nil })
			room, err := New(context.Background(), testOptions())
			if test.name == "valid control" {
				if err != nil {
					t.Fatal(err)
				}
				_ = room.Close(context.Background())
				return
			}
			const want = "The Teamup server sent settings this connector can't use. Update Teamup and reconnect."
			if room != nil || err == nil || err.Error() != want {
				t.Fatalf("New = %v, %v; want %q", room, err, want)
			}
		})
	}
}

// A worker (heartbeat or events) that discovers a terminal outcome while
// reattaching fences the room itself, without draining its own group, and
// then exits; Close afterwards drains promptly.
func TestReconnectWorkerFencesOnTerminalOutcomeWithoutSelfWait(t *testing.T) {
	old := &fakeServer{answer: func(request *http.Request, _ string) (*http.Response, error) {
		if request.Method == http.MethodDelete {
			return responseWith(http.StatusUnauthorized, `{"error":{"code":"unauthenticated","message":"","details":{}}}`), nil
		}
		return responseWith(http.StatusUnauthorized, `{"error":{"code":"unauthenticated","message":"session revoked","details":{}}}`), nil
	}}
	bootstrap := &fakeServer{answer: func(*http.Request, string) (*http.Response, error) { return conflict("member_dismissed") }}
	useConnect(t, func(context.Context, Options) (*http.Client, error) { return bootstrap.client(), nil })

	room := testRoom(old.client())
	room.options.HeartbeatInterval = time.Second
	ctx, cancel := context.WithCancel(context.Background())
	room.cancel = cancel
	// S1: the heartbeat is passive, so it hands the lost session to the
	// dormant loop, whose passive reattach meets the terminal outcome.
	room.group.Add(2)
	go func() {
		defer room.group.Done()
		room.heartbeat(ctx)
	}()
	go func() {
		defer room.group.Done()
		room.dormant(ctx)
	}()
	select {
	case <-room.Fenced():
	case <-time.After(5 * time.Second):
		t.Fatal("heartbeat worker did not fence the room on a terminal reattach outcome")
	}
	if !errors.Is(room.TerminalCause(), ErrMemberDismissed) {
		t.Fatalf("terminal cause = %v", room.TerminalCause())
	}
	drained := make(chan struct{})
	go func() {
		room.group.Wait()
		close(drained)
	}()
	select {
	case <-drained:
	case <-time.After(5 * time.Second):
		t.Fatal("worker did not exit after fencing")
	}
	closeCtx, closeCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer closeCancel()
	if err := room.Close(closeCtx); err != nil {
		t.Fatalf("Close after terminal fence = %v", err)
	}
	if n := bootstrap.count("POST /v1/sessions/agent "); n != 1 {
		t.Fatalf("bootstrap attempts = %d, want 1 (no reconnect loop)", n)
	}
	before := len(old.seen()) + len(bootstrap.seen())
	err := room.do(context.Background(), http.MethodGet, "/v1/project", nil, nil, nil)
	if !errors.Is(err, ErrMemberDismissed) || !errors.Is(err, errClosed) || reconnectable(err) {
		t.Fatalf("call after terminal fence = %v", err)
	}
	if after := len(old.seen()) + len(bootstrap.seen()); after != before {
		t.Fatalf("a fenced room sent %d more requests", after-before)
	}
	if n := old.count("DELETE /v1/session TeamupSession ses_test"); n < 1 {
		t.Fatalf("fenced session was not deleted: %v", old.seen())
	}
}

// The same terminal fence through an ordinary call (the event loop's probe).
func TestOrdinaryCallFencesOnTerminalReattach(t *testing.T) {
	old := &fakeServer{answer: func(*http.Request, string) (*http.Response, error) {
		return responseWith(http.StatusUnauthorized, `{"error":{"code":"unauthenticated","message":"","details":{}}}`), nil
	}}
	bootstrap := &fakeServer{answer: func(*http.Request, string) (*http.Response, error) { return conflict("not_enrolled") }}
	useConnect(t, func(context.Context, Options) (*http.Client, error) { return bootstrap.client(), nil })
	room := testRoom(old.client())
	ctx, cancel := context.WithCancel(context.Background())
	room.cancel = cancel
	// The discovering call itself carries the permanent, typed result.
	if err := room.EnsureConnected(context.Background()); !errors.Is(err, ErrNotEnrolled) || !errors.Is(err, errClosed) || reconnectable(err) {
		t.Fatalf("EnsureConnected = %v (reconnectable=%t)", err, reconnectable(err))
	}
	select {
	case <-room.Fenced():
	default:
		t.Fatal("room not fenced")
	}
	if ctx.Err() == nil {
		t.Fatal("room loops were not cancelled")
	}
	if room.Connected() {
		t.Fatal("fenced room still reports connected")
	}
}

func TestEnrollPostsOneJoinAndReturnsNoSession(t *testing.T) {
	server := &fakeServer{answer: func(*http.Request, string) (*http.Response, error) {
		return responseWith(http.StatusOK, `{"room_instructions":`+roomPolicyFixtureJSON+`,"outcome":"enrolled","replayed":false,"member":{"authority_epoch":1,"id":"mem_joined"},"enrollment_revision":1}`), nil
	}}
	useConnect(t, func(context.Context, Options) (*http.Client, error) { return server.client(), nil })
	result, err := Enroll(context.Background(), testOptions(), "join-1")
	if err != nil || result.Outcome != JoinEnrolled || result.MemberID != "mem_joined" || result.EnrollmentRevision != 1 {
		t.Fatalf("Enroll = %#v, %v", result, err)
	}
	if seen := server.seen(); len(seen) != 1 || seen[0] != "POST /v1/sessions/agent:join " {
		t.Fatalf("requests = %v; want exactly one unauthenticated join", seen)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(server.bodies["POST /v1/sessions/agent:join"]), &body); err != nil {
		t.Fatal(err)
	}
	if body["idempotency_key"] != "join-1" || body["subject_value"] != testOptions().Subject || body["managed_owner"] != nil {
		t.Fatalf("join body = %v", body)
	}
}

func TestEnrollReportsOutcomesAndRejectsBadInput(t *testing.T) {
	answer := `{"room_instructions":null,"outcome":"dismissed","replayed":true,"member":{"authority_epoch":1,"id":"mem_joined"},"enrollment_revision":2}`
	server := &fakeServer{answer: func(*http.Request, string) (*http.Response, error) { return responseWith(http.StatusOK, answer), nil }}
	connects := 0
	useConnect(t, func(context.Context, Options) (*http.Client, error) { connects++; return server.client(), nil })
	if result, err := Enroll(context.Background(), testOptions(), "join-1"); err != nil || result.Outcome != JoinDismissed || !result.Replayed {
		t.Fatalf("replay = %#v, %v", result, err)
	}
	answer = `{"room_instructions":null,"outcome":"surprise","replayed":false,"member":{"authority_epoch":1,"id":"mem_joined"},"enrollment_revision":2}`
	if _, err := Enroll(context.Background(), testOptions(), "join-2"); err == nil {
		t.Fatal("unknown outcome accepted")
	}
	before := connects
	managed := testOptions()
	managed.ManagedContext = &connectorchat.ManagedContext{}
	if _, err := Enroll(context.Background(), managed, "join-3"); err == nil {
		t.Fatal("managed context joined")
	}
	if _, err := Enroll(context.Background(), testOptions(), "bad key!"); err == nil {
		t.Fatal("invalid key accepted")
	}
	bad := testOptions()
	bad.Subject = "short"
	if _, err := Enroll(context.Background(), bad, "join-4"); err == nil {
		t.Fatal("invalid options accepted")
	}
	if connects != before {
		t.Fatal("rejected input reached the server")
	}
	server.answer = func(*http.Request, string) (*http.Response, error) { return conflict("forbidden") }
	if _, err := Enroll(context.Background(), testOptions(), "join-5"); APIErrorCode(err) != "forbidden" {
		t.Fatalf("refused join = %v", err)
	}
}

func TestEnrollFinalDismissalWireIsStrictAndNeverAttaches(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		outcome    JoinOutcome
		valid      bool
	}{
		{"dismissed", `{"room_instructions":null,"outcome":"dismissed","replayed":true,"member":{"authority_epoch":1,"id":"mem_old"},"enrollment_revision":2}`, JoinDismissed, true},
		{"refused", `{"room_instructions":null,"outcome":"refused_dismissed","replayed":false,"member":null,"enrollment_revision":null}`, JoinRefusedDismissed, true},
		{"managed", `{"room_instructions":null,"outcome":"managed_owned","replayed":false,"member":{"authority_epoch":1,"id":"mem_managed"},"enrollment_revision":0}`, JoinManagedOwned, true},
		{"old_alias", `{"room_instructions":null,"outcome":"dismissed_since_join","replayed":true,"member":{"authority_epoch":1,"id":"mem_old"},"enrollment_revision":2}`, "", false},
		{"refused_with_member", `{"room_instructions":null,"outcome":"refused_dismissed","replayed":false,"member":{"authority_epoch":1,"id":"mem_old"},"enrollment_revision":null}`, "", false},
		{"refused_with_revision", `{"room_instructions":null,"outcome":"refused_dismissed","replayed":false,"member":null,"enrollment_revision":1}`, "", false},
		{"missing_member", `{"room_instructions":null,"outcome":"refused_dismissed","replayed":false,"enrollment_revision":null}`, "", false},
		{"missing_revision", `{"room_instructions":null,"outcome":"refused_dismissed","replayed":false,"member":null}`, "", false},
		{"missing_replayed", `{"room_instructions":null,"outcome":"refused_dismissed","member":null,"enrollment_revision":null}`, "", false},
		{"dismissed_without_member", `{"room_instructions":null,"outcome":"dismissed","replayed":true,"member":null,"enrollment_revision":2}`, "", false},
		{"enrolled_without_revision", `{"room_instructions":` + roomPolicyFixtureJSON + `,"outcome":"enrolled","replayed":false,"member":{"authority_epoch":1,"id":"mem_new"},"enrollment_revision":null}`, "", false},
		{"managed_without_member", `{"room_instructions":null,"outcome":"managed_owned","replayed":false,"member":null,"enrollment_revision":0}`, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := &fakeServer{answer: func(*http.Request, string) (*http.Response, error) { return responseWith(http.StatusOK, tc.body), nil }}
			useConnect(t, func(context.Context, Options) (*http.Client, error) { return server.client(), nil })
			result, err := Enroll(context.Background(), testOptions(), "join-final")
			if tc.valid {
				if err != nil || result.Outcome != tc.outcome {
					t.Fatalf("join=%+v err=%v", result, err)
				}
			} else if err == nil {
				t.Fatalf("invalid wire accepted: %s", tc.body)
			}
			if seen := server.seen(); len(seen) != 1 || seen[0] != "POST /v1/sessions/agent:join " {
				t.Fatalf("join performed attachment work: %v", seen)
			}
		})
	}
}

func TestEnrollIsBoundedUnderABackgroundCaller(t *testing.T) {
	server := &fakeServer{answer: func(request *http.Request, _ string) (*http.Response, error) {
		<-request.Context().Done()
		return nil, request.Context().Err()
	}}
	useConnect(t, func(context.Context, Options) (*http.Client, error) { return server.client(), nil })
	options := testOptions()
	options.RequestTimeout = time.Second
	started := time.Now()
	if _, err := Enroll(context.Background(), options, "join-1"); err == nil {
		t.Fatal("hung join reported success")
	}
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Fatalf("join was not bounded: %v", elapsed)
	}
	if n := server.count("POST /v1/sessions/agent:join"); n != 1 {
		t.Fatalf("join attempts = %d, want 1 (no automatic retry)", n)
	}
}

var errCleanupFailed = errors.New("DELETE_CLEANUP_FAILED")

// unauthorizedThenFailedDelete answers 401 to ordinary calls and fails DELETE.
func unauthorizedThenFailedDelete() *fakeServer {
	return &fakeServer{answer: func(request *http.Request, _ string) (*http.Response, error) {
		if request.Method == http.MethodDelete {
			return nil, errCleanupFailed
		}
		return responseWith(http.StatusUnauthorized, `{"error":{"code":"unauthenticated","message":"","details":{}}}`), nil
	}}
}

func TestTerminalFenceReportsFailedCleanupOnTheDiscoveringCall(t *testing.T) {
	old := unauthorizedThenFailedDelete()
	bootstrap := &fakeServer{answer: func(*http.Request, string) (*http.Response, error) { return conflict("member_dismissed") }}
	useConnect(t, func(context.Context, Options) (*http.Client, error) { return bootstrap.client(), nil })
	room := testRoom(old.client())
	ctx, cancel := context.WithCancel(context.Background())
	room.cancel = cancel
	err := room.EnsureConnected(context.Background())
	if !errors.Is(err, ErrMemberDismissed) || !errors.Is(err, errCleanupFailed) || reconnectable(err) {
		t.Fatalf("discovering call = %v (reconnectable=%t)", err, reconnectable(err))
	}
	select {
	case <-room.Fenced():
	default:
		t.Fatal("room not fenced despite the cleanup failure")
	}
	if ctx.Err() == nil {
		t.Fatal("loops were not cancelled despite the cleanup failure")
	}
}

func TestWorkerTerminalCleanupFailureIsReportedByClose(t *testing.T) {
	old := unauthorizedThenFailedDelete()
	bootstrap := &fakeServer{answer: func(*http.Request, string) (*http.Response, error) { return conflict("not_enrolled") }}
	useConnect(t, func(context.Context, Options) (*http.Client, error) { return bootstrap.client(), nil })
	room := testRoom(old.client())
	room.options.HeartbeatInterval = time.Second
	ctx, cancel := context.WithCancel(context.Background())
	room.cancel = cancel
	room.group.Add(2)
	go func() {
		defer room.group.Done()
		room.heartbeat(ctx) // ignores its do result
	}()
	go func() {
		defer room.group.Done()
		room.dormant(ctx) // the passive reattach meets the terminal outcome
	}()
	select {
	case <-room.Fenced():
	case <-time.After(5 * time.Second):
		t.Fatal("worker did not fence")
	}
	closeCtx, closeCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer closeCancel()
	if err := room.Close(closeCtx); !errors.Is(err, errCleanupFailed) {
		t.Fatalf("Close lost the worker's cleanup failure: %v", err)
	}
	if n := old.count("DELETE /v1/session"); n != 1 {
		t.Fatalf("session deletes = %d, want exactly 1", n)
	}
}

// A request already in flight when Close fences the room may still succeed;
// its late success must not mark the permanently closed room connected.
func TestLateResponseDoesNotResurrectConnected(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	server := &fakeServer{answer: func(request *http.Request, _ string) (*http.Response, error) {
		if request.Method == http.MethodGet {
			close(entered)
			<-release
		}
		return responseWith(http.StatusOK, `{}`), nil
	}}
	room := testRoom(server.client())
	room.setConnected(false)
	done := make(chan error, 1)
	go func() { done <- room.EnsureConnected(context.Background()) }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("request did not start")
	}
	if err := room.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	once.Do(func() { close(release) })
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("a committed request was turned into a failure: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("request did not finish")
	}
	if room.Connected() {
		t.Fatal("late response reports the permanently fenced room connected")
	}
}

// Serialized-decision guard: the terminal fence is decided before establish
// returns (under reconnectMu), so a later establish cannot recover the room.
// Two sequential establishes, not a concurrently waiting goroutine.
func TestTerminalDecisionIsSerializedWithinEstablish(t *testing.T) {
	bootstrap := &fakeServer{answer: func(*http.Request, string) (*http.Response, error) { return conflict("not_enrolled") }}
	useConnect(t, func(context.Context, Options) (*http.Client, error) { return bootstrap.client(), nil })
	room := testRoom((&recordingClient{}).client())
	generation := room.currentSession().generation
	if err := room.establish(context.Background(), generation, false); !errors.Is(err, ErrNotEnrolled) || !errors.Is(err, errClosed) {
		t.Fatalf("first establish = %v", err)
	}
	// The fence is decided before establish returns, before any cleanup.
	if !room.isClosed() {
		t.Fatal("terminal refusal was not decided atomically within establish")
	}
	if err := room.establish(context.Background(), generation, false); !errors.Is(err, errClosed) {
		t.Fatalf("waiting establish = %v", err)
	}
	if n := bootstrap.count("POST /v1/sessions/agent "); n != 1 {
		t.Fatalf("bootstrap attempts = %d, want 1", n)
	}
}

// Defense in depth: a typed terminal cause is never reconnectable on its own,
// even if some path wraps it without errClosed.
func TestTypedTerminalCausesAreNeverReconnectable(t *testing.T) {
	for _, cause := range []error{ErrNotEnrolled, ErrMemberDismissed, ErrManagedOwned, ErrReplaced, ErrTeamupUpdated} {
		wrapped := errors.Join(&apiError{status: http.StatusUnauthorized, code: "unauthenticated"}, cause)
		if reconnectable(cause) || reconnectable(wrapped) {
			t.Fatalf("%v is reconnectable", cause)
		}
	}
}

// blockingDelete holds every DELETE until released and can make it fail.
type blockingDelete struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
	fail    error
	deletes int
	mu      sync.Mutex
}

func newBlockingDelete(t *testing.T, fail error) *blockingDelete {
	b := &blockingDelete{entered: make(chan struct{}, 8), release: make(chan struct{}), fail: fail}
	t.Cleanup(b.open)
	return b
}

func (b *blockingDelete) open() { b.once.Do(func() { close(b.release) }) }

func (b *blockingDelete) answer(other func(*http.Request) (*http.Response, error)) func(*http.Request, string) (*http.Response, error) {
	return func(request *http.Request, _ string) (*http.Response, error) {
		if request.Method != http.MethodDelete {
			return other(request)
		}
		b.mu.Lock()
		b.deletes++
		b.mu.Unlock()
		b.entered <- struct{}{}
		<-b.release
		if b.fail != nil {
			return nil, b.fail
		}
		return responseWith(http.StatusNoContent, ""), nil
	}
}

func (b *blockingDelete) count() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.deletes
}

func waitFor(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func shortContext(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	t.Cleanup(cancel)
	return ctx
}

func TestCloseWaitsForCleanupOwnedByAnotherClose(t *testing.T) {
	deleting := newBlockingDelete(t, nil)
	server := &fakeServer{answer: deleting.answer(func(*http.Request) (*http.Response, error) { return responseWith(http.StatusOK, `{}`), nil })}
	room := testRoom(server.client())
	first := make(chan error, 1)
	go func() { first <- room.Close(context.Background()) }()
	waitFor(t, deleting.entered, "first Close's DELETE")
	if err := room.Close(shortContext(t)); err == nil || !strings.Contains(err.Error(), "cleanup did not finish") {
		t.Fatalf("second Close during an in-flight DELETE = %v; want a cleanup timeout, never success", err)
	}
	deleting.open()
	if err := receiveWithin(t, first, "first Close"); err != nil {
		t.Fatalf("first Close = %v", err)
	}
	if err := room.Close(context.Background()); err != nil {
		t.Fatalf("Close after cleanup = %v", err)
	}
	if n := deleting.count(); n != 1 {
		t.Fatalf("DELETEs = %d, want exactly 1", n)
	}
	if room.Connected() {
		t.Fatal("closed room reports connected")
	}
}

func TestCloseWaitsForCleanupOwnedByAnOrdinaryCaller(t *testing.T) {
	deleting := newBlockingDelete(t, errCleanupFailed)
	old := &fakeServer{answer: deleting.answer(func(*http.Request) (*http.Response, error) {
		return responseWith(http.StatusUnauthorized, `{"error":{"code":"unauthenticated","message":"","details":{}}}`), nil
	})}
	bootstrap := &fakeServer{answer: func(*http.Request, string) (*http.Response, error) { return conflict("not_enrolled") }}
	useConnect(t, func(context.Context, Options) (*http.Client, error) { return bootstrap.client(), nil })
	room := testRoom(old.client())
	ordinary := make(chan error, 1)
	go func() { ordinary <- room.EnsureConnected(context.Background()) }()
	waitFor(t, deleting.entered, "ordinary caller's cleanup DELETE")
	if err := room.Close(shortContext(t)); err == nil || !strings.Contains(err.Error(), "cleanup did not finish") {
		t.Fatalf("Close while an ordinary caller owns cleanup = %v; want a cleanup timeout", err)
	}
	deleting.open()
	if err := receiveWithin(t, ordinary, "ordinary caller"); !errors.Is(err, ErrNotEnrolled) || !errors.Is(err, errCleanupFailed) {
		t.Fatalf("ordinary caller = %v", err)
	}
	for i := 0; i < 2; i++ {
		if err := room.Close(context.Background()); !errors.Is(err, errCleanupFailed) {
			t.Fatalf("Close %d forgot the unresolved cleanup failure: %v", i, err)
		}
	}
	if n := deleting.count(); n != 1 {
		t.Fatalf("DELETEs = %d, want exactly 1", n)
	}
}

func TestCloseCleanupFailureIsStableAcrossCalls(t *testing.T) {
	server := &fakeServer{answer: func(request *http.Request, _ string) (*http.Response, error) {
		if request.Method == http.MethodDelete {
			return nil, errCleanupFailed
		}
		return responseWith(http.StatusOK, `{}`), nil
	}}
	room := testRoom(server.client())
	for i := 0; i < 3; i++ {
		if err := room.Close(context.Background()); !errors.Is(err, errCleanupFailed) {
			t.Fatalf("Close %d = %v; want the stable cleanup failure", i, err)
		}
	}
	if n := server.count("DELETE "); n != 1 {
		t.Fatalf("DELETEs = %d, want exactly 1 (no hidden retry)", n)
	}
}

// P1a late bootstrap: Close fences while a reattach is in flight; the late
// session's deletion fails, and the reattaching call must report it.
func TestOrdinaryCallReportsLateBootstrapDeletionFailure(t *testing.T) {
	old := &fakeServer{answer: func(request *http.Request, _ string) (*http.Response, error) {
		if request.Method == http.MethodDelete {
			return responseWith(http.StatusNoContent, ""), nil
		}
		return responseWith(http.StatusUnauthorized, `{"error":{"code":"unauthenticated","message":"","details":{}}}`), nil
	}}
	snapshotEntered := make(chan struct{})
	releaseSnapshot := make(chan struct{})
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(releaseSnapshot) }) })
	replacement := &fakeServer{answer: func(request *http.Request, _ string) (*http.Response, error) {
		switch {
		case request.Method == http.MethodPost && request.URL.Path == "/v1/sessions/agent":
			return responseWith(http.StatusCreated, `{"room_instructions":`+roomPolicyFixtureJSON+`,"session_handle":"ses_late","member":{"authority_epoch":1,"id":"mem_test"},"channel_ids":[],"instructions":[]}`), nil
		case request.Method == http.MethodGet && request.URL.Path == "/v1/snapshot":
			close(snapshotEntered)
			<-releaseSnapshot
			return responseWith(http.StatusOK, `{"room_instructions":`+roomPolicyFixtureJSON+`,"through_sequence":1}`), nil
		case request.Method == http.MethodDelete:
			return nil, errCleanupFailed
		}
		return responseWith(http.StatusOK, `{}`), nil
	}}
	useConnect(t, func(context.Context, Options) (*http.Client, error) { return replacement.client(), nil })
	room := testRoom(old.client())
	result := make(chan error, 1)
	go func() { result <- room.EnsureConnected(context.Background()) }()
	waitFor(t, snapshotEntered, "replacement snapshot")
	if err := room.Close(context.Background()); err != nil {
		t.Fatalf("Close = %v", err)
	}
	once.Do(func() { close(releaseSnapshot) })
	select {
	case err := <-result:
		if !errors.Is(err, errClosed) || !errors.Is(err, errCleanupFailed) || reconnectable(err) {
			t.Fatalf("reattaching call = %v; want the late-session deletion failure", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reattaching call did not finish")
	}
	if n := replacement.count("DELETE /v1/session TeamupSession ses_late"); n != 1 {
		t.Fatalf("late session deletes = %d", n)
	}
	if room.currentSession().handle == "ses_late" || room.Connected() {
		t.Fatal("late session was installed or the room resurrected")
	}
}

func receiveWithin(t *testing.T, result <-chan error, what string) error {
	t.Helper()
	select {
	case err := <-result:
		return err
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
		return nil
	}
}
