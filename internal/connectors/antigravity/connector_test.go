package antigravity

import (
	"bytes"
	"context"
	"fmt"
	"os"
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

const (
	rootConversationKey = "antigravity.google/root_conversation_id"
	convA               = "aaaaaaaa-1111-4111-8111-aaaaaaaaaaaa"
	convB               = "bbbbbbbb-2222-4222-8222-bbbbbbbbbbbb"
	convC               = "cccccccc-3333-4333-8333-cccccccccccc"
)

// hostRoom is the fake room with delivery and diagnostics recorded.
type hostRoom struct {
	fakeRoom
	logMu sync.Mutex
	logs  []string
	port  localroom.DeliveryPort
}

func (r *hostRoom) LogDiagnostic(text string) {
	r.logMu.Lock()
	r.logs = append(r.logs, text)
	r.logMu.Unlock()
}
func (r *hostRoom) Trace(string) {}
func (r *hostRoom) StartDelivery(port localroom.DeliveryPort) error {
	r.logMu.Lock()
	r.port = port
	r.logMu.Unlock()
	return nil
}
func (r *hostRoom) deliveryPort() localroom.DeliveryPort {
	r.logMu.Lock()
	defer r.logMu.Unlock()
	return r.port
}
func (r *hostRoom) diagnostics() []string {
	r.logMu.Lock()
	defer r.logMu.Unlock()
	return append([]string(nil), r.logs...)
}

type fixture struct {
	t        *testing.T
	roomID   string
	router   *router
	mu       sync.Mutex
	enrolled map[string]bool
	rooms    map[string][]*hostRoom
	builds   map[string]int
	members  map[string]string
	// enrollAs, when set, is the member every join answers with.
	enrollAs       string
	enrollReplayed bool
}

func newFixture(t *testing.T, enrolled ...string) *fixture {
	t.Helper()
	roomID, err := identity.Generate("prj")
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, roomID: roomID, enrolled: map[string]bool{}, rooms: map[string][]*hostRoom{}, builds: map[string]int{}}
	for _, c := range enrolled {
		f.enrolled[c] = true
	}
	f.router = newRouter(context.Background(), roomID, f.build, f.enroll)
	f.router.selectRoute = func() route { return route{kind: routeHooks} }
	f.router.listenRetry = func(context.Context, Room) time.Duration { return 10 * time.Millisecond }
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = f.router.Close(ctx)
	})
	return f
}

// member returns a stable valid member ID for a conversation; callers hold f.mu.
func (f *fixture) member(subject string) string {
	if f.members == nil {
		f.members = map[string]string{}
	}
	if f.members[subject] == "" {
		f.members[subject], _ = identity.Generate("mem")
	}
	return f.members[subject]
}

func (f *fixture) build(_ context.Context, subject string) (Room, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.builds[subject]++
	if !f.enrolled[subject] {
		return nil, fmt.Errorf("bootstrap: %w", localroom.ErrNotEnrolled)
	}
	room := &hostRoom{fakeRoom: fakeRoom{attachment: connectorchat.Attachment{AuthorityEpoch: 1, MemberID: f.member(subject), NativeSubject: subject}, connected: true}}
	f.rooms[subject] = append(f.rooms[subject], room)
	return room, nil
}

func (f *fixture) enroll(_ context.Context, subject, _ string) (localroom.JoinResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.enrolled[subject] = true
	if f.enrollAs != "" {
		return localroom.JoinResult{AuthorityEpoch: 1, Outcome: localroom.JoinEnrolled, MemberID: f.enrollAs, Replayed: f.enrollReplayed, EnrollmentRevision: 1}, nil
	}
	return localroom.JoinResult{AuthorityEpoch: 1, Outcome: localroom.JoinEnrolled, MemberID: f.member(subject), EnrollmentRevision: 1}, nil
}

func (f *fixture) lastRoom(subject string) *hostRoom {
	f.mu.Lock()
	defer f.mu.Unlock()
	rooms := f.rooms[subject]
	if len(rooms) == 0 {
		return nil
	}
	return rooms[len(rooms)-1]
}

func (f *fixture) connect() *mcp.ClientSession {
	f.t.Helper()
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- f.router.NewServer().Run(ctx, serverTransport) }()
	client := mcp.NewClient(&mcp.Implementation{Name: "antigravity-test", Version: "1"}, nil)
	session, err := client.Connect(context.Background(), clientTransport, nil)
	if err != nil {
		cancel()
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { _ = session.Close(); cancel(); <-done })
	return session
}

