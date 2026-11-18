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
				if request.URL.Path == "/v1/events" {
					reader, writer := io.Pipe()
					go func() {
						_, _ = io.WriteString(writer, "id: 0\nevent: live.snapshot\ndata: {\"members\":[],\"cursor_reset\":true,\"cursor\":0}\n\n")
						<-request.Context().Done()
						_ = writer.CloseWithError(request.Context().Err())
					}()
					response := responseWith(http.StatusOK, "")
					response.Header.Set("Content-Type", "text/event-stream")
					response.Body = reader
					return response, nil
				}
				if request.URL.Path == "/v1/snapshot" {
					return responseWith(http.StatusOK, `{"room_instructions":`+roomPolicyFixtureJSON+`}`), nil
				}
				if request.URL.Path == "/v1/session/agent-status" {
					return responseWith(http.StatusOK, `{}`), nil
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
				if err := room.Close(context.Background()); err != nil {
					t.Fatal(err)
				}
				if server.count("DELETE /v1/session TeamupSession ses_bad") != 1 {
					t.Fatalf("valid control Close must delete the held session once: %v", server.seen())
				}
				return
			}
			const want = "The Teamup server sent settings this connector can't use. Update Teamup and reconnect."
			if room != nil || err == nil || err.Error() != want {
				t.Fatalf("New = %v, %v; want %q", room, err, want)
			}
			if server.count("DELETE /v1/session") != 0 {
				t.Fatalf("invalid settings refusal deleted a session: %v", server.seen())
			}
		})
	}
}

// A worker (heartbeat or events) that discovers a terminal outcome while
// reattaching fences the room itself, without draining its own group, and
// then exits; Close afterwards drains promptly.
func TestReconnectWorkerFencesOnTerminalOutcomeWithoutSelfWait(t *testing.T) {
	old := &fakeServer{answer: func(request *http.Request, _ string) (*http.Response, error) {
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
		room.connectionLoop(ctx)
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
	if old.count("DELETE /v1/session") != 0 || bootstrap.count("DELETE /v1/session") != 0 {
		t.Fatalf("terminal fence deleted a session: old=%v bootstrap=%v", old.seen(), bootstrap.seen())
	}
}

// An ordinary request returns its own error; the connection actor owns the
// subsequent terminal reattach decision and cancels the room.
func TestOrdinaryCallFencesOnTerminalReattach(t *testing.T) {
	f := newActorLifetimeFixture(t)
	f.callStatus, f.callCode = 401, "session_unknown"
	f.onBootstrap = func(context.Context) (*http.Response, error) { return conflict("not_enrolled") }
	f.start(t)
	err := f.room.EnsureConnected(context.Background())
	var failure *apiError
	if !errors.As(err, &failure) || failure.status != 401 || failure.code != "session_unknown" {
		t.Fatalf("triggering request = %v, want its original 401", err)
	}
	select {
	case <-f.room.Fenced():
	case <-time.After(5 * time.Second):
		t.Fatal("connection actor did not fence the room")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := f.room.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(f.room.TerminalCause(), ErrNotEnrolled) || f.room.ctx.Err() == nil || f.room.Connected() {
		t.Fatalf("cause=%v cancelled=%v connected=%t", f.room.TerminalCause(), f.room.ctx.Err(), f.room.Connected())
	}
	if err := f.room.EnsureConnected(context.Background()); !errors.Is(err, ErrNotEnrolled) || !errors.Is(err, errClosed) {
		t.Fatalf("request after actor terminal fence = %v", err)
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
		if !errors.Is(err, errSessionRetired) {
			t.Fatalf("late response was not discarded: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("request did not finish")
	}
	if room.Connected() {
		t.Fatal("late response reports the permanently fenced room connected")
	}
}

// Serialized-decision guard: the terminal fence is decided before establish
// returns, so a later establish cannot recover the room.
// Two sequential establishes, not a concurrently waiting goroutine.
func TestTerminalDecisionIsSerializedWithinEstablish(t *testing.T) {
	bootstrap := &fakeServer{answer: func(*http.Request, string) (*http.Response, error) { return conflict("not_enrolled") }}
	useConnect(t, func(context.Context, Options) (*http.Client, error) { return bootstrap.client(), nil })
	room := testRoom((&recordingClient{}).client())
	generation := room.currentSession().generation
	if err := room.establish(context.Background(), generation, ""); !errors.Is(err, ErrNotEnrolled) || !errors.Is(err, errClosed) {
		t.Fatalf("first establish = %v", err)
	}
	// The fence is decided before establish returns.
	if !room.isClosed() {
		t.Fatal("terminal refusal was not decided atomically within establish")
	}
	if err := room.establish(context.Background(), generation, ""); !errors.Is(err, errClosed) {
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

// Close wins over an actor-owned bootstrap already in flight. The original
// request keeps its 401 result; the late session is discarded without DELETE.
func TestOrdinaryCallDiscardsLateBootstrapWithoutDelete(t *testing.T) {
	f := newActorLifetimeFixture(t)
	f.callStatus, f.callCode = 401, "session_unknown"
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	f.onBootstrap = func(context.Context) (*http.Response, error) {
		close(entered)
		<-release // A response already in flight may outlive cancellation.
		return responseWith(http.StatusCreated, `{"room_instructions":`+roomPolicyFixtureJSON+`,"session_handle":"ses_late","member":{"authority_epoch":1,"id":"mem_00000000000000000000000004"},"channel_ids":[],"instructions":[]}`), nil
	}
	f.start(t)
	err := f.room.EnsureConnected(context.Background())
	var failure *apiError
	if !errors.As(err, &failure) || failure.status != 401 || failure.code != "session_unknown" {
		t.Fatalf("triggering request = %v, want its original 401", err)
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("actor bootstrap did not start")
	}
	closeCtx, cancelClose := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelClose()
	closed := make(chan error, 1)
	go func() { closed <- f.room.Close(closeCtx) }()
	select {
	case <-f.room.Fenced():
	case <-closeCtx.Done():
		t.Fatal("Close did not fence the room")
	}
	once.Do(func() { close(release) })
	if err := <-closed; err != nil {
		t.Fatalf("Close = %v", err)
	}
	if f.room.currentSession().handle == "ses_late" || f.room.Connected() || f.room.ctx.Err() == nil {
		t.Fatal("late session was installed or the room resurrected")
	}
	if err := f.room.EnsureConnected(context.Background()); !errors.Is(err, errClosed) {
		t.Fatalf("request after Close = %v", err)
	}
	if err := f.room.Close(context.Background()); err != nil {
		t.Fatalf("repeated Close = %v", err)
	}
}
