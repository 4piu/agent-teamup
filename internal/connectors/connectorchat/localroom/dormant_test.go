package localroom

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
)

// fakeCore models one project server that can stop and come back. connect
// records whether each discovery was a Probe (passive) or an Ensure (use); an
// Ensure starts a stopped core, a Probe only finds a running one.
type fakeCore struct {
	t             *testing.T
	mu            sync.Mutex
	running       bool
	refuseWith    string // a 409 code every bootstrap returns, once set
	sessions      int
	probes        int
	ensures       int
	intents       map[string][]string // "METHOD path" -> intents seen
	deletes       int
	block         chan struct{} // when set, the next passive connect waits on it
	eventRefusals int
	eventRefused  chan struct{}
	eventGate     chan struct{}
	eventStreams  int
}

const dormantMember = "mem_00000000000000000000000004"

func newFakeCore(t *testing.T) *fakeCore {
	return &fakeCore{t: t, running: true, intents: map[string][]string{}}
}

func (core *fakeCore) setRunning(running bool) {
	core.mu.Lock()
	core.running = running
	core.mu.Unlock()
}

func (core *fakeCore) counts() (probes, ensures, sessions, deletes int) {
	core.mu.Lock()
	defer core.mu.Unlock()
	return core.probes, core.ensures, core.sessions, core.deletes
}

func (core *fakeCore) intentsFor(key string) []string {
	core.mu.Lock()
	defer core.mu.Unlock()
	return append([]string(nil), core.intents[key]...)
}

func (core *fakeCore) connect(ctx context.Context, _ Options) (*http.Client, error) {
	core.mu.Lock()
	block := core.block
	passive := connectorchat.IsPassive(ctx)
	if passive {
		core.probes++
		core.block = nil
	} else {
		core.ensures++
		core.running = true
	}
	running := core.running
	core.mu.Unlock()
	if passive && block != nil {
		<-block
	}
	if !running {
		return nil, fmt.Errorf("probe: %w", runtimecore.ErrNotRunning)
	}
	return core.client(), nil
}

func (core *fakeCore) client() *http.Client {
	return &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.Body != nil {
			_, _ = io.Copy(io.Discard, request.Body)
		}
		key := request.Method + " " + request.URL.Path
		core.mu.Lock()
		core.intents[key] = append(core.intents[key], request.Header.Get(connectorchat.IntentHeader))
		running, refuse := core.running, core.refuseWith
		if key == "DELETE /v1/session" {
			core.deletes++
		}
		core.mu.Unlock()
		if !running {
			return nil, errors.New("dial unix: connection refused")
		}
		switch key {
		case "POST /v1/sessions/agent":
			if refuse != "" {
				return conflict(refuse)
			}
			core.mu.Lock()
			core.sessions++
			handle := fmt.Sprintf("ses_%d", core.sessions)
			core.mu.Unlock()
			return responseWith(http.StatusCreated, `{"room_instructions":`+roomPolicyFixtureJSON+`,"session_handle":"`+handle+`","member":{"id":"mem_00000000000000000000000004","authority_epoch":1},"channel_ids":[],"instructions":[]}`), nil
		case "GET /v1/snapshot":
			return responseWith(http.StatusOK, `{"room_instructions":`+roomPolicyFixtureJSON+`,"through_sequence":0,"members":[],"channels":[],"cohorts":[],"instructions":[]}`), nil
		case "GET /v1/events":
			core.mu.Lock()
			core.eventStreams++
			if core.eventRefusals > 0 {
				core.eventRefusals--
				refused := core.eventRefused
				core.mu.Unlock()
				if refused != nil {
					select {
					case refused <- struct{}{}:
					default:
					}
				}
				return responseWith(http.StatusTooManyRequests, `{"error":{"code":"live_subscriber_limit"}}`), nil
			}
			gate := core.eventGate
			core.mu.Unlock()
			if gate != nil {
				<-gate
			}
			reader, writer := io.Pipe()
			go func() {
				_, _ = io.WriteString(writer, "id: 0\nevent: live.snapshot\ndata: {\"members\":[],\"runtime\":{\"state\":\"ready\"},\"cursor_reset\":true,\"cursor\":0}\n\n")
				<-request.Context().Done()
				_ = writer.CloseWithError(request.Context().Err())
			}()
			response := responseWith(http.StatusOK, "")
			response.Header.Set("Content-Type", "text/event-stream")
			response.Body = reader
			return response, nil
		case "DELETE /v1/session":
			return responseWith(http.StatusNoContent, ""), nil
		default:
			return responseWith(http.StatusOK, `{}`), nil
		}
	})}
}