func call(t *testing.T, session *mcp.ClientSession, conversation, tool string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	var meta mcp.Meta
	if conversation != "" {
		meta = mcp.Meta{conversationMeta: conversation}
	}
	return callWithMeta(t, session, meta, tool, args)
}

func callWithMeta(t *testing.T, session *mcp.ClientSession, meta mcp.Meta, tool string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args, Meta: meta})
	if err != nil {
		t.Fatalf("call %s: %v", tool, err)
	}
	return result
}

func text(result *mcp.CallToolResult) string {
	var out strings.Builder
	for _, c := range result.Content {
		if t, ok := c.(*mcp.TextContent); ok {
			out.WriteString(t.Text)
		}
	}
	return out.String()
}

func TestToolSurfaceIsTheTwentyFiveOwnAppToolsWithoutSessionID(t *testing.T) {
	session := newFixture(t).connect()
	listed, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	connectortest.AssertToolSurface(t, listed.Tools, "join", "read_instructions", "message")
	if len(listed.Tools) != 25 {
		t.Fatalf("%d tools", len(listed.Tools))
	}
	for _, tool := range listed.Tools {
		if strings.Contains(fmt.Sprint(tool.InputSchema), "session_id") {
			t.Fatalf("%s takes a session_id", tool.Name)
		}
	}
}

func TestCallsKeepTheRootSessionAttachment(t *testing.T) {
	f := newFixture(t, convA, convB)
	session := f.connect()
	for _, tc := range []struct {
		name string
		meta mcp.Meta
	}{
		{"session", mcp.Meta{conversationMeta: convA, rootConversationKey: convA}},
		{"conversation only", mcp.Meta{conversationMeta: convA}},
		{"subagent", mcp.Meta{conversationMeta: convB, rootConversationKey: convA}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := callWithMeta(t, session, tc.meta, "status", map[string]any{})
			f.mu.Lock()
			member, rootBuilds, childBuilds := f.members[convA], f.builds[convA], f.builds[convB]
			f.mu.Unlock()
			if output := text(result); result.IsError || member == "" || !strings.Contains(output, member) || !strings.Contains(output, convA) {
				t.Fatalf("status did not serve the root member: %q", output)
			}
			if rootBuilds != 1 || childBuilds != 0 {
				t.Fatalf("room builds: root=%d child=%d", rootBuilds, childBuilds)
			}
			f.router.mu.Lock()
			active := f.router.active
			f.router.mu.Unlock()
			if active == nil || active.conversation != convA {
				t.Fatal("the root session is not the active attachment")
			}
			for _, log := range f.lastRoom(convA).diagnostics() {
				if strings.Contains(log, "moved to another conversation") {
					t.Fatalf("unexpected conversation change: %q", log)
				}
			}
		})
	}
}

func TestSubagentJoinEnrollsTheRootSession(t *testing.T) {
	f := newFixture(t)
	session := f.connect()
	joined := callWithMeta(t, session, mcp.Meta{conversationMeta: convB, rootConversationKey: convA}, "join", map[string]any{"idempotency_key": "root-join"})
	f.mu.Lock()
	member, rootEnrolled, childEnrolled := f.members[convA], f.enrolled[convA], f.enrolled[convB]
	f.mu.Unlock()
	if output := text(joined); joined.IsError || !strings.Contains(output, "joined_ready") || member == "" || !strings.Contains(output, member) {
		t.Fatalf("subagent join did not enroll the root member: %q", output)
	}
	f.router.mu.Lock()
	active := f.router.active
	f.router.mu.Unlock()
	if !rootEnrolled || childEnrolled || active == nil || active.subject != "antigravity:"+convA {
		t.Fatal("join did not attach exactly the root subject")
	}
	result := callWithMeta(t, session, mcp.Meta{conversationMeta: convA, rootConversationKey: convA}, "status", map[string]any{})
	if output := text(result); result.IsError || !strings.Contains(output, member) {
		t.Fatalf("root session did not retain the joined member: %q", output)
	}
}

