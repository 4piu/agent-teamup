package claude

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/connectors/connectortest"
	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const routerOtherSession = "223e4567-e89b-12d3-a456-426614174001"

func claudeRouterMember(subject string) string {
	sum := sha256.Sum256([]byte(subject))
	id, err := identity.GenerateFrom("mem", bytes.NewReader(sum[:]))
	if err != nil {
		panic(err)
	}
	return id
}

// routerFixture serves rooms per subject; unenrolled subjects get not_enrolled.
type routerFixture struct {
	mu       sync.Mutex
	enrolled map[string]bool
	rooms    map[string][]*fakeRoom
	builds   map[string]int
	enrolls  []string
	enrollFn func(ctx context.Context, subject string) error
}

func newRouterFixture(t *testing.T, enrolled ...string) (*Router, *routerFixture) {
	t.Helper()
	fixture := &routerFixture{enrolled: map[string]bool{}, rooms: map[string][]*fakeRoom{}, builds: map[string]int{}}
	for _, subject := range enrolled {
		fixture.enrolled[subject] = true
	}
	router, err := NewRouter(context.Background(), testSessionID, fixture.build, fixture.enroll)
	if err != nil {
		t.Fatal(err)
	}
	// Bounded: a regression that leaves teardown or a join blocked fails here
	// instead of hanging until the global test timeout.
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := router.Close(ctx); errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("router cleanup did not finish: %v", err)
		}
	})
	return router, fixture
}

func (fixture *routerFixture) build(_ context.Context, subject string) (Room, error) {
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	fixture.builds[subject]++
	if !fixture.enrolled[subject] {
		return nil, fmt.Errorf("bootstrap: %w", localroom.ErrNotEnrolled)
	}
	room := &fakeRoom{attachment: connectorchat.Attachment{AuthorityEpoch: 1, MemberID: claudeRouterMember(subject), NativeSubject: subject}, connected: true}
	fixture.rooms[subject] = append(fixture.rooms[subject], room)
	return room, nil
}

func (fixture *routerFixture) enroll(ctx context.Context, subject, key string) (localroom.JoinResult, error) {
	fixture.mu.Lock()
	hook := fixture.enrollFn
	fixture.mu.Unlock()
	if hook != nil {
		if err := hook(ctx, subject); err != nil {
			return localroom.JoinResult{}, err
		}
	}
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	fixture.enrolls = append(fixture.enrolls, subject+"/"+key)
	fixture.enrolled[subject] = true
	return localroom.JoinResult{AuthorityEpoch: 1, Outcome: localroom.JoinEnrolled, MemberID: claudeRouterMember(subject), EnrollmentRevision: 1}, nil
}

func (fixture *routerFixture) state(subject string) (builds int, rooms []*fakeRoom) {
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	return fixture.builds[subject], append([]*fakeRoom(nil), fixture.rooms[subject]...)
}

func (fixture *routerFixture) enrollCount() int {
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	return len(fixture.enrolls)
}

func roomClosed(room *fakeRoom) int {
	room.mu.Lock()
	defer room.mu.Unlock()
	return room.closed
}

func sendTo(router *Router, sessionID string) error {
	connector, err := router.resolve(sessionID)
	if err != nil {
		return err
	}
	_, _, err = connector.send(context.Background(), nil, connectorchat.SendRequest{IdempotencyKey: "k", ChannelID: "chn", RecipientMemberIDs: []string{"mem"}, Text: "x"})
	return err
}

// modelRequest carries Claude's model-call metadata; hook calls have none.
func modelRequest() *mcp.CallToolRequest {
	return &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Meta: mcp.Meta{"claudecode/toolUseId": "toolu_x", "progressToken": 1}}}
}

func switchTo(t *testing.T, router *Router, subject string) {
	t.Helper()
	if _, _, err := router.sessionCheck(context.Background(), nil, sessionCheckInput{NativeSubject: subject}); err != nil {
		t.Fatal(err)
	}
}

func TestRouterRequiresAValidSessionID(t *testing.T) {
	router, fixture := newRouterFixture(t, testSessionID)
	for _, value := range []string{"", "not-a-uuid", strings.ToUpper(testSessionID)} {
		if _, err := router.resolve(value); !errors.Is(err, errSessionIDRequired) {
			t.Fatalf("session_id %q accepted: %v", value, err)
		}
	}
	if builds, _ := fixture.state(testSessionID); builds != 0 {
		t.Fatal("an invalid session_id reached the server")
	}
}

func TestRouterSessionCheckResumeOpensResolvedConnectorGate(t *testing.T) {
	router, _ := newRouterFixture(t, testSessionID)
	router.EnablePush(func(ctx context.Context, subject string) (*Connector, error) {
		port := newOwnDeliveryPort(subject, "socket", nil)
		return newFixtureOwnConnector(ctx, subject, func(context.Context, string) (Room, error) {
			return newDeliveryRoomFor(subject, claudeRouterMember(subject)), nil
		}, port)
	})
	if _, _, err := router.sessionCheck(context.Background(), nil, sessionCheckInput{NativeSubject: testSessionID, Source: "resume"}); err != nil {
		t.Fatal(err)
	}
	connector, err := router.resolve(testSessionID)
	if err != nil {
		t.Fatal(err)
	}
	if connector.ownPort.State().Busy {
		t.Fatal("router SessionStart resume did not open the resolved connector gate")
	}
}