func newDormantRoom(t *testing.T, core *fakeCore) *Room {
	t.Helper()
	useConnect(t, core.connect)
	options := testOptions()
	options.HeartbeatInterval = time.Second
	options.DormantProbeInterval = 20 * time.Millisecond
	room, err := New(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = room.Close(ctx)
	})
	return room
}

func waitDormant(t *testing.T, what string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A healthy request path is insufficient for native delivery: status becomes
// connected only after the current generation's event stream is open. A
// refused stream stays visibly disconnected while the pump retries.
func TestConnectedWaitsForEventPumpAndStopsAfter4xxRefusal(t *testing.T) {
	core := newFakeCore(t)
	core.eventRefusals = 1
	useConnect(t, core.connect)
	room, err := New(context.Background(), testOptions())
	if err != nil {
		if !strings.Contains(err.Error(), "live_subscriber_limit") {
			t.Fatal(err)
		}
		return
	}
	waitDormant(t, "stream refusal", room.isClosed)
	if room.Connected() {
		t.Fatal("refused stream reports connected")
	}
	if err := room.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, _, sessions, deletes := core.counts()
	if sessions != 1 || deletes != 0 {
		t.Fatalf("sessions=%d deletes=%d", sessions, deletes)
	}
}

func TestEventConnectivityBelongsToExactSessionGeneration(t *testing.T) {
	room := testRoom(&http.Client{})
	room.eventsConnected = false
	room.eventsGeneration = 0
	if room.Connected() {
		t.Fatal("transport-only room reports connected")
	}
	room.setEventsConnected(1, true)
	if !room.Connected() {
		t.Fatal("current event stream did not make room connected")
	}
	room.mu.Lock()
	room.session.generation = 2
	room.eventsConnected = false
	room.eventsGeneration = 0
	room.mu.Unlock()
	room.setEventsConnected(1, true)
	if room.Connected() {
		t.Fatal("predecessor event stream made replacement report connected")
	}
	room.setEventsConnected(2, true)
	if !room.Connected() {
		t.Fatal("replacement event stream did not make room connected")
	}
	room.setEventsConnected(1, false)
	if !room.Connected() {
		t.Fatal("predecessor event teardown disconnected replacement")
	}
}

func TestSessionReplacementMovesTheSingleEventPump(t *testing.T) {
	core := newFakeCore(t)
	room := newDormantRoom(t, core)
	waitDormant(t, "initial event stream", room.Connected)
	initial := room.SessionGeneration()
	room.signalConnection(initial, "the event stream ended")
	waitDormant(t, "replacement event stream", func() bool {
		core.mu.Lock()
		streams := core.eventStreams
		core.mu.Unlock()
		return room.SessionGeneration() == initial+1 && room.Connected() && streams >= 2
	})
}

// After the server stops, background work (heartbeat, events, status, scans)
// only ever probes; it never starts the server.
func TestBackgroundLossOnlyProbes(t *testing.T) {
	core := newFakeCore(t)
	room := newDormantRoom(t, core)
	_, ensuresAtStart, _, _ := core.counts()
	core.setRunning(false)
	waitDormant(t, "repeated probes", func() bool { probes, _, _, _ := core.counts(); return probes >= 3 })
	_ = room.UpdateStatus(context.Background(), AgentStatus{Status: "unknown"})
	_, _ = room.Mailbox(connectorchat.Passive(context.Background()), connectorchat.MailboxRequest{})
	time.Sleep(100 * time.Millisecond)
	if _, ensures, _, _ := core.counts(); ensures != ensuresAtStart {
		t.Fatalf("background work called Ensure %d times", ensures-ensuresAtStart)
	}
	if room.Connected() {
		t.Fatal("room reports connected while the server is gone")
	}
}

// When the server returns, the dormant loop reattaches passively as the same
// member, with a fresh session, and never calls Ensure.
func TestDormantReattachAfterRestart(t *testing.T) {
	core := newFakeCore(t)
	room := newDormantRoom(t, core)
	_, ensuresAtStart, _, _ := core.counts()
	generation := room.SessionGeneration()
	core.setRunning(false)
	waitDormant(t, "dormant probes", func() bool { probes, _, _, _ := core.counts(); return probes >= 2 })
	core.setRunning(true)
	waitDormant(t, "passive reattach", func() bool { return room.Connected() && room.SessionGeneration() > generation })
	if _, ensures, sessions, _ := core.counts(); ensures != ensuresAtStart || sessions != 2 {
		t.Fatalf("ensures=%d (start %d) sessions=%d", ensures, ensuresAtStart, sessions)
	}
	if attachment := room.Attachment(); attachment.MemberID != dormantMember || attachment.AuthorityEpoch != 1 {
		t.Fatalf("attachment = %+v", attachment)
	}
	for _, intent := range core.intentsFor("POST /v1/sessions/agent")[1:] {
		if intent != connectorchat.IntentPassive {
			t.Fatalf("dormant bootstrap intent = %q", intent)
		}
	}
}

// A transient failure behind the same running server recovers through one
// passive probe, without Ensure.
func TestSameServerRecoversAfterTransientLoss(t *testing.T) {
	core := newFakeCore(t)
	room := newDormantRoom(t, core)
	_, ensuresAtStart, _, _ := core.counts()
	generation := room.SessionGeneration()
	// One background request fails; the server itself never stopped.
	room.mu.Lock()
	room.session.client = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("read: connection reset")
	})}
	room.mu.Unlock()
	_ = room.UpdateStatus(context.Background(), AgentStatus{Status: "unknown"})
	waitDormant(t, "recovery", func() bool { return room.Connected() && room.SessionGeneration() > generation })
	if _, ensures, _, _ := core.counts(); ensures != ensuresAtStart {
		t.Fatalf("a transient loss called Ensure")
	}
}