func TestCallWithoutACanonicalConversationIDIsRefusedAndRunsNothing(t *testing.T) {
	f := newFixture(t, convA)
	session := f.connect()
	for name, meta := range map[string]mcp.Meta{
		"none": nil, "malformed": {conversationMeta: "not-a-uuid"}, "upper case": {conversationMeta: strings.ToUpper(convA)},
		"wrong type": {conversationMeta: 7}, "other key": {"claudecode/toolUseId": convA},
		"bad root":        {conversationMeta: convA, rootConversationKey: "not-a-uuid"},
		"upper case root": {conversationMeta: convA, rootConversationKey: strings.ToUpper(convA)},
		"wrong root type": {conversationMeta: convA, rootConversationKey: 7},
		"null root":       {conversationMeta: convA, rootConversationKey: nil},
		"empty root":      {conversationMeta: convA, rootConversationKey: ""},
	} {
		t.Run(name, func(t *testing.T) {
			result := callWithMeta(t, session, meta, "status", map[string]any{})
			if !result.IsError || !strings.Contains(text(result), noConversationText) {
				t.Fatalf("status: error=%v %q", result.IsError, text(result))
			}
		})
	}
	for _, meta := range []mcp.Meta{nil, {conversationMeta: convC, rootConversationKey: nil}} {
		result := callWithMeta(t, session, meta, "join", map[string]any{"idempotency_key": "k1"})
		if !result.IsError || !strings.Contains(text(result), noConversationText) {
			t.Fatalf("join: %q", text(result))
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.enrolled[convC] {
		t.Fatal("invalid root enrolled the child conversation")
	}
	if len(f.builds) != 0 {
		t.Fatalf("a room was built: %v", f.builds)
	}
}

func TestJoinStartsDeliveryAndTheHookCommandRoundTripsOverTheSocket(t *testing.T) {
	f := newFixture(t)
	session := f.connect()
	result := call(t, session, convA, "join", map[string]any{"idempotency_key": "k1"})
	if result.IsError || !strings.Contains(text(result), "joined_ready") {
		t.Fatalf("join: %q", text(result))
	}
	room := f.lastRoom(convA)
	waitFor(t, "delivery port", func() bool { return room.deliveryPort() != nil })
	delivery := room.deliveryPort().(*port)
	deps := HookDeps{Euid: os.Geteuid(), RoomID: func(string) (string, error) { return f.roomID, nil }}
	hook := func(input string) string {
		var out bytes.Buffer
		RunHook(strings.NewReader(input), &out, deps)
		return strings.TrimSpace(out.String())
	}
	input := func(event string, extra string) string {
		return `{"hookEventName":"` + event + `","conversationId":"` + convA + `","cwd":` + hookFixtureCWDJSON() + extra + `}`
	}
	// No offer: everything answers {}.
	if got := hook(input("PreInvocation", `,"invocationNum":0,"lastUserInput":"hi"`)); got != "{}" {
		t.Fatalf("no offer: %s", got)
	}
	// One urgent offer: PreInvocation injects it.
	pr := prompt(batchA)
	done := make(chan localroom.DeliveryResult, 1)
	submitCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { done <- delivery.Submit(submitCtx, pr, true) }()
	waitFor(t, "offer", func() bool {
		delivery.mu.Lock()
		defer delivery.mu.Unlock()
		return delivery.offer != nil
	})
	delivery.mu.Lock()
	originalOffer, originalState := delivery.offer, delivery.offer.state
	originalActivity := delivery.observed
	delivery.mu.Unlock()
	subagent := strings.Replace(input("PreInvocation", `,"invocationNum":1,"lastUserInput":"subagent work","rootConversationId":"`+convA+`"`), convA, convB, 1)
	if got := hook(subagent); got != "{}" {
		t.Fatalf("subagent hook consumed the root offer: %s", got)
	}
	delivery.mu.Lock()
	unchanged := delivery.offer == originalOffer && delivery.offer.state == originalState && delivery.observed == originalActivity
	delivery.mu.Unlock()
	if !unchanged {
		t.Fatal("subagent hook changed root activity or its offer")
	}
	var got string
	waitFor(t, "injection", func() bool {
		got = hook(input("PreInvocation", `,"invocationNum":1,"lastUserInput":"work"`))
		return got != "{}"
	})
	if !strings.HasPrefix(got, `{"injectSteps":[{"userMessage":"Teamup mail: 1 message · batch `+batchA) {
		t.Fatalf("answer = %s", got)
	}
	// The next hook carries the header: accepted.
	if got := hook(input("PostToolUse", `,"lastUserInput":"`+strings.SplitN(pr.Text, "\n", 2)[0]+`\nrest"`)); got != "{}" {
		t.Fatal(got)
	}
	select {
	case r := <-done:
		if r.Outcome != localroom.DeliveryAccepted {
			t.Fatalf("outcome = %+v", r)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Submit did not return")
	}
	// A hook from another conversation finds no listener.
	other := strings.Replace(input("Stop", `,"executionNum":0,"fullyIdle":true`), convA, convB, 1)
	if got := hook(other); got != "{}" {
		t.Fatal(got)
	}
	// Activity reached the room.
	waitFor(t, "status", func() bool { room.mu.Lock(); defer room.mu.Unlock(); return len(room.statuses) > 0 })
}

func TestSocketRefusesMalformedRequestsWithoutAnAnswer(t *testing.T) {
	f := newFixture(t)
	session := f.connect()
	call(t, session, convA, "join", map[string]any{"idempotency_key": "k1"})
	address := HookAddress(os.Geteuid(), f.roomID, convA)
	waitFor(t, "listener", func() bool {
		c, err := dialHook(context.Background(), address)
		if err == nil {
			c.Close()
		}
		return err == nil
	})
	valid := `{"v":1,"event":"Stop","conversation_id":"` + convA + `","observed_at":"2026-11-30T10:00:00.000Z","batch_ids":[]}`
	for name, line := range map[string]string{
		"not json":   "nope",
		"other id":   strings.Replace(valid, convA, convB, 1),
		"bad event":  strings.Replace(valid, "Stop", "PreToolUse", 1),
		"extra key":  strings.Replace(valid, `"batch_ids":[]`, `"batch_ids":[],"x":1`, 1),
		"bad batch":  strings.Replace(valid, `"batch_ids":[]`, `"batch_ids":["bat_x"]`, 1),
		"v 2":        strings.Replace(valid, `"v":1`, `"v":2`, 1),
		"no batches": strings.Replace(valid, `,"batch_ids":[]`, ``, 1),
		"duplicate":  strings.Replace(valid, `"batch_ids":[]`, `"batch_ids":["`+batchA+`","`+batchA+`"]`, 1),
		"too long":   valid[:len(valid)-1] + `,"pad":"` + strings.Repeat("x", 5000) + `"}`,
	} {
		c, err := dialHook(context.Background(), address)
		if err != nil {
			t.Fatal(err)
		}
		_ = c.SetDeadline(time.Now().Add(3 * time.Second))
		_, _ = c.Write([]byte(line + "\n"))
		buf := make([]byte, 64)
		n, _ := c.Read(buf)
		c.Close()
		if n != 0 {
			t.Fatalf("%s answered %q", name, buf[:n])
		}
	}
	c, err := dialHook(context.Background(), address)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(3 * time.Second))
	_, _ = c.Write([]byte(valid + "\n"))
	buf := make([]byte, 64)
	n, _ := c.Read(buf)
	if string(buf[:n]) != "{\"print\":{}}\n" {
		t.Fatalf("answer = %q", buf[:n])
	}
}

func TestSwitchingConversationClosesTheOldSessionAndListenerAndLogsTheChange(t *testing.T) {
	f := newFixture(t, convA, convB)
	session := f.connect()
	if result := call(t, session, convA, "status", map[string]any{}); result.IsError {
		t.Fatalf("A: %q", text(result))
	}
	roomA := f.lastRoom(convA)
	addrA := HookAddress(os.Geteuid(), f.roomID, convA)
	waitFor(t, "A listener", func() bool {
		c, err := dialHook(context.Background(), addrA)
		if err == nil {
			c.Close()
		}
		return err == nil
	})
	if result := call(t, session, convB, "status", map[string]any{}); result.IsError {
		t.Fatalf("B: %q", text(result))
	}
	roomB := f.lastRoom(convB)
	waitFor(t, "A closed", func() bool { roomA.mu.Lock(); defer roomA.mu.Unlock(); return roomA.closed > 0 })
	waitFor(t, "A listener gone", func() bool {
		c, err := dialHook(context.Background(), addrA)
		if err == nil {
			c.Close()
		}
		return err != nil
	})
	want := "This Antigravity session moved to another conversation; Teamup now serves " + convB + "."
	found := false
	for _, line := range roomB.diagnostics() {
		found = found || line == want
	}
	if !found {
		t.Fatalf("diagnostics = %q", roomB.diagnostics())
	}
	// A conversation that is not a member changes nothing.
	result := call(t, session, convC, "status", map[string]any{})
	if !result.IsError || !strings.Contains(text(result), "has not joined the Teamup room") {
		t.Fatalf("C: %q", text(result))
	}
	roomB.mu.Lock()
	closedB := roomB.closed
	roomB.mu.Unlock()
	if closedB != 0 {
		t.Fatal("the active attachment must stay")
	}
	// A returns: it becomes active again, B is closed.
	if result := call(t, session, convA, "status", map[string]any{}); result.IsError {
		t.Fatalf("A again: %q", text(result))
	}
	waitFor(t, "B closed", func() bool { roomB.mu.Lock(); defer roomB.mu.Unlock(); return roomB.closed > 0 })
}

func TestListenerFailureLogsOnceAndTheNextAttemptSucceeds(t *testing.T) {
	f := newFixture(t, convA)
	// Another holder of the address.
	address := HookAddress(os.Geteuid(), f.roomID, convA)
	blocker, err := listenHook(address, convA, os.Geteuid(), nil)
	if err != nil {
		t.Fatal(err)
	}
	session := f.connect()
	call(t, session, convA, "status", map[string]any{})
	room := f.lastRoom(convA)
	waitFor(t, "failure line", func() bool { return len(room.diagnostics()) > 0 })
	time.Sleep(60 * time.Millisecond)
	logs := room.diagnostics()
	if len(logs) != 1 || !strings.HasPrefix(logs[0], "Teamup couldn't listen for Antigravity's hooks: ") || !strings.HasSuffix(logs[0], ".") {
		t.Fatalf("diagnostics = %q", logs)
	}
	if room.deliveryPort() != nil {
		t.Fatal("no port before the listener listens")
	}
	blocker.Close()
	waitFor(t, "port", func() bool { return room.deliveryPort() != nil })
}

func TestTmuxUnusableLogsOnceAndInstallsNoPort(t *testing.T) {
	f := newFixture(t, convA, convB)
	f.router.selectRoute = func() route { return route{diagnostic: "The tmux pane %9 isn't usable: boom."} }
	session := f.connect()
	call(t, session, convA, "status", map[string]any{})
	call(t, session, convB, "status", map[string]any{})
	count := 0
	for _, c := range []string{convA, convB} {
		for _, line := range f.lastRoom(c).diagnostics() {
			if line == "The tmux pane %9 isn't usable: boom." {
				count++
			}
		}
		if f.lastRoom(c).deliveryPort() != nil {
			t.Fatal("no port when tmux is unusable")
		}
	}
	if count != 1 {
		t.Fatalf("logged %d times", count)
	}
}

func TestIdleLimitTextOnceAtTheFirstHooksHandOver(t *testing.T) {
	f := newFixture(t, convA)
	session := f.connect()
	call(t, session, convA, "status", map[string]any{})
	room := f.lastRoom(convA)
	waitFor(t, "port", func() bool { return room.deliveryPort() != nil })
	port := room.deliveryPort()
	for _, id := range []string{batchA, batchB} {
		ctx, cancel := context.WithCancel(context.Background())
		go port.Submit(ctx, prompt(id), false)
		time.Sleep(20 * time.Millisecond)
		cancel()
	}
	n := 0
	for _, line := range room.diagnostics() {
		if line == "Antigravity reads new Teamup messages while it works. While Antigravity is idle, they wait until you send it a message." {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("idle limit logged %d times", n)
	}
}

// A pin conflict is the join's error, as in the Claude connector.
func TestJoinPinConflictIsTheJoinsError(t *testing.T) {
	f := newFixture(t)
	session := f.connect()
	if r := call(t, session, convA, "join", map[string]any{"idempotency_key": "k1"}); r.IsError {
		t.Fatalf("first join: %q", text(r))
	}
	other, _ := identity.Generate("mem")
	f.mu.Lock()
	f.enrollAs, f.enrollReplayed = other, true
	f.mu.Unlock()
	r := call(t, session, convA, "join", map[string]any{"idempotency_key": "k2"})
	if !r.IsError || strings.Contains(text(r), "joined_offline") {
		t.Fatalf("conflict: error=%v %q", r.IsError, text(r))
	}
}
