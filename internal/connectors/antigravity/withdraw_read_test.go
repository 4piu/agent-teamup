package antigravity

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/roomtest"
	"github.com/4piu/agent-teamup/internal/httpapi"
	sessioncore "github.com/4piu/agent-teamup/internal/session"
	"github.com/4piu/agent-teamup/internal/settings"
	"github.com/4piu/agent-teamup/internal/storage"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const setupFailure = "SETUP_FAILURE: "

func setupFatalf(t *testing.T, format string, args ...any) {
	t.Helper()
	t.Fatalf(setupFailure+format, args...)
}

// realDeliveryFixture is a real in-process core and the real delivery actor
// behind the Antigravity hooks route.
type realDeliveryFixture struct {
	router      *router
	roomID      string
	projectRoot string
	channelID   string
	sender      *localroom.Room

	mu    sync.Mutex
	rooms map[string]*localroom.Room
	last  *localroom.Room
}

func newRealDeliveryFixture(t *testing.T) *realDeliveryFixture {
	t.Helper()
	ctx := context.Background()
	mux := http.NewServeMux()
	endpoint := roomtest.NewServer(t, mux)
	store, err := storage.Open(endpoint.ProjectID, filepath.Join(t.TempDir(), "state", "room.sqlite3"))
	if err != nil {
		setupFatalf(t, "storage: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	sessions, err := sessioncore.NewManager("withdraw-read-test", sessioncore.Config{})
	if err != nil {
		setupFatalf(t, "sessions: %v", err)
	}
	repository, err := chat.New(ctx, store, sessions, chat.Config{})
	if err != nil {
		setupFatalf(t, "repository: %v", err)
	}
	if _, err := repository.BootstrapProject(ctx, "Owner", ""); err != nil {
		setupFatalf(t, "bootstrap: %v", err)
	}
	// A normal message waits for its delay before it is offered; a short one
	// keeps the test quick without making the offer urgent.
	repository.SettingsHolder().UpdateForTest(func(s *settings.Settings) { s.NormalDelayMS = 200 })
	var ready atomic.Bool
	ready.Store(true)
	api, err := httpapi.New(httpapi.Config{
		Repository: repository, Ready: ready.Load,
		AgentBootstrap: httpapi.AgentBootstrapPolicyFunc(func(context.Context, httpapi.AgentBootstrapRequest) error { return nil }),
	})
	if err != nil {
		setupFatalf(t, "api: %v", err)
	}
	api.Register(mux)
	channels, err := repository.ListChannels(ctx, chat.EventViewer{})
	if err != nil || len(channels) == 0 {
		setupFatalf(t, "channels = %+v, %v", channels, err)
	}

	f := &realDeliveryFixture{roomID: endpoint.ProjectID, projectRoot: endpoint.ProjectRoot, channelID: channels[0].ID, rooms: map[string]*localroom.Room{}}
	options := func(subject string) localroom.Options {
		return localroom.Options{Profile: byocProfile(), Subject: subject, ExpectedRoomID: endpoint.ProjectID, ProjectRoot: endpoint.ProjectRoot}
	}
	f.router = newRouter(ctx, endpoint.ProjectID, func(factoryCtx context.Context, subject string) (Room, error) {
		room, err := localroom.New(factoryCtx, options(subject))
		if err != nil {
			return nil, err
		}
		f.mu.Lock()
		f.rooms[subject] = room
		f.last = room
		f.mu.Unlock()
		return room, nil
	}, func(enrollCtx context.Context, subject, key string) (localroom.JoinResult, error) {
		return localroom.Enroll(enrollCtx, options(subject), key)
	})
	f.router.selectRoute = func() route { return route{kind: routeHooks} }
	t.Cleanup(func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = f.router.Close(closeCtx)
	})

	// The sender is one more agent conversation on the same core.
	senderOptions := options("antigravity:" + convB)
	if _, err := localroom.Enroll(connectorchat.Passive(ctx), senderOptions, "withdraw-sender-join"); err != nil {
		setupFatalf(t, "sender enroll: %v", err)
	}
	sender, err := localroom.NewWithSetup(ctx, connectorchat.Passive(ctx), senderOptions)
	if err != nil {
		setupFatalf(t, "sender room: %v", err)
	}
	t.Cleanup(func() { _ = sender.Close(context.Background()) })
	f.sender = sender
	return f
}

func traceText(t *testing.T, root, member string) string {
	data, err := os.ReadFile(filepath.Join(root, ".teamup", "logs", "connectors", member+".trace"))
	if err != nil {
		return ""
	}
	return string(data)
}

func TestInboxReadWithdrawsTheWaitingOfferSoStopLandsNothingAgain(t *testing.T) {
	f := newRealDeliveryFixture(t)
	serverTransport, clientTransport := mcpInMemory()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- f.router.NewServer().Run(ctx, serverTransport) }()
	session := mcpConnect(t, clientTransport)
	t.Cleanup(func() { _ = session.Close(); cancel(); <-done })

	joined := call(t, session, convA, "join", map[string]any{"idempotency_key": "withdraw-join"})
	if joined.IsError || !strings.Contains(text(joined), "joined_ready") {
		setupFatalf(t, "join: %q", text(joined))
	}
	f.mu.Lock()
	agent := f.last
	f.mu.Unlock()
	if agent == nil {
		setupFatalf(t, "the agent's room was not built")
	}
	member := agent.Attachment().MemberID

	f.router.mu.Lock()
	active := f.router.active
	f.router.mu.Unlock()
	if active == nil {
		setupFatalf(t, "no active attachment")
	}
	var delivery *port
	deadline := time.Now().Add(10 * time.Second)
	for delivery == nil && time.Now().Before(deadline) {
		active.mu.Lock()
		delivery = active.port
		active.mu.Unlock()
		time.Sleep(5 * time.Millisecond)
	}
	if delivery == nil {
		setupFatalf(t, "the delivery port never started")
	}

	deps := HookDeps{Euid: os.Geteuid(), RoomID: func(string) (string, error) { return f.roomID, nil }}
	hook := func(input string) string {
		var out bytes.Buffer
		RunHook(strings.NewReader(input), &out, deps)
		return strings.TrimSpace(out.String())
	}
	hookInput := func(event, extra string) string {
		return `{"hookEventName":"` + event + `","conversationId":"` + convA + `","cwd":` + hookFixtureCWDJSON() + extra + `}`
	}
	offerState := func() (present bool, state offerState, batch string) {
		delivery.mu.Lock()
		defer delivery.mu.Unlock()
		if delivery.offer == nil {
			return false, 0, ""
		}
		return true, delivery.offer.state, delivery.offer.batchID
	}

	// Mail arrives for the agent while it works (a normal message).
	const mailText = "please review the withdraw marker 7f3a"
	if _, err := f.sender.Send(context.Background(), connectorchat.SendRequest{
		IdempotencyKey: "withdraw-mail", ChannelID: f.channelID,
		RecipientMemberIDs: []string{member}, Text: mailText, Priority: "normal",
	}); err != nil {
		setupFatalf(t, "send: %v", err)
	}
	// The agent is busy: a PreInvocation arrives before the turn ends.
	if got := hook(hookInput("PreInvocation", `,"invocationNum":1,"lastUserInput":"work"`)); got != "{}" && !strings.Contains(got, "injectSteps") {
		setupFatalf(t, "busy PreInvocation answered %s", got)
	}
	var batch string
	waitUntil := time.Now().Add(15 * time.Second)
	for time.Now().Before(waitUntil) {
		present, state, id := offerState()
		if present && state == offerOffered {
			batch = id
			break
		}
		// A busy hook keeps the agent busy; an injection here would be a set-up problem.
		time.Sleep(10 * time.Millisecond)
	}
	if batch == "" {
		setupFatalf(t, "no untaken normal offer appeared before the read; trace:\n%s", traceText(t, f.projectRoot, member))
	}
	if got := hook(hookInput("PreInvocation", `,"invocationNum":2,"lastUserInput":"more work"`)); got != "{}" {
		setupFatalf(t, "a normal offer was injected at PreInvocation: %s", got)
	}
	if present, state, id := offerState(); !present || state != offerOffered || id != batch {
		setupFatalf(t, "offer changed before the read: present=%v state=%v batch=%q want %q", present, state, id, batch)
	}

	// The agent reads the mail with the inbox tool. The trace position is taken
	// first, so only a line the read itself causes counts.
	want := "Withdrew the waiting delivery " + batch + ": the agent read its messages first."
	traceBefore := len(traceText(t, f.projectRoot, member))
	read := call(t, session, convA, "inbox", map[string]any{})
	if read.IsError || !strings.Contains(text(read), mailText) {
		setupFatalf(t, "inbox did not return the mail: error=%v %q", read.IsError, text(read))
	}

	// The read alone, with no hook involved, clears the untaken offer and
	// appends the withdrawal line for that batch. It reaches the actor
	// asynchronously, so wait a bounded moment, and only then end the turn.
	settle := time.Now().Add(3 * time.Second)
	withdrawn := false
	for time.Now().Before(settle) {
		present, _, _ := offerState()
		trace := traceText(t, f.projectRoot, member)
		if !present && len(trace) >= traceBefore && strings.Contains(trace[traceBefore:], want) {
			withdrawn = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !withdrawn {
		present, _, id := offerState()
		t.Errorf("reading the mail did not withdraw the waiting delivery before any hook: offer present=%v (%s); wanted the trace line %q after the read; trace after the read:\n%s",
			present, id, want, tail(traceText(t, f.projectRoot, member), traceBefore))
	}

	// The turn ends: one Stop with fully_idle true. It must reach this port and
	// move its observation on (and to idle when it answers {}), or an {} answer
	// proves nothing: RunHook also answers {} on bad input and timeouts.
	delivery.mu.Lock()
	statusBefore, observedBefore := delivery.status, delivery.observed
	delivery.mu.Unlock()
	if statusBefore != "busy" {
		setupFatalf(t, "the agent was %q before Stop, want busy", statusBefore)
	}
	stop := hook(hookInput("Stop", `,"executionNum":0,"fullyIdle":true`))
	reached := false
	receipt := time.Now().Add(2 * time.Second)
	for time.Now().Before(receipt) {
		delivery.mu.Lock()
		status, observed := delivery.status, delivery.observed
		delivery.mu.Unlock()
		if observed.After(observedBefore) && (stop != "{}" || status == "idle") {
			reached = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !reached {
		setupFatalf(t, "the Stop hook did not reach the port (answer %s)", stop)
	}
	if stop != "{}" {
		t.Errorf("Stop answered %s, want {} (the read messages must not be delivered again)", stop)
	}

	// No second landing: nothing is offered or injected for those messages.
	quiet := time.Now().Add(2 * time.Second)
	for time.Now().Before(quiet) {
		if present, _, id := offerState(); present && stop == "{}" {
			t.Errorf("an offer %s exists after the withdrawal", id)
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if stop == "{}" {
		if got := hook(hookInput("Stop", `,"executionNum":1,"fullyIdle":true`)); got != "{}" {
			t.Errorf("a later Stop answered %s, want {}", got)
		}
		if got := hook(hookInput("PreInvocation", `,"invocationNum":3,"lastUserInput":"next"`)); got != "{}" {
			t.Errorf("a later PreInvocation answered %s, want {}", got)
		}
	}
}

func mcpInMemory() (*mcp.InMemoryTransport, *mcp.InMemoryTransport) {
	return mcp.NewInMemoryTransports()
}

func mcpConnect(t *testing.T, transport mcp.Transport) *mcp.ClientSession {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "antigravity-withdraw-test", Version: "1"}, nil)
	session, err := client.Connect(context.Background(), transport, nil)
	if err != nil {
		setupFatalf(t, "mcp connect: %v", err)
	}
	return session
}

// tail is what a trace gained after its first skip bytes.
func tail(trace string, skip int) string {
	if skip > len(trace) {
		return ""
	}
	return trace[skip:]
}