// A refusal met while dormant fences the room for good; it is never retried.
func TestDormantRefusalFencesAndStops(t *testing.T) {
	core := newFakeCore(t)
	room := newDormantRoom(t, core)
	core.mu.Lock()
	core.refuseWith = "member_dismissed"
	core.mu.Unlock()
	core.setRunning(false)
	waitDormant(t, "a probe", func() bool { probes, _, _, _ := core.counts(); return probes >= 1 })
	core.setRunning(true)
	select {
	case <-room.Fenced():
	case <-time.After(5 * time.Second):
		t.Fatal("a dormant refusal did not fence")
	}
	if !errors.Is(room.TerminalCause(), ErrMemberDismissed) {
		t.Fatalf("cause = %v", room.TerminalCause())
	}
	probes, _, _, _ := core.counts()
	time.Sleep(150 * time.Millisecond)
	if after, _, _, _ := core.counts(); after != probes {
		t.Fatalf("a fenced room kept probing: %d -> %d", probes, after)
	}
}

// Close during a dormant probe wins: the late session is discarded without DELETE.
func TestCloseDuringDormantProbe(t *testing.T) {
	core := newFakeCore(t)
	room := newDormantRoom(t, core)
	release := make(chan struct{})
	core.setRunning(false)
	waitDormant(t, "a probe", func() bool { probes, _, _, _ := core.counts(); return probes >= 1 })
	core.mu.Lock()
	core.block = release
	core.running = true
	core.mu.Unlock()
	waitDormant(t, "a blocked probe", func() bool {
		core.mu.Lock()
		defer core.mu.Unlock()
		return core.block == nil
	})
	closed := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		closed <- room.Close(ctx)
	}()
	time.Sleep(50 * time.Millisecond)
	close(release)
	if err := <-closed; err != nil {
		t.Fatalf("Close = %v", err)
	}
	if room.Connected() {
		t.Fatal("a probe that finished after Close reconnected the room")
	}
	_, _, sessions, deletes := core.counts()
	if deletes != 0 {
		t.Fatalf("connector deleted sessions: sessions=%d deletes=%d", sessions, deletes)
	}
}