func TestLiveSessionCheckCompactLeavesGateBusy(t *testing.T) {
	port := newOwnDeliveryPort(testSessionID, "socket", nil)
	connector, err := newFixtureOwnConnector(context.Background(), testSessionID, func(context.Context, string) (Room, error) {
		return newDeliveryRoomFor(testSessionID, "mem_claude"), nil
	}, port)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := connector.sessionCheck(context.Background(), nil, sessionCheckInput{NativeSubject: testSessionID, Source: "compact"}); err != nil {
		t.Fatal(err)
	}
	if !port.State().Busy {
		t.Fatal("SessionStart compact opened the delivery gate")
	}
}

func TestRouterServesOnlyTheCurrentConversation(t *testing.T) {
	router, fixture := newRouterFixture(t, testSessionID, routerOtherSession)
	if err := sendTo(router, routerOtherSession); err == nil || !strings.Contains(err.Error(), "not the conversation this Claude process currently serves") {
		t.Fatalf("non-current call = %v", err)
	}
	if builds, _ := fixture.state(routerOtherSession); builds != 0 {
		t.Fatal("a non-current call reached the server")
	}
	if err := sendTo(router, testSessionID); err != nil {
		t.Fatal(err)
	}
}

func TestRouterUnjoinedConversationIsToldToJoin(t *testing.T) {
	router, _ := newRouterFixture(t)
	err := sendTo(router, testSessionID)
	if !errors.Is(err, localroom.ErrNotEnrolled) || !strings.Contains(err.Error(), "join") {
		t.Fatalf("unjoined send = %v", err)
	}
}

// After a switch the old conversation is offline and stays offline: a late
// call naming it is refused rather than reattaching it.
func TestRouterSwitchTakesThePreviousConversationOffline(t *testing.T) {
	router, fixture := newRouterFixture(t, testSessionID, routerOtherSession)
	if err := sendTo(router, testSessionID); err != nil {
		t.Fatal(err)
	}
	switchTo(t, router, routerOtherSession)
	_, a := fixture.state(testSessionID)
	if len(a) != 1 || roomClosed(a[0]) == 0 {
		t.Fatal("switched-away conversation not closed")
	}
	if err := sendTo(router, testSessionID); err == nil || !strings.Contains(err.Error(), "not the conversation") {
		t.Fatalf("late call for the old conversation = %v", err)
	}
	if builds, _ := fixture.state(testSessionID); builds != 1 {
		t.Fatal("a late old call reattached the old conversation")
	}
	if err := sendTo(router, routerOtherSession); err != nil {
		t.Fatalf("new current conversation = %v", err)
	}
	// Switching back makes the first conversation current again.
	switchTo(t, router, testSessionID)
	if err := sendTo(router, testSessionID); err != nil {
		t.Fatalf("resumed conversation = %v", err)
	}
	_, b := fixture.state(routerOtherSession)
	if roomClosed(b[0]) == 0 {
		t.Fatal("second switch did not close the other conversation")
	}
}

func TestRouterSessionEventNeverCreatesAnAttachment(t *testing.T) {
	router, fixture := newRouterFixture(t, testSessionID)
	_, output, err := router.sessionEvent(context.Background(), nil, sessionEventInput{NativeSubject: testSessionID, Event: "stop"})
	if err != nil || output.Observed {
		t.Fatalf("event for an unattached conversation = %#v, %v", output, err)
	}
	if builds, _ := fixture.state(testSessionID); builds != 0 {
		t.Fatal("a lifecycle hook created an attachment")
	}
	if err := sendTo(router, testSessionID); err != nil {
		t.Fatal(err)
	}
	if _, output, err = router.sessionEvent(context.Background(), nil, sessionEventInput{NativeSubject: testSessionID, Event: "stop"}); err != nil || !output.Observed {
		t.Fatalf("event for the attached conversation = %#v, %v", output, err)
	}
	if _, output, err = router.sessionEvent(context.Background(), nil, sessionEventInput{NativeSubject: routerOtherSession, Event: "stop"}); err != nil || output.Observed {
		t.Fatalf("event for a non-current conversation = %#v, %v", output, err)
	}
}

// A conversation that was refused (not joined) holds no room; a later hook
// event must not attach it.
func TestRouterSessionEventDoesNotAttachAnUnboundConversation(t *testing.T) {
	router, fixture := newRouterFixture(t)
	if err := sendTo(router, testSessionID); !errors.Is(err, localroom.ErrNotEnrolled) {
		t.Fatal(err)
	}
	fixture.mu.Lock()
	fixture.enrolled[testSessionID] = true // joined elsewhere meanwhile
	fixture.mu.Unlock()
	connector, err := router.resolve(testSessionID)
	if err != nil {
		t.Fatal(err)
	}
	connector.clearRefusal()
	if _, output, err := router.sessionEvent(context.Background(), nil, sessionEventInput{NativeSubject: testSessionID, Event: "stop"}); err != nil || output.Observed {
		t.Fatalf("event = %#v, %v", output, err)
	}
	if builds, _ := fixture.state(testSessionID); builds != 1 {
		t.Fatalf("a lifecycle hook attached the conversation (builds=%d)", builds)
	}
}

func TestRouterHookEntriesRejectModelCalls(t *testing.T) {
	router, fixture := newRouterFixture(t, testSessionID, routerOtherSession)
	if err := sendTo(router, testSessionID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := router.sessionCheck(context.Background(), modelRequest(), sessionCheckInput{NativeSubject: routerOtherSession}); err == nil {
		t.Fatal("a model call switched the conversation")
	}
	if _, _, err := router.sessionEvent(context.Background(), modelRequest(), sessionEventInput{NativeSubject: testSessionID, Event: "stop"}); err == nil {
		t.Fatal("a model call reported a lifecycle event")
	}
	if _, _, err := router.sessionEvent(context.Background(), nil, sessionEventInput{NativeSubject: testSessionID, Event: "invented"}); err == nil {
		t.Fatal("a malformed event was accepted")
	}
	// Nothing changed: the startup conversation is still current and attached.
	_, a := fixture.state(testSessionID)
	if roomClosed(a[0]) != 0 {
		t.Fatal("a rejected model call retired the attachment")
	}
	if err := sendTo(router, testSessionID); err != nil {
		t.Fatalf("current conversation after rejected calls = %v", err)
	}
	if _, _, err := router.join(context.Background(), nil, claudeJoinInput{SessionID: routerOtherSession, IdempotencyKey: "j1"}); err == nil || fixture.enrollCount() != 0 {
		t.Fatalf("invented ID joined: %v", err)
	}
}

func TestRouterJoinOnlyTheCurrentConversation(t *testing.T) {
	router, fixture := newRouterFixture(t)
	if _, _, err := router.join(context.Background(), nil, claudeJoinInput{SessionID: routerOtherSession, IdempotencyKey: "j1"}); err == nil || !strings.Contains(err.Error(), "not the conversation") {
		t.Fatalf("join of a non-current ID = %v", err)
	}
	if fixture.enrollCount() != 0 {
		t.Fatal("a non-current ID reached enrollment")
	}
	_, output, err := router.join(context.Background(), nil, claudeJoinInput{SessionID: testSessionID, IdempotencyKey: "j1"})
	if err != nil || output.Outcome != "joined_ready" || output.MemberID == "" {
		t.Fatalf("startup join = %#v, %v", output, err)
	}
	switchTo(t, router, routerOtherSession)
	if _, output, err = router.join(context.Background(), nil, claudeJoinInput{SessionID: routerOtherSession, IdempotencyKey: "j2"}); err != nil || output.Outcome != "joined_ready" {
		t.Fatalf("join after a switch = %#v, %v", output, err)
	}
}

func TestRouterJoinValidatesInputAndClearsAnEarlierRefusal(t *testing.T) {
	router, fixture := newRouterFixture(t)
	if _, _, err := router.join(context.Background(), nil, claudeJoinInput{IdempotencyKey: "j1"}); !errors.Is(err, errSessionIDRequired) {
		t.Fatalf("join without session_id = %v", err)
	}
	if _, _, err := router.join(context.Background(), nil, claudeJoinInput{SessionID: testSessionID, IdempotencyKey: "bad key"}); !errors.Is(err, connectorchat.ErrInvalidJoinKey) {
		t.Fatalf("bad key = %v", err)
	}
	if err := sendTo(router, testSessionID); !errors.Is(err, localroom.ErrNotEnrolled) {
		t.Fatal(err)
	}
	if _, output, err := router.join(context.Background(), nil, claudeJoinInput{SessionID: testSessionID, IdempotencyKey: "j1"}); err != nil || output.Outcome != "joined_ready" {
		t.Fatalf("join after a cached refusal = %#v, %v", output, err)
	}
	if err := sendTo(router, testSessionID); err != nil {
		t.Fatalf("send after join = %v", err)
	}
	if builds, _ := fixture.state(testSessionID); builds != 2 {
		t.Fatalf("builds = %d", builds)
	}
}

func TestRouterClosedRefusesJoinBeforeEnrollment(t *testing.T) {
	router, fixture := newRouterFixture(t)
	if err := router.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := router.join(context.Background(), nil, claudeJoinInput{SessionID: testSessionID, IdempotencyKey: "j1"}); !errors.Is(err, errRouterClosed) {
		t.Fatalf("join after close = %v", err)
	}
	if fixture.enrollCount() != 0 {
		t.Fatal("a closed router wrote a membership")
	}
}

func TestRouterFinalDismissalJoinOutcomesNeverAttach(t *testing.T) {
	for _, outcome := range []localroom.JoinOutcome{localroom.JoinDismissed, localroom.JoinRefusedDismissed, localroom.JoinManagedOwned} {
		t.Run(string(outcome), func(t *testing.T) {
			router, fixture := newRouterFixture(t)
			router.enroll = func(context.Context, string, string) (localroom.JoinResult, error) {
				return localroom.JoinResult{Outcome: outcome}, nil
			}
			_, result, err := router.join(context.Background(), nil, claudeJoinInput{SessionID: testSessionID, IdempotencyKey: "refused"})
			builds, _ := fixture.state(testSessionID)
			if err != nil || result.Outcome != string(outcome) || builds != 0 {
				t.Fatalf("refused join attached: result=%+v builds=%d err=%v", result, builds, err)
			}
		})
	}
}

// Close cancels an in-flight enrollment and waits for it.
func TestRouterCloseCancelsAnInFlightJoin(t *testing.T) {
	router, fixture := newRouterFixture(t)
	entered := make(chan struct{})
	cancelled := make(chan struct{})
	enrollmentExited := make(chan struct{})
	// release frees the enrollment on every exit, independently of the
	// cancellation under test, so a broken cancel fails an assertion below
	// rather than hanging cleanup.
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	fixture.mu.Lock()
	fixture.enrollFn = func(ctx context.Context, _ string) error {
		defer close(enrollmentExited)
		close(entered)
		select {
		case <-ctx.Done():
			close(cancelled)
			<-release // Cancellation alone is deliberately not completion.
			return ctx.Err()
		case <-release:
			return errors.New("released by test cleanup")
		}
	}
	fixture.mu.Unlock()
	result := make(chan error, 1)
	go func() {
		_, _, err := router.join(context.Background(), nil, claudeJoinInput{SessionID: testSessionID, IdempotencyKey: "j1"})
		result <- err
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("join did not reach enrollment")
	}
	closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	closed := make(chan error, 1)
	go func() { closed <- router.Close(closeCtx) }()
	select {
	case <-cancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not cancel enrollment")
	}
	select {
	case err := <-closed:
		t.Fatalf("Close returned with enrollment still held: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	unblock()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatalf("close = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not finish after enrollment was released")
	}
	select {
	case <-enrollmentExited:
	default:
		t.Fatal("Close returned before enrollment completed")
	}
	// Router's WaitGroup finishes inside join. The caller's subsequent send
	// has no happens-before relationship with Close returning, so wait for it
	// boundedly instead of assuming the scheduler has already run the caller.
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled join = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled join caller did not return")
	}
	if fixture.enrollCount() != 0 {
		t.Fatal("a cancelled enrollment was recorded")
	}
}

// Native push goes only to the current conversation, and a new pump never
// starts while the previous conversation's pump is still running.
func TestRouterPushFollowsTheCurrentConversationWithoutOverlap(t *testing.T) {
	router, _ := newRouterFixture(t, testSessionID, routerOtherSession)
	submitter := &stuckSubmitter{entered: make(chan context.Context, 4), release: make(chan struct{})}
	t.Cleanup(submitter.unblock)
	var mu sync.Mutex
	pushed := map[string]int{}
	router.EnablePush(func(ctx context.Context, subject string) (*Connector, error) {
		mu.Lock()
		pushed[subject]++
		mu.Unlock()
		driver, err := newFixtureOwnPort(subject, submitter)
		if err != nil {
			return nil, err
		}
		return newFixtureOwnConnector(ctx, subject, func(context.Context, string) (Room, error) {
			return &deliveryRoom{fakeRoom: fakeRoom{attachment: connectorchat.Attachment{AuthorityEpoch: 1, MemberID: claudeRouterMember(subject), NativeSubject: subject}, connected: true}, prompts: seededPrompts()}, nil
		}, driver)
	})
	pushCount := func(subject string) int {
		mu.Lock()
		defer mu.Unlock()
		return pushed[subject]
	}
	connector, err := router.resolve(testSessionID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := connector.readyBYOC(); err != nil {
		t.Fatal(err)
	}
	_ = submitter.waitEntered(t) // the startup conversation's pump is stuck in a native call
	// Switch with a short bound: the old pump cannot drain in time.
	shortCtx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	_, _, _ = router.sessionCheck(shortCtx, nil, sessionCheckInput{NativeSubject: routerOtherSession})
	cancel()
	if _, err := router.resolve(routerOtherSession); !errors.Is(err, errDeliveryStopping) {
		t.Fatalf("new pump while the old one still runs = %v", err)
	}
	if pushCount(routerOtherSession) != 0 {
		t.Fatal("a push connector was built while the old pump still ran")
	}
	submitter.unblock()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := router.resolve(routerOtherSession); err == nil {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("new conversation never got its attachment: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if pushCount(routerOtherSession) != 1 || pushCount(testSessionID) != 1 {
		t.Fatalf("push builds: other=%d startup=%d", pushCount(routerOtherSession), pushCount(testSessionID))
	}
}

func TestSessionContextHookOutput(t *testing.T) {
	var output bytes.Buffer
	input := `{"session_id":"` + testSessionID + `","hook_event_name":"SessionStart","source":"resume"}`
	if err := RunSessionContext(strings.NewReader(input), &output, io.Discard); err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		HookSpecificOutput struct {
			HookEventName     string `json:"hookEventName"`
			AdditionalContext string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(output.Bytes(), &decoded); err != nil || decoded.HookSpecificOutput.HookEventName != "SessionStart" ||
		!strings.Contains(decoded.HookSpecificOutput.AdditionalContext, "Teamup session_id: "+testSessionID) {
		t.Fatalf("hook output = %s, %v", output.String(), err)
	}
	for _, bad := range []string{``, `not json`, `{"session_id":"x","hook_event_name":"SessionStart"}`, `{"session_id":"` + testSessionID + `","hook_event_name":"Stop"}`} {
		output.Reset()
		if err := RunSessionContext(strings.NewReader(bad), &output, io.Discard); err != nil || output.Len() != 0 {
			t.Fatalf("malformed %q produced %q, %v", bad, output.String(), err)
		}
	}
}

// Through the real MCP layer: the Claude room tools advertise a required
// session_id alongside the flattened shared fields, and route by it.
func TestRouterToolsOverMCP(t *testing.T) {
	router, fixture := newRouterFixture(t, testSessionID)
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = router.NewServer().Run(ctx, serverTransport) }()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	tools, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	connectortest.AssertToolSurface(t, tools.Tools, "join", "read_instructions", "message")
	for _, tool := range tools.Tools {
		schema, _ := json.Marshal(tool.InputSchema)
		var decoded struct {
			Required []string `json:"required"`
		}
		_ = json.Unmarshal(schema, &decoded)
		found := false
		for _, name := range decoded.Required {
			found = found || name == "session_id"
		}
		if !found {
			t.Fatalf("%s does not require session_id: %s", tool.Name, schema)
		}
		if tool.Name == "send" && (!bytes.Contains(schema, []byte(`"idempotency_key"`)) || !bytes.Contains(schema, []byte(`"recipient_member_ids"`)) || !bytes.Contains(schema, []byte(`"reply_by"`)) || !bytes.Contains(schema, []byte(`"reply_within_ms"`)) || !bytes.Contains(schema, []byte(`"minimum":1`))) {
			t.Fatalf("send schema lost the shared fields: %s", schema)
		}
	}
	for tool, args := range map[string]map[string]any{
		"session_check": {"native_subject": testSessionID, "source": "clear"},
		"session_event": {"native_subject": testSessionID, "event": "stop"},
	} {
		hook, err := session.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil || hook.IsError {
			t.Fatalf("%s = %+v, %v", tool, hook, err)
		}
	}
	if _, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "unknown_hook"}); err == nil || !strings.Contains(err.Error(), `unknown tool "unknown_hook"`) {
		t.Fatalf("unknown tool = %v", err)
	}
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "send", Arguments: map[string]any{
		"session_id": testSessionID, "idempotency_key": "k", "channel_id": "chn", "recipient_member_ids": []string{"mem"}, "text": "x",
	}})
	if err != nil || result.IsError {
		t.Fatalf("send = %#v, %v", result, err)
	}
	if _, rooms := fixture.state(testSessionID); len(rooms) != 1 || rooms[0].sendCalls != 1 {
		t.Fatal("send did not reach the conversation's room")
	}
	result, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "send", Arguments: map[string]any{
		"idempotency_key": "k", "channel_id": "chn", "recipient_member_ids": []string{"mem"}, "text": "x",
	}})
	if err == nil && !result.IsError {
		t.Fatal("send without session_id succeeded")
	}
}