// Background requests say passive; a tool call says use.
func TestRequestIntentHeaders(t *testing.T) {
	core := newFakeCore(t)
	room := newDormantRoom(t, core)
	_ = room.UpdateStatus(context.Background(), AgentStatus{Status: "unknown"})
	_, _ = room.Mailbox(connectorchat.Passive(context.Background()), connectorchat.MailboxRequest{})
	_, _ = room.Snapshot(context.Background())
	// The first status report belongs to the tool-triggered bootstrap and
	// inherits its use intent; later reports are passive.
	statuses := core.intentsFor("PUT /v1/session/agent-status")
	if len(statuses) < 2 || statuses[len(statuses)-1] != connectorchat.IntentPassive {
		t.Fatalf("status report intents = %v", statuses)
	}
	for key, want := range map[string]string{
		"GET /v1/members/" + dormantMember + "/inbox": connectorchat.IntentPassive,
		"GET /v1/events": connectorchat.IntentPassive,
	} {
		for _, got := range core.intentsFor(key) {
			if got != want {
				t.Fatalf("%s intent = %q, want %s", key, got, want)
			}
		}
	}
	snapshots := core.intentsFor("GET /v1/snapshot")
	if last := snapshots[len(snapshots)-1]; last != connectorchat.IntentUse {
		t.Fatalf("tool snapshot intent = %q", last)
	}
	if first := core.intentsFor("POST /v1/sessions/agent")[0]; first != connectorchat.IntentUse {
		t.Fatalf("a tool-triggered first bootstrap intent = %q", first)
	}
}

// A passive request refused while the server drains retains its session; it
// performs neither Probe nor Ensure until a reconnect trigger arrives.
func TestPassiveDrainingRefusalNeverEnsures(t *testing.T) {
	core := newFakeCore(t)
	room := newDormantRoom(t, core)
	probesAtStart, ensuresAtStart, sessionsAtStart, _ := core.counts()
	generation := room.SessionGeneration()
	room.mu.Lock()
	room.session.client = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return responseWith(http.StatusServiceUnavailable, `{"error":{"code":"server_stopping","message":"stopping","details":{}}}`), nil
	})}
	room.mu.Unlock()
	core.setRunning(false)
	_ = room.UpdateStatus(context.Background(), AgentStatus{Status: "unknown"})
	if room.SessionGeneration() != generation || !room.Connected() || len(room.connectionSignal) != 0 {
		t.Fatal("drain refusal retired the session")
	}
	if probes, _, sessions, _ := core.counts(); probes != probesAtStart || sessions != sessionsAtStart {
		t.Fatalf("drain refusal discovered or bootstrapped: probes=%d sessions=%d", probes, sessions)
	}
	if _, ensures, _, _ := core.counts(); ensures != ensuresAtStart {
		t.Fatal("a passive 503 led to Ensure")
	}
	if strings.Contains(fmt.Sprint(room.TerminalCause()), "dismissed") {
		t.Fatal("unexpected fence")
	}
}

// connect picks Probe for passive work and Ensure only for a use.
func TestConnectProbesForPassiveAndEnsuresForUse(t *testing.T) {
	var probes, ensures int
	originalProbe, originalEnsure := probeRuntime, ensureRuntime
	t.Cleanup(func() { probeRuntime, ensureRuntime = originalProbe, originalEnsure })
	probeRuntime = func(context.Context, string) (runtimecore.Status, error) {
		probes++
		return runtimecore.Status{}, runtimecore.ErrNotRunning
	}
	ensureRuntime = func(context.Context, string) (runtimecore.Status, error) {
		ensures++
		return runtimecore.Status{}, errors.New("stop here")
	}
	options := testOptions()
	_ = options.normalize()
	if _, err := connect(connectorchat.Passive(context.Background()), options); !errors.Is(err, runtimecore.ErrNotRunning) || probes != 1 || ensures != 0 {
		t.Fatalf("passive connect: err=%v probes=%d ensures=%d", err, probes, ensures)
	}
	if _, err := connect(context.Background(), options); err == nil || probes != 1 || ensures != 1 {
		t.Fatalf("use connect: err=%v probes=%d ensures=%d", err, probes, ensures)
	}
}

// Foreground use wakes the sole actor, which starts the room on demand.
func TestUseWhileReconnectingRequestsActorEnsure(t *testing.T) {
	core := newFakeCore(t)
	room := newDormantRoom(t, core)
	_, ensuresAtStart, _, _ := core.counts()
	generation := room.SessionGeneration()
	core.setRunning(false)
	waitDormant(t, "recovery attempt", func() bool { probes, _, _, _ := core.counts(); return probes >= 1 })
	if _, err := room.Snapshot(context.Background()); err != nil {
		t.Fatalf("foreground recovery=%v", err)
	}
	if _, ensures, _, _ := core.counts(); ensures != ensuresAtStart+1 {
		t.Fatalf("Ensure count=%d expected%d", ensures, ensuresAtStart+1)
	}
	if !room.Connected() || room.SessionGeneration() <= generation {
		t.Fatal("tool ran before successor connected")
	}
}