// Close accounts for a retired attachment whose pump is still draining: it
// reports the bounded wait honestly, and succeeds once the pump has stopped.
func TestRouterCloseWaitsForARetiredDrainingPump(t *testing.T) {
	router, _ := newRouterFixture(t, testSessionID, routerOtherSession)
	submitter := &stuckSubmitter{entered: make(chan context.Context, 4), release: make(chan struct{})}
	t.Cleanup(submitter.unblock)
	router.EnablePush(func(ctx context.Context, subject string) (*Connector, error) {
		driver, err := newFixtureOwnPort(subject, submitter)
		if err != nil {
			return nil, err
		}
		return newFixtureOwnConnector(ctx, subject, func(context.Context, string) (Room, error) {
			return &deliveryRoom{fakeRoom: fakeRoom{attachment: connectorchat.Attachment{AuthorityEpoch: 1, MemberID: claudeRouterMember(subject), NativeSubject: subject}, connected: true}, prompts: seededPrompts()}, nil
		}, driver)
	})
	connector, err := router.resolve(testSessionID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := connector.readyBYOC(); err != nil {
		t.Fatal(err)
	}
	_ = submitter.waitEntered(t)
	shortCtx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	_, _, _ = router.sessionCheck(shortCtx, nil, sessionCheckInput{NativeSubject: routerOtherSession})
	cancel()
	closeCtx, cancelClose := context.WithTimeout(context.Background(), 50*time.Millisecond)
	if err := router.Close(closeCtx); err == nil {
		cancelClose()
		t.Fatal("Close claimed success while a retired pump was still running")
	}
	cancelClose()
	submitter.unblock()
	finalCtx, cancelFinal := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelFinal()
	if err := router.Close(finalCtx); err != nil {
		t.Fatalf("Close after the pump stopped = %v", err)
	}
}

var errFixtureStopping = errors.New("server is stopping")

// A join that meets an idle-stopping server retries with the same key.
func TestRouterJoinRetriesAStoppingServer(t *testing.T) {
	router, fixture := newRouterFixture(t)
	router.stopping = func(err error) bool { return errors.Is(err, errFixtureStopping) }
	attempts := 0
	fixture.mu.Lock()
	fixture.enrollFn = func(context.Context, string) error {
		attempts++
		if attempts < 3 {
			return errFixtureStopping
		}
		return nil
	}
	fixture.mu.Unlock()
	_, output, err := router.join(context.Background(), nil, claudeJoinInput{SessionID: testSessionID, IdempotencyKey: "j1"})
	if err != nil || output.Outcome != "joined_ready" || attempts != 3 {
		t.Fatalf("join = %#v, %v after %d attempts", output, err, attempts)
	}
	if strings.Join(fixture.enrolls, ",") != testSessionID+"/j1" {
		t.Fatalf("enrollments = %v", fixture.enrolls)
	}
	// Any other error is not retried.
	attempts = 0
	other := errors.New("forbidden")
	fixture.mu.Lock()
	fixture.enrollFn = func(context.Context, string) error { attempts++; return other }
	fixture.mu.Unlock()
	if _, _, err := router.join(context.Background(), nil, claudeJoinInput{SessionID: testSessionID, IdempotencyKey: "j2"}); !errors.Is(err, other) || attempts != 1 {
		t.Fatalf("non-stopping error = %v after %d attempts", err, attempts)
	}
}

// The stopping retry is bounded, and cancellation during a backoff ends it.
func TestRouterJoinRetryIsBoundedAndCancellable(t *testing.T) {
	router, fixture := newRouterFixture(t)
	router.stopping = func(err error) bool { return errors.Is(err, errFixtureStopping) }
	router.joinBackoff = func(int) time.Duration { return time.Millisecond }
	var attempts int
	fixture.mu.Lock()
	fixture.enrollFn = func(context.Context, string) error { attempts++; return errFixtureStopping }
	fixture.mu.Unlock()
	if _, _, err := router.join(context.Background(), nil, claudeJoinInput{SessionID: testSessionID, IdempotencyKey: "j1"}); !errors.Is(err, errFixtureStopping) || attempts != maxJoinAttempts {
		t.Fatalf("always-stopping join = %v after %d attempts", err, attempts)
	}
	router.joinBackoff = func(int) time.Duration { return time.Hour }
	attempts = 0
	ctx, cancel := context.WithCancel(context.Background())
	fixture.mu.Lock()
	fixture.enrollFn = func(context.Context, string) error {
		attempts++
		cancel() // the caller goes away while the join waits to retry
		return errFixtureStopping
	}
	fixture.mu.Unlock()
	result := make(chan error, 1)
	go func() {
		_, _, err := router.join(ctx, nil, claudeJoinInput{SessionID: testSessionID, IdempotencyKey: "j2"})
		result <- err
	}()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) || attempts != 1 {
			t.Fatalf("join cancelled during backoff = %v after %d attempts", err, attempts)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancellation during backoff did not end the join")
	}
	if fixture.enrollCount() != 0 {
		t.Fatal("a refused join was recorded")
	}
}

// pushRouter enables push with rooms from roomFor and native submissions
// through submitter, counting push connectors built per subject.
func pushRouter(t *testing.T, router *Router, submitter TerminalSubmitter, roomFor func(ctx context.Context, subject string) (Room, error)) func(subject string) int {
	t.Helper()
	var mu sync.Mutex
	pushed := map[string]int{}
	router.EnablePush(func(ctx context.Context, subject string) (*Connector, error) {
		mu.Lock()
		pushed[subject]++
		mu.Unlock()
		driver, err := newFixtureOwnPort(subject, submitter)
		if err != nil {
			return nil, err
		}
		return newFixtureOwnConnector(ctx, subject, roomFor, driver)
	})
	return func(subject string) int {
		mu.Lock()
		defer mu.Unlock()
		return pushed[subject]
	}
}

func newDeliveryRoom(subject string) *deliveryRoom {
	return &deliveryRoom{fakeRoom: fakeRoom{attachment: connectorchat.Attachment{AuthorityEpoch: 1, MemberID: claudeRouterMember(subject), NativeSubject: subject}, connected: true}, prompts: seededPrompts()}
}

func eventually(t *testing.T, what string, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !check() {
		if time.Now().After(deadline) {
			t.Fatalf("%s never happened", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A retirement blocks the next push connector from the moment it is recorded,
// before the old connector is even fenced: here the old attachment is still
// inside its setup when the switch arrives.
func TestRouterPushWaitsForARetirementStillInSetup(t *testing.T) {
	router, _ := newRouterFixture(t)
	setupEntered := make(chan struct{})
	setupRelease := make(chan struct{})
	var releaseOnce sync.Once
	releaseSetup := func() { releaseOnce.Do(func() { close(setupRelease) }) }
	t.Cleanup(releaseSetup)
	submitter := &stuckSubmitter{entered: make(chan context.Context, 8), release: make(chan struct{})}
	submitter.unblock()
	pushCount := pushRouter(t, router, submitter, func(_ context.Context, subject string) (Room, error) {
		if subject == testSessionID {
			close(setupEntered)
			<-setupRelease // setup that ignores cancellation, holding the old connector's lock
		}
		return newDeliveryRoom(subject), nil
	})
	connector, err := router.resolve(testSessionID)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = connector.readyBYOC() }()
	select {
	case <-setupEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("the old setup never started")
	}
	switched := make(chan error, 1)
	go func() {
		_, _, err := router.sessionCheck(context.Background(), nil, sessionCheckInput{NativeSubject: routerOtherSession})
		switched <- err
	}()
	eventually(t, "the switch", func() bool { return router.currentSubject() == routerOtherSession })
	if _, err := router.resolve(routerOtherSession); !errors.Is(err, errDeliveryStopping) {
		t.Fatalf("push connector while the old one is unfenced = %v", err)
	}
	if pushCount(routerOtherSession) != 0 {
		t.Fatal("a push connector was built before the old one was retired")
	}
	releaseSetup()
	select {
	case err := <-switched:
		if err != nil {
			t.Fatalf("switch = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the switch never finished")
	}
	if _, err := router.resolve(routerOtherSession); err != nil {
		t.Fatalf("after retirement completed = %v", err)
	}
}

// A second switch back to the first conversation must not start a new pump
// for it while its previous retirement is still draining.
func TestRouterSwitchBackWaitsForTheEarlierRetirement(t *testing.T) {
	router, _ := newRouterFixture(t)
	submitter := &stuckSubmitter{entered: make(chan context.Context, 8), release: make(chan struct{})}
	t.Cleanup(submitter.unblock)
	pushCount := pushRouter(t, router, submitter, func(_ context.Context, subject string) (Room, error) { return newDeliveryRoom(subject), nil })
	connector, err := router.resolve(testSessionID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := connector.readyBYOC(); err != nil {
		t.Fatal(err)
	}
	_ = submitter.waitEntered(t)
	shortCtx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, _, err := router.sessionCheck(shortCtx, nil, sessionCheckInput{NativeSubject: routerOtherSession}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("switch with a stuck pump = %v", err)
	}
	switchTo(t, router, testSessionID) // nothing attached to retire
	if _, err := router.resolve(testSessionID); !errors.Is(err, errDeliveryStopping) {
		t.Fatalf("new pump for a conversation whose old pump still runs = %v", err)
	}
	if pushCount(testSessionID) != 1 {
		t.Fatal("a second push connector was built while the first still drained")
	}
	submitter.unblock()
	eventually(t, "the new attachment", func() bool { _, err := router.resolve(testSessionID); return err == nil })
}

// closeBlockingRoom holds its cleanup until released and then reports err.
type closeBlockingRoom struct {
	enterOnce sync.Once
	*deliveryRoom
	entered chan struct{}
	release chan struct{}
	err     error
}

func (room *closeBlockingRoom) Close(ctx context.Context) error {
	_ = room.deliveryRoom.Close(ctx)
	room.enterOnce.Do(func() { close(room.entered) })
	<-room.release
	return room.err
}

// Room cleanup belongs to the retirement: a new pump waits for it, and its
// failure is reported to the switch and, stably, to every Close.
func TestRouterRetirementIncludesRoomCleanupAndKeepsItsOutcome(t *testing.T) {
	router, _ := newRouterFixture(t)
	submitter := &stuckSubmitter{entered: make(chan context.Context, 8), release: make(chan struct{})}
	submitter.unblock()
	cleanupErr := errors.New("detach failed")
	old := &closeBlockingRoom{deliveryRoom: newDeliveryRoom(testSessionID), entered: make(chan struct{}), release: make(chan struct{}), err: cleanupErr}
	var releaseOnce sync.Once
	releaseCleanup := func() { releaseOnce.Do(func() { close(old.release) }) }
	t.Cleanup(releaseCleanup)
	pushRouter(t, router, submitter, func(_ context.Context, subject string) (Room, error) {
		if subject == testSessionID {
			return old, nil
		}
		return newDeliveryRoom(subject), nil
	})
	connector, err := router.resolve(testSessionID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := connector.readyBYOC(); err != nil {
		t.Fatal(err)
	}
	switched := make(chan error, 1)
	go func() {
		_, _, err := router.sessionCheck(context.Background(), nil, sessionCheckInput{NativeSubject: routerOtherSession})
		switched <- err
	}()
	select {
	case <-old.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the old room cleanup never started")
	}
	if _, err := router.resolve(routerOtherSession); !errors.Is(err, errDeliveryStopping) {
		t.Fatalf("push connector during the old room's cleanup = %v", err)
	}
	releaseCleanup()
	select {
	case err := <-switched:
		if !errors.Is(err, cleanupErr) {
			t.Fatalf("switch = %v, want the cleanup failure", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the switch never finished")
	}
	if _, err := router.resolve(routerOtherSession); err != nil {
		t.Fatalf("after cleanup finished = %v", err)
	}
	for i := 0; i < 2; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := router.Close(ctx)
		cancel()
		if !errors.Is(err, cleanupErr) || errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("close %d = %v, want only the stable cleanup failure", i, err)
		}
	}
}

// A Close that times out keeps ownership of the unfinished retirement: a
// repeated Close before the pump drains still fails, and concurrent Closes
// both wait for the same completion.
func TestRouterRepeatedAndConcurrentCloseShareTheRetirement(t *testing.T) {
	router, _ := newRouterFixture(t)
	submitter := &stuckSubmitter{entered: make(chan context.Context, 8), release: make(chan struct{})}
	t.Cleanup(submitter.unblock)
	pushRouter(t, router, submitter, func(_ context.Context, subject string) (Room, error) { return newDeliveryRoom(subject), nil })
	connector, err := router.resolve(testSessionID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := connector.readyBYOC(); err != nil {
		t.Fatal(err)
	}
	_ = submitter.waitEntered(t)
	shortCtx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	_, _, _ = router.sessionCheck(shortCtx, nil, sessionCheckInput{NativeSubject: routerOtherSession})
	cancel()
	for i := 0; i < 2; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		err := router.Close(ctx)
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("close %d before the pump drained = %v", i, err)
		}
	}
	results := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			results <- router.Close(ctx)
		}()
	}
	select {
	case err := <-results:
		t.Fatalf("a concurrent Close returned before the pump drained: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	submitter.unblock()
	for i := 0; i < 2; i++ {
		select {
		case err := <-results:
			if err != nil {
				t.Fatalf("concurrent close after the drain = %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("a concurrent close never finished")
		}
	}
}

func expiredContext() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

// A completed retirement reports its outcome even to a waiter whose context
// has already expired; an unfinished one still times out.
func TestRetirementWaitPrefersACompletedOutcome(t *testing.T) {
	failure := errors.New("detach failed")
	for _, want := range []error{nil, failure} {
		record := &retirement{done: make(chan struct{}), err: want}
		close(record.done)
		for i := 0; i < 20; i++ {
			if err := record.wait(expiredContext()); err != want {
				t.Fatalf("completed retirement (%v) with an expired waiter = %v", want, err)
			}
		}
	}
	if err := (&retirement{done: make(chan struct{})}).wait(expiredContext()); !errors.Is(err, context.Canceled) {
		t.Fatalf("unfinished retirement with an expired waiter = %v", err)
	}
}

// Once everything has finished, a repeated Close with an expired context
// reports the same completed outcome, with or without earlier joins.
func TestRouterRepeatedCompletedCloseWithAnExpiredContext(t *testing.T) {
	for _, joined := range []bool{false, true} {
		router, _ := newRouterFixture(t)
		if joined {
			if _, output, err := router.join(context.Background(), nil, claudeJoinInput{SessionID: testSessionID, IdempotencyKey: "j1"}); err != nil || output.Outcome != "joined_ready" {
				t.Fatalf("join = %#v, %v", output, err)
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := router.Close(ctx)
		cancel()
		if err != nil {
			t.Fatalf("first close (joined=%v) = %v", joined, err)
		}
		for i := 0; i < 20; i++ {
			if err := router.Close(expiredContext()); err != nil {
				t.Fatalf("completed close %d (joined=%v) with an expired context = %v", i, joined, err)
			}
		}
	}
}

// An unfinished join still makes an expired Close fail.
func TestRouterCloseWithAnExpiredContextReportsAnUnfinishedJoin(t *testing.T) {
	router, fixture := newRouterFixture(t)
	entered := make(chan struct{})
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	fixture.mu.Lock()
	fixture.enrollFn = func(context.Context, string) error {
		close(entered)
		<-release // ignores cancellation, so the join stays unfinished
		return errors.New("released")
	}
	fixture.mu.Unlock()
	go func() {
		_, _, _ = router.join(context.Background(), nil, claudeJoinInput{SessionID: testSessionID, IdempotencyKey: "j1"})
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("join did not reach enrollment")
	}
	if err := router.Close(expiredContext()); !errors.Is(err, context.Canceled) {
		t.Fatalf("expired close with an unfinished join = %v", err)
	}
}
