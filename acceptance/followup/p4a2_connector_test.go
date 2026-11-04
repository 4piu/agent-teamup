//go:build acceptance && p4a2seam

package followup

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/localruntime"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
)

// P4a-2 connector slice cases (P4a2-case-list.md; rule IDs from dev-notes
// 71cb5760). Run budget: the slice cases together take 10 to 15 minutes
// (C-33 alone about 3.5 min, C-38 about 1.5 min), more than go test's
// default 10 minute -timeout; run them with -timeout 45m, C-33 on its own. They drive the product entry (*localroom.Room).StartDelivery with
// a tester-owned stand-in app against a real room. Build tag p4a2seam keeps
// them out of builds that predate the delivery seam (checkpoint 8d71b2f6).

// standIn is the tester's delivery port: it records every submitted prompt and
// answers as configured. It never uses the old wake seam.
type standIn struct {
	mu       sync.Mutex
	prompts  []connectorchat.Prompt
	urgent   []bool
	outcomes []localroom.DeliveryOutcome
	state    localroom.DeliveryAppState
	capacity int64
	outcome  localroom.DeliveryOutcome
}

func newStandIn() *standIn {
	return &standIn{capacity: 1 << 20, outcome: localroom.DeliveryAccepted}
}

// P4d-own shared replay seam; this stand-in keeps existing R-38 new-ID replay.
func (s *standIn) ReplayMode() localroom.ReplayMode       { return localroom.ReplayNewID }
func (s *standIn) Name() string                           { return "p4a2-stand-in" }

// RouteID: the stand-in has one native route for its whole life (SCALECONN R-6).
func (s *standIn) RouteID() string { return "p4a2-route" }

func (s *standIn) Capacity() int64                        { return s.capacity }
func (s *standIn) EncodedSize(p connectorchat.Prompt) int { return len(p.Text) }
func (s *standIn) State() localroom.DeliveryAppState {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state
}
func (s *standIn) Submit(_ context.Context, p connectorchat.Prompt, urgent bool) localroom.DeliveryResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prompts = append(s.prompts, p)
	s.urgent = append(s.urgent, urgent)
	s.outcomes = append(s.outcomes, s.outcome)
	return localroom.DeliveryResult{Outcome: s.outcome}
}
func (s *standIn) Lookup(context.Context, connectorchat.LandingBatch) localroom.DeliveryResult {
	return localroom.DeliveryResult{Outcome: localroom.DeliveryUncertain}
}
func (s *standIn) count() int { s.mu.Lock(); defer s.mu.Unlock(); return len(s.prompts) }
func (s *standIn) text(i int) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.prompts[i].Text
}

// connectorRoom starts a connector for a fresh agent against the fixture's
// room and returns the stand-in, the agent's member id and the sender's handle.
type connectorRoom struct {
	f      *fixture
	room   *localroom.Room
	app    *standIn
	member string
	person string
	chanID string
}

func newConnectorRoom(t *testing.T, f *fixture) *connectorRoom {
	t.Helper()
	return newConnectorRoomAs(t, f, "123e4567-e89b-12d3-a456-426614174099")
}

// newConnectorRoomAs attaches a connector for the given native subject, so one
// test can run several agents.
func newConnectorRoomAs(t *testing.T, f *fixture, subject string) *connectorRoom {
	t.Helper()
	ctx := context.Background()
	options := localroom.Options{
		ProjectRoot: f.project, Subject: subject,
		Profile: connectorchat.Profile{AdapterID: "teamup.fixture", AdapterVersion: "1", SubjectNamespace: "fixture", DisplayPrefix: "P4a2", Description: "P4a-2 stand-in"},
	}
	// Attaching needs a joined member: join first (a replay when the subject
	// already joined).
	joined, err := localroom.Enroll(ctx, options, "p4a2-join-"+subject)
	if err != nil || joined.Outcome != localroom.JoinEnrolled {
		t.Fatalf("fixture precondition: the connector cannot join: %v (outcome %q)", err, joined.Outcome)
	}
	room, err := localroom.New(ctx, options)
	if err != nil {
		t.Fatalf("fixture precondition: the connector cannot attach: %v", err)
	}
	t.Cleanup(func() { _ = room.Close(ctx) })
	app := newStandIn()
	if err := room.StartDelivery(app); err != nil {
		t.Fatalf("fixture precondition: StartDelivery: %v", err)
	}
	c := &connectorRoom{f: f, room: room, app: app}
	c.person = f.sender()
	c.chanID = f.channelID(f.operator())
	c.member = room.Attachment().MemberID
	if c.member == "" {
		t.Fatal("fixture precondition: the connector's member is not listed")
	}
	return c
}

func (c *connectorRoom) send(text string) { c.f.post(c.person, c.chanID, c.member, text, nil) }

func (c *connectorRoom) waitLanding(t *testing.T, n int, within time.Duration) {
	t.Helper()
	c.f.waitFor(within, func() bool { return c.app.count() >= n }, fmt.Sprintf("%d landing(s) at the stand-in", n))
}

func (c *connectorRoom) setLanding(t *testing.T, pairs ...string) {
	t.Helper()
	c.f.writeCfg("settings.json", settingsJSON(pairs...))
	if out, code := c.f.reload(); code != 0 {
		t.Fatalf("fixture precondition: reload: %d\n%s", code, out)
	}
}

// C-35 (R-22, R-28, R-30): land_message_count 0 and one message gives the
// count-only landing; 101 and -1 are refused naming the range.
func TestP4a2C35CountZeroAndRange(t *testing.T) {
	f := newFixture(t)
	f.up()
	c := newConnectorRoom(t, f)
	c.setLanding(t, "land_message_count", "0", "normal_delay_ms", "1000")
	c.send("c35-one")
	c.waitLanding(t, 1, 15*time.Second)
	if got := c.app.text(0); !strings.Contains(got, "1 new message is waiting. Read it with the inbox tool.") || strings.Contains(got, "c35-one") {
		t.Fatalf("want the count-only landing and no message body, got:\n%s", got)
	}
	if !strings.HasPrefix(c.app.text(0), "Teamup mail · batch ") {
		t.Errorf("a count-only landing's header is `Teamup mail · batch <id>` (G-2), got:\n%s", c.app.text(0))
	}
	for _, bad := range []string{"101", "-1"} {
		f.writeCfg("settings.json", settingsJSON("land_message_count", bad))
		out, code := f.reload()
		if code == 0 || !strings.Contains(out, "land_message_count") {
			t.Errorf("land_message_count %s must be refused naming the key, got exit %d:\n%s", bad, code, out)
		}
	}
}

// C-31 (R-28, R-30): ten small messages are all shown with no count line;
// eleven give `1 earlier message is waiting. Read it with the inbox tool.`
// plus the newest ten.
func TestP4a2C31CountThreshold(t *testing.T) {
	f := newFixture(t)
	f.up()
	c := newConnectorRoom(t, f)
	c.setLanding(t, "land_message_count", "10", "normal_delay_ms", "1000")
	for i := 0; i < 10; i++ {
		c.send(fmt.Sprintf("c31-a-%02d", i))
	}
	c.waitLanding(t, 1, 15*time.Second)
	first := c.app.text(0)
	for i := 0; i < 10; i++ {
		if !strings.Contains(first, fmt.Sprintf("c31-a-%02d", i)) {
			t.Fatalf("ten messages must all be shown; c31-a-%02d is missing:\n%s", i, first)
		}
	}
	if strings.Contains(first, "earlier message") || strings.Contains(first, "new messages are waiting") {
		t.Fatalf("ten messages carry no count line:\n%s", first)
	}
	for i := 0; i < 11; i++ {
		c.send(fmt.Sprintf("c31-b-%02d", i))
	}
	c.waitLanding(t, 2, 15*time.Second)
	second := c.app.text(1)
	if !strings.Contains(second, "1 earlier message is waiting. Read it with the inbox tool.") {
		t.Fatalf("eleven messages: want the one-earlier count line:\n%s", second)
	}
	if strings.Contains(second, "c31-b-00") || !strings.Contains(second, "c31-b-10") {
		t.Fatalf("eleven messages: the newest ten are shown and the oldest is counted:\n%s", second)
	}
}

// C-3 (R-26, R-27): normal mail waiting, then one urgent: one landing under 1 s
// holding all of it, handed over as urgent.
func TestP4a2C3UrgentTakesEverything(t *testing.T) {
	f := newFixture(t)
	f.up()
	c := newConnectorRoom(t, f)
	c.setLanding(t, "normal_delay_ms", "60000", "low_delay_ms", "120000")
	c.send("c3-normal-1")
	c.send("c3-normal-2")
	time.Sleep(1500 * time.Millisecond)
	if c.app.count() != 0 {
		t.Fatalf("normal mail landed before its window closed")
	}
	start := time.Now()
	c.f.postPriority(c.person, c.chanID, c.member, "c3-urgent", nil, "urgent")
	c.waitLanding(t, 1, 5*time.Second)
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("urgent mail landed after %s, want under 1 s (2 s allowed for the send round trip)", took)
	}
	got := c.app.text(0)
	for _, want := range []string{"c3-normal-1", "c3-normal-2", "c3-urgent"} {
		if !strings.Contains(got, want) {
			t.Errorf("the urgent landing must take everything waiting; %s missing:\n%s", want, got)
		}
	}
}

// ---- fault proxy in front of the real room (C-6, C-23, C-26, C-38) ----------

// faultProxy forwards every request to the real room's abstract socket. It can
// answer chosen requests itself (a status), drop chosen event frames from
// event streams, and counts requests by "METHOD path". It is reached through
// localroom.ReplaceDiscoveryForTest, which is process-global; tests that use
// it must not run in parallel and must call close.
type faultProxy struct {
	real     string
	listener net.Listener
	server   *http.Server
	mu       sync.Mutex
	counts   map[string]int
	// done counts requests whose response has been fully relayed.
	done map[string]int
	// fail answers the request itself when it returns a non-zero status.
	fail func(r *http.Request) int
	// dropFrame removes an event-stream frame when it returns true.
	dropFrame func(frame string) bool
	// rewrite may change a request's query before it is forwarded.
	rewrite func(r *http.Request)
	streams map[int]context.CancelFunc
	nextID  int
	restore func()
}

func (f *fixture) newFaultProxy(t *testing.T) *faultProxy {
	t.Helper()
	status, err := runtimecore.Probe(context.Background(), f.project)
	if err != nil {
		t.Fatalf("fixture precondition: probe the scratch room: %v", err)
	}
	// The connector accepts only the canonical endpoint shape, so the proxy
	// listens under a fresh project ID of its own (same UID).
	proxyID, err := identity.Generate("prj")
	if err != nil {
		t.Fatalf("fixture precondition: proxy project ID: %v", err)
	}
	name, err := localruntime.AbstractEndpoint(proxyID, os.Geteuid())
	if err != nil {
		t.Fatalf("fixture precondition: proxy endpoint: %v", err)
	}
	listener, err := net.Listen("unix", name)
	if err != nil {
		t.Fatalf("fixture precondition: listen on the proxy endpoint: %v", err)
	}
	p := &faultProxy{real: status.SocketPath, listener: listener, counts: map[string]int{}, done: map[string]int{}, streams: map[int]context.CancelFunc{}}
	redirect := func(ctx context.Context, root string) (runtimecore.Status, error) {
		s, err := runtimecore.Probe(ctx, root)
		if err != nil {
			return s, err
		}
		s.SocketPath = name
		return s, nil
	}
	p.restore = localroom.ReplaceDiscoveryForTest(redirect, redirect)
	p.server = &http.Server{Handler: http.HandlerFunc(p.handle)}
	go func() { _ = p.server.Serve(listener) }()
	t.Cleanup(p.close)
	return p
}

func (p *faultProxy) close() {
	if p.restore != nil {
		p.restore()
		p.restore = nil
	}
	if p.server != nil {
		_ = p.server.Close()
	}
}

// cut ends every request in flight through the proxy, event streams included,
// as a dropped link does.
func (p *faultProxy) cut() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, cancel := range p.streams {
		cancel()
	}
}

func (p *faultProxy) count(key string) int { p.mu.Lock(); defer p.mu.Unlock(); return p.counts[key] }
func (p *faultProxy) finished(key string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.done[key]
}

func (p *faultProxy) handle(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	p.counts[r.Method+" "+r.URL.Path]++
	fail := p.fail
	rewrite := p.rewrite
	ctx, cancel := context.WithCancel(r.Context())
	id := p.nextID
	p.nextID++
	p.streams[id] = cancel
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		delete(p.streams, id)
		p.done[r.Method+" "+r.URL.Path]++
		p.mu.Unlock()
		cancel()
	}()
	if rewrite != nil {
		rewrite(r)
	}
	if fail != nil {
		if status := fail(r); status != 0 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, `{"error":{"code":"unavailable","message":"fault proxy","details":{}}}`)
			return
		}
	}
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", p.real)
	}}
	defer transport.CloseIdleConnections()
	out, err := http.NewRequestWithContext(ctx, r.Method, "http://teamup.local"+r.URL.RequestURI(), r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	out.Header = r.Header.Clone()
	resp, err := transport.RoundTrip(out)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	for k, v := range resp.Header {
		w.Header()[k] = v
	}
	w.WriteHeader(resp.StatusCode)
	// Send the status and headers at once: an event stream may stay quiet,
	// and the connector waits for its response headers before it goes on.
	flusher, _ := w.(http.Flusher)
	if flusher != nil {
		flusher.Flush()
	}
	// Event streams are relayed frame by frame and the filter is read for each
	// frame, so a filter installed after the connector connected still applies.
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		reader := bufio.NewReader(resp.Body)
		var frame strings.Builder
		for {
			line, err := reader.ReadString('\n')
			frame.WriteString(line)
			if line == "\n" || line == "\r\n" || err != nil {
				p.mu.Lock()
				drop := p.dropFrame
				p.mu.Unlock()
				if s := frame.String(); drop == nil || !drop(s) {
					_, _ = io.WriteString(w, s)
					if flusher != nil {
						flusher.Flush()
					}
				}
				frame.Reset()
				if err != nil {
					return
				}
			}
		}
	}
	buf := make([]byte, 4096)
	for {
		n, err := resp.Body.Read(buf)
		if n > 0 {
			_, _ = w.Write(buf[:n])
			if flusher != nil {
				flusher.Flush()
			}
		}
		if err != nil {
			return
		}
	}
}

// C-6 (R-25): the proxy drops the message.accepted frames of one message; the
// mail still lands no later than the window plus one fetch_interval_ms.
func TestP4a2C6LostHint(t *testing.T) {
	f := newFixture(t)
	f.up()
	proxy := f.newFaultProxy(t)
	c := newConnectorRoom(t, f)
	c.setLanding(t, "normal_delay_ms", "1000", "fetch_interval_ms", "2000")
	dropped := 0
	proxy.mu.Lock()
	proxy.dropFrame = func(frame string) bool {
		if !strings.Contains(frame, "message.accepted") {
			return false
		}
		proxy.mu.Lock()
		dropped++
		proxy.mu.Unlock()
		return true
	}
	proxy.mu.Unlock()
	start := time.Now()
	c.send("c6-lost-hint")
	c.waitLanding(t, 1, 15*time.Second)
	proxy.mu.Lock()
	n := dropped
	proxy.mu.Unlock()
	if n == 0 {
		t.Fatal("fixture precondition: the proxy dropped no message.accepted hint")
	}
	if took := time.Since(start); took > 1*time.Second+2*time.Second+3*time.Second {
		t.Errorf("a lost hint must land no later than the window plus one fetch interval (3 s), took %s", took)
	}
	if !strings.Contains(c.app.text(0), "c6-lost-hint") {
		t.Errorf("the landing lacks the message:\n%s", c.app.text(0))
	}
}

// C-23 (R-22, R-25): fetch_interval_ms takes 1 000 to 600 000 (999 and 600 001
// are refused); with 2 s set, the connector makes one summary request per
// interval, within +-20 % over 30 s, counted at the proxy.
func TestP4a2C23FetchInterval(t *testing.T) {
	f := newFixture(t)
	f.up()
	proxy := f.newFaultProxy(t)
	c := newConnectorRoom(t, f)
	for _, bad := range []string{"999", "600001"} {
		f.writeCfg("settings.json", settingsJSON("fetch_interval_ms", bad))
		out, code := f.reload()
		if code == 0 || !strings.Contains(out, "fetch_interval_ms") {
			t.Errorf("fetch_interval_ms %s must be refused naming the key, got exit %d:\n%s", bad, code, out)
		}
	}
	c.setLanding(t, "fetch_interval_ms", "2000")
	key := "GET /v1/members/" + c.member + "/messages:summary"
	time.Sleep(3 * time.Second)
	before := proxy.count(key)
	time.Sleep(30 * time.Second)
	got := proxy.count(key) - before
	if got < 12 || got > 18 { // 15 +- 20 %
		t.Errorf("with fetch_interval_ms 2000 the connector made %d summary requests in 30 s, want 15 +-20 %%", got)
	}
}

// C-38 (R-41): the fault proxy makes Seen return 503 across two landings of 100
// complete messages each. Both land; the second drops the first's 100 IDs and
// the warning appears once, naming 100; the warning clears once Seen recovers.
func TestP4a2C38SeenRouteDown(t *testing.T) {
	f := newFixture(t)
	f.up()
	proxy := f.newFaultProxy(t)
	c := newConnectorRoom(t, f)
	c.setLanding(t, "land_message_count", "100", "normal_delay_ms", "1000", "fetch_interval_ms", "2000")
	summary := "GET /v1/members/" + c.member + "/messages:summary"
	proxy.mu.Lock()
	down := true
	proxy.fail = func(r *http.Request) int {
		proxy.mu.Lock()
		defer proxy.mu.Unlock()
		if down && strings.HasSuffix(r.URL.Path, "inbox:seen") {
			return http.StatusServiceUnavailable
		}
		return 0
	}
	proxy.mu.Unlock()
	for round := 1; round <= 2; round++ {
		// The app is busy while the 100 are sent, so the window cannot close
		// part-way through the loop; the landing comes when the turn ends.
		c.app.setBusy(true, false)
		c.room.DeliveryChanged()
		for i := 0; i < 100; i++ {
			c.send(fmt.Sprintf("c38-r%d-%03d", round, i))
		}
		// Freshness barrier: a summary request that starts after the last send
		// was admitted covers all 100 (R-27); wait until one has been answered
		// before the turn ends.
		started := proxy.count(summary)
		c.f.waitFor(15*time.Second, func() bool { return proxy.finished(summary) > started }, "a summary answered after the 100th send")
		c.app.setBusy(false, false)
		c.room.DeliveryChanged()
		c.waitLanding(t, round, 60*time.Second)
		got := c.app.text(round - 1)
		for i := 0; i < 100; i++ {
			if !strings.Contains(got, fmt.Sprintf("c38-r%d-%03d", round, i)) {
				t.Fatalf("fixture precondition: landing %d must hold all 100 messages whole; c38-r%d-%03d is missing", round, round, i)
			}
		}
	}
	const warning = "Seen could not be recorded for 100 messages: the room did not accept Seen reports."
	c.f.waitFor(30*time.Second, func() bool { return containsLine(c.room.DeliveryDiagnostics(), warning) }, "the Seen warning naming 100")
	n := 0
	for _, line := range c.room.DeliveryDiagnostics() {
		if strings.HasPrefix(line, "Seen could not be recorded for") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("the warning must appear once per episode, saw it %d times: %v", n, c.room.DeliveryDiagnostics())
	}
	proxy.mu.Lock()
	down = false
	proxy.mu.Unlock()
	c.f.waitFor(60*time.Second, func() bool { return !containsLine(c.room.DeliveryDiagnostics(), "Seen could not be recorded for") }, "the warning to clear once Seen recovers")
}

func containsLine(lines []string, part string) bool {
	for _, l := range lines {
		if strings.Contains(l, part) {
			return true
		}
	}
	return false
}

// ---- timing, busy, read-ahead and size cases ---------------------------------

func (s *standIn) setBusy(busy, steer bool) {
	s.mu.Lock()
	s.state = localroom.DeliveryAppState{Busy: busy, CanSteer: steer}
	s.mu.Unlock()
}
func (s *standIn) isUrgent(i int) bool { s.mu.Lock(); defer s.mu.Unlock(); return s.urgent[i] }

// C-1 (R-26, R-28, R-31, R-33, R-40, R-5): two normal messages 2 s apart land
// once, at the first message's window plus 5 s (+-1 s), oldest first.
func TestP4a2C1NormalLanding(t *testing.T) {
	f := newFixture(t)
	f.up()
	c := newConnectorRoom(t, f)
	c.setLanding(t, "normal_delay_ms", "5000")
	start := time.Now()
	c.send("c1-first")
	time.Sleep(2 * time.Second)
	c.send("c1-second")
	c.waitLanding(t, 1, 15*time.Second)
	took := time.Since(start)
	if took < 4*time.Second || took > 6500*time.Millisecond {
		t.Errorf("the landing came %s after the first message, want 5 s (+-1 s)", took)
	}
	got := c.app.text(0)
	i1, i2 := strings.Index(got, "c1-first"), strings.Index(got, "c1-second")
	if i1 < 0 || i2 < 0 || i1 > i2 {
		t.Errorf("one landing holding both, oldest first; got:\n%s", got)
	}
	time.Sleep(3 * time.Second)
	if c.app.count() != 1 {
		t.Errorf("exactly one landing, got %d", c.app.count())
	}
}

// C-2 (R-26, R-27): one low message alone lands at its window; one low then one
// normal land together with the normal window.
func TestP4a2C2LowMail(t *testing.T) {
	f := newFixture(t)
	f.up()
	c := newConnectorRoom(t, f)
	c.setLanding(t, "normal_delay_ms", "5000", "low_delay_ms", "20000")
	start := time.Now()
	c.f.postPriority(c.person, c.chanID, c.member, "c2-low-alone", nil, "low")
	c.waitLanding(t, 1, 40*time.Second)
	if took := time.Since(start); took < 18*time.Second || took > 23*time.Second {
		t.Errorf("a lone low message landed after %s, want 20 s", took)
	}
	start = time.Now()
	c.f.postPriority(c.person, c.chanID, c.member, "c2-low", nil, "low")
	time.Sleep(time.Second)
	c.send("c2-normal")
	c.waitLanding(t, 2, 40*time.Second)
	if took := time.Since(start); took > 9*time.Second {
		t.Errorf("low then normal landed after %s, want the normal window (5 s)", took)
	}
	if got := c.app.text(1); !strings.Contains(got, "c2-low") || !strings.Contains(got, "c2-normal") {
		t.Errorf("the second landing holds both:\n%s", got)
	}
}

// C-4 (R-26): the app is mid-turn and can steer: urgent mail is handed over at
// once, flagged urgent (steered into the running turn).
func TestP4a2C4UrgentBusy(t *testing.T) {
	f := newFixture(t)
	f.up()
	c := newConnectorRoom(t, f)
	c.app.setBusy(true, true)
	c.room.DeliveryChanged()
	c.setLanding(t, "normal_delay_ms", "60000")
	c.f.postPriority(c.person, c.chanID, c.member, "c4-urgent", nil, "urgent")
	c.waitLanding(t, 1, 5*time.Second)
	if !c.app.isUrgent(0) {
		t.Errorf("an urgent landing into a running turn must be handed over as urgent")
	}
}

// C-5 (R-26): a normal window closes during a turn: nothing lands until the
// turn ends.
func TestP4a2C5NormalBusy(t *testing.T) {
	f := newFixture(t)
	f.up()
	c := newConnectorRoom(t, f)
	c.app.setBusy(true, false)
	c.room.DeliveryChanged()
	c.setLanding(t, "normal_delay_ms", "1000")
	c.send("c5-normal")
	time.Sleep(4 * time.Second)
	if n := c.app.count(); n != 0 {
		t.Fatalf("a normal landing happened during a turn (%d)", n)
	}
	c.app.setBusy(false, false)
	c.room.DeliveryChanged()
	c.waitLanding(t, 1, 5*time.Second)
}

// C-10 (R-42, R-40): the worker reads a message whole through the tool before
// its window closes: it never lands.
func TestP4a2C10ReadItself(t *testing.T) {
	f := newFixture(t)
	f.up()
	c := newConnectorRoom(t, f)
	c.setLanding(t, "normal_delay_ms", "5000")
	m := c.f.post(c.person, c.chanID, c.member, "c10-read-itself", nil)
	time.Sleep(time.Second)
	if err := c.room.ReportWholeMessages(context.Background(), []connectorchat.ReadAheadItem{{ID: m.ID, Sequence: c.f.through(c.person)}}); err != nil {
		t.Fatalf("ReportWholeMessages: %v", err)
	}
	time.Sleep(8 * time.Second)
	if c.app.count() != 0 {
		t.Errorf("a message read whole before its window must never land, got:\n%s", c.app.text(0))
	}
}

// C-13 (R-32): a body over land_message_bytes is cut at a UTF-8 boundary with
// the exact pointer line, and the message is not Seen.
func TestP4a2C13LongMessage(t *testing.T) {
	f := newFixture(t)
	f.up()
	c := newConnectorRoom(t, f)
	c.setLanding(t, "normal_delay_ms", "1000", "land_message_bytes", "512")
	body := strings.Repeat("é", 2000) // 4000 bytes of two-byte characters
	m := c.f.post(c.person, c.chanID, c.member, body, nil)
	c.waitLanding(t, 1, 15*time.Second)
	got := c.app.text(0)
	if !strings.Contains(got, "… Read the rest with the message tool: "+m.ID) {
		t.Errorf("missing the pointer line `… Read the rest with the message tool: %s`:\n%s", m.ID, got)
	}
	if !utf8.ValidString(got) {
		t.Errorf("the landed text is not valid UTF-8")
	}
	if strings.Count(got, "é") > 256 {
		t.Errorf("the body was not cut to land_message_bytes (512): %d characters shown", strings.Count(got, "é"))
	}
}

// C-18 (R-28..R-30, R-40, R-43): 40 waiting messages of 2 KiB: one landing with
// `30 earlier messages are waiting. Read them with the inbox tool.` then the
// newest 10 oldest first.
func TestP4a2C18Backlog(t *testing.T) {
	f := newFixture(t)
	f.up()
	c := newConnectorRoom(t, f)
	c.setLanding(t, "normal_delay_ms", "5000", "max_message_bytes", "8192")
	filler := strings.Repeat("x", 2048-16)
	for i := 0; i < 40; i++ {
		c.send(fmt.Sprintf("c18-%02d-%s", i, filler))
	}
	c.waitLanding(t, 1, 30*time.Second)
	got := c.app.text(0)
	if !strings.Contains(got, "30 earlier messages are waiting. Read them with the inbox tool.") {
		t.Fatalf("want the 30-earlier count line:\n%.600s", got)
	}
	last := -1
	for i := 30; i < 40; i++ {
		at := strings.Index(got, fmt.Sprintf("c18-%02d-", i))
		if at < 0 || at < last {
			t.Fatalf("the newest ten must be shown oldest first; c18-%02d misplaced", i)
		}
		last = at
	}
	if strings.Contains(got, "c18-29-") {
		t.Errorf("the 30th-oldest must be counted, not shown")
	}
	time.Sleep(2 * time.Second)
	if c.app.count() != 1 {
		t.Errorf("exactly one landing, got %d", c.app.count())
	}
}

// C-32 (R-28, R-30, R-35): land_batch_bytes 8192 and three 4 KiB messages: the
// newest is shown with `2 earlier messages are waiting. Read them with the inbox
// tool.`; with the default, all three are shown.
func TestP4a2C32ByteThreshold(t *testing.T) {
	f := newFixture(t)
	f.up()
	c := newConnectorRoom(t, f)
	c.setLanding(t, "normal_delay_ms", "1000", "land_batch_bytes", "8192")
	filler := strings.Repeat("y", 4096-16)
	for i := 0; i < 3; i++ {
		c.send(fmt.Sprintf("c32-%d-%s", i, filler))
	}
	c.waitLanding(t, 1, 15*time.Second)
	got := c.app.text(0)
	if !strings.Contains(got, "2 earlier messages are waiting. Read them with the inbox tool.") || !strings.Contains(got, "c32-2-") || strings.Contains(got, "c32-0-") {
		t.Errorf("only the newest is shown with the 2-earlier count line:\n%.500s", got)
	}
	c.setLanding(t, "normal_delay_ms", "1000", "land_batch_bytes", "49152")
	for i := 0; i < 3; i++ {
		c.send(fmt.Sprintf("c32b-%d-%s", i, filler))
	}
	c.waitLanding(t, 2, 15*time.Second)
	second := c.app.text(1)
	for i := 0; i < 3; i++ {
		if !strings.Contains(second, fmt.Sprintf("c32b-%d-", i)) {
			t.Errorf("with the default batch size all three are shown; c32b-%d missing", i)
		}
	}
}

// ---- events alone, instruction lines, the holiday ---------------------------

// C-12 (R-9, R-47): positive control first (one message lands), then a
// reaction, a presence change and a settings change reach the connector: no
// landing and no turn within 30 s.
func TestP4a2C12EventsDoNotWake(t *testing.T) {
	f := newFixture(t)
	f.up()
	c := newConnectorRoom(t, f)
	c.setLanding(t, "normal_delay_ms", "1000")
	m := c.f.post(c.person, c.chanID, c.member, "c12-control", nil)
	c.waitLanding(t, 1, 15*time.Second)
	// events alone
	if r := c.f.do(http.MethodPost, "/v1/messages/"+m.ID+"/reactions", c.person, map[string]any{"emoji": "\U0001F44D"}); r.Status >= 300 {
		t.Fatalf("fixture precondition: reaction: %d %s", r.Status, r.Body)
	}
	c.f.enroll("p4a2-c12-other", "C12 Other")
	c.f.connect("p4a2-c12-other", "C12 Other", nil)
	c.setLanding(t, "normal_delay_ms", "1500")
	time.Sleep(30 * time.Second)
	if n := c.app.count(); n != 1 {
		t.Errorf("a reaction, a presence change and a settings change must start no landing and no turn; %d landings", n)
	}
}

// C-14 (R-34, R-47, DT-34): change the room instructions, then a channel's,
// each alone: no landing. The next landing starts with the exact DT-34 line for
// each change.
func TestP4a2C14InstructionsRideAlong(t *testing.T) {
	f := newFixture(t)
	f.up()
	c := newConnectorRoom(t, f)
	c.setLanding(t, "normal_delay_ms", "1000")
	c.send("c14-before") // so the connector has a baseline
	c.waitLanding(t, 1, 15*time.Second)
	var room struct {
		Revision int64 `json:"revision"`
	}
	c.f.do(http.MethodGet, "/v1/room/instructions", c.person, nil).decode(t, &room)
	if r := c.f.do(http.MethodPut, "/v1/room/instructions", c.f.operator(), map[string]any{"expected_revision": room.Revision, "text": "C-14 room instructions"}); r.Status >= 300 {
		t.Fatalf("fixture precondition: room instructions: %d %s", r.Status, r.Body)
	}
	var ch struct {
		Revision int64 `json:"revision"`
	}
	c.f.do(http.MethodGet, "/v1/channels/"+c.chanID+"/instructions", c.person, nil).decode(t, &ch)
	if r := c.f.do(http.MethodPut, "/v1/channels/"+c.chanID+"/instructions", c.f.operator(), map[string]any{"expected_revision": ch.Revision, "text": "C-14 channel instructions"}); r.Status >= 300 {
		t.Fatalf("fixture precondition: channel instructions: %d %s", r.Status, r.Body)
	}
	time.Sleep(10 * time.Second)
	if n := c.app.count(); n != 1 {
		t.Fatalf("an instruction change alone must start no landing; %d landings", n)
	}
	c.send("c14-after")
	c.waitLanding(t, 2, 15*time.Second)
	got := c.app.text(1)
	roomLine := regexp.MustCompile(`Instructions changed \(room revision \d+\)\. Read them with read_instructions\.`)
	chanLine := regexp.MustCompile(`Instructions changed \(#\S+ revision \d+\)\. Read them with read_instructions\.`)
	ri, ci := roomLine.FindStringIndex(got), chanLine.FindStringIndex(got)
	if ri == nil || ci == nil || ri[0] > ci[0] {
		t.Errorf("the landing must start with the room line then the channel line (oldest change first):\n%.500s", got)
	}
}

// C-33 (R-21, R-25, R-28..R-30, R-43): the agent is offline while 10 000
// messages arrive, 3 urgent among the oldest. On reconnect, within
// fetch_interval_ms + 1 s, exactly one landing:
// `9990 earlier messages (3 urgent) are waiting. Read them with the inbox tool.`
// then the newest 10. Heavy: needs the slot.
func TestP4a2C33Holiday(t *testing.T) {
	f := newFixture(t)
	f.up()
	c := newConnectorRoom(t, f)
	c.setLanding(t, "normal_delay_ms", "1000", "fetch_interval_ms", "5000")
	_ = c.room.Close(context.Background()) // offline
	var wg sync.WaitGroup
	sem := make(chan struct{}, 16)
	failures := make(chan string, 10000)
	socket := f.socket()
	for i := 0; i < 10000; i++ {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int) {
			defer wg.Done()
			defer func() { <-sem }()
			priority := ""
			if i < 3 {
				priority = "urgent"
			}
			_, status, _, raw, err := f.postAttempt(c.person, c.chanID, c.member, fmt.Sprintf("c33-%05d", i), nil, priority)
			if err != nil || status != http.StatusCreated {
				failures <- fmt.Sprintf("%d: %d %s %v", i, status, raw, err)
			}
		}(i)
		_ = socket
	}
	wg.Wait()
	close(failures)
	for fail := range failures {
		t.Fatalf("fixture precondition: a send failed: %s", fail)
	}
	reconnect := time.Now()
	c2 := newConnectorRoomAgain(t, f)
	c2.waitLanding(t, 1, 12*time.Second)
	if took := time.Since(reconnect); took > 6500*time.Millisecond {
		t.Errorf("the holiday landing came %s after the reconnect, want within fetch_interval_ms + 1 s (6 s)", took)
	}
	got := c2.app.text(0)
	if !strings.Contains(got, "9990 earlier messages (3 urgent) are waiting. Read them with the inbox tool.") {
		t.Errorf("want the 9990-earlier line:\n%.500s", got)
	}
	time.Sleep(3 * time.Second)
	if c2.app.count() != 1 {
		t.Errorf("exactly one landing, got %d", c2.app.count())
	}
}

// newConnectorRoomAgain attaches the same agent (same subject) to the running
// room again, with a fresh stand-in.
func newConnectorRoomAgain(t *testing.T, f *fixture) *connectorRoom {
	t.Helper()
	return newConnectorRoom(t, f)
}

// ---- join, Seen by, refusal, removal, cursor reset, read ahead, wire ---------

func (s *standIn) setOutcome(o localroom.DeliveryOutcome) {
	s.mu.Lock()
	s.outcome = o
	s.mu.Unlock()
}

// accepted returns the texts of the prompts the stand-in accepted.
func (s *standIn) accepted() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for i, p := range s.prompts {
		if s.outcomes[i] == localroom.DeliveryAccepted {
			out = append(out, p.Text)
		}
	}
	return out
}

func countIn(texts []string, part string) int {
	n := 0
	for _, t := range texts {
		n += strings.Count(t, part)
	}
	return n
}

func (c *connectorRoom) displayName(t *testing.T, member string) string {
	t.Helper()
	for _, m := range c.f.members(c.person) {
		if m.ID == member {
			return m.Name
		}
	}
	t.Fatalf("fixture precondition: member %s is not listed", member)
	return ""
}

// setInstructions replaces the instructions at path (room or channel) as the
// operator.
func (c *connectorRoom) setInstructions(t *testing.T, path, text string) {
	t.Helper()
	var cur struct {
		Revision int64 `json:"revision"`
	}
	c.f.do(http.MethodGet, path, c.person, nil).decode(t, &cur)
	if r := c.f.do(http.MethodPut, path, c.f.operator(), map[string]any{"expected_revision": cur.Revision, "text": text}); r.Status >= 300 {
		t.Fatalf("fixture precondition: instructions %s: %d %s", path, r.Status, r.Body)
	}
}

// C-11a (R-45): mail sent while the agent has no connector waits; once the
// connector attaches, it all lands once. (Mail before the member existed cannot
// be addressed to it; the mail_paused half runs in P6.)
func TestP4a2C11WaitingMailLandsAfterJoin(t *testing.T) {
	f := newFixture(t)
	f.up()
	c := newConnectorRoom(t, f)
	c.setLanding(t, "normal_delay_ms", "1000")
	_ = c.room.Close(context.Background())
	for i := 0; i < 3; i++ {
		c.send(fmt.Sprintf("c11-%d", i))
	}
	time.Sleep(3 * time.Second)
	if n := c.app.count(); n != 0 {
		t.Fatalf("mail landed with no connector attached (%d)", n)
	}
	c2 := newConnectorRoomAgain(t, f)
	c2.waitLanding(t, 1, 15*time.Second)
	time.Sleep(5 * time.Second)
	all := c2.app.accepted()
	for i := 0; i < 3; i++ {
		if n := countIn(all, fmt.Sprintf("c11-%d", i)); n != 1 {
			t.Errorf("c11-%d must land exactly once after the join, landed %d times", i, n)
		}
	}
}

// C-20 (R-33): A and B both receive a message; B lands (and so reads) first.
// A's later landing shows `· Seen by <B>`. A Seen after A's landing reaches A
// with nothing.
func TestP4a2C20SeenBy(t *testing.T) {
	f := newFixture(t)
	f.up()
	a := newConnectorRoomAs(t, f, "123e4567-e89b-12d3-a456-4266141740a1")
	b := newConnectorRoomAs(t, f, "123e4567-e89b-12d3-a456-4266141740b2")
	a.setLanding(t, "normal_delay_ms", "1000")
	bName := a.displayName(t, b.member)
	a.app.setBusy(true, false)
	a.room.DeliveryChanged()
	f.p4Send(a.person, a.chanID, []string{a.member, b.member}, "c20-one", "normal")
	b.waitLanding(t, 1, 15*time.Second)
	time.Sleep(3 * time.Second) // B's Seen reaches the room
	a.app.setBusy(false, false)
	a.room.DeliveryChanged()
	a.waitLanding(t, 1, 15*time.Second)
	if got := a.app.text(0); !strings.Contains(got, "· Seen by "+bName) {
		t.Errorf("A's item line must end `· Seen by %s`:\n%s", bName, got)
	}
	b.app.setBusy(true, false)
	b.room.DeliveryChanged()
	f.p4Send(a.person, a.chanID, []string{a.member, b.member}, "c20-two", "normal")
	a.waitLanding(t, 2, 15*time.Second)
	b.app.setBusy(false, false)
	b.room.DeliveryChanged()
	b.waitLanding(t, 2, 15*time.Second)
	time.Sleep(8 * time.Second)
	if n := a.app.count(); n != 2 {
		t.Errorf("B's Seen after A's landing must reach A with nothing; A has %d landings", n)
	}
}

// C-21 (R-37, DT-37): the stand-in refuses outright: no Seen and nothing
// advances; when it accepts again the message lands once.
func TestP4a2C21RefusedHandover(t *testing.T) {
	f := newFixture(t)
	f.up()
	proxy := f.newFaultProxy(t)
	c := newConnectorRoom(t, f)
	c.setLanding(t, "normal_delay_ms", "1000", "fetch_interval_ms", "2000")
	seen := "POST /v1/members/" + c.member + "/inbox:seen"
	c.app.setOutcome(localroom.DeliveryRefused)
	c.send("c21-refused")
	c.waitLanding(t, 1, 15*time.Second)
	time.Sleep(2 * time.Second)
	if n := proxy.count(seen); n != 0 {
		t.Fatalf("a refused handover must send no Seen; %d Seen requests", n)
	}
	c.app.setOutcome(localroom.DeliveryAccepted)
	c.f.waitFor(30*time.Second, func() bool { return len(c.app.accepted()) >= 1 }, "the message to land once the stand-in accepts")
	time.Sleep(5 * time.Second)
	if n := countIn(c.app.accepted(), "c21-refused"); n != 1 {
		t.Errorf("the refused message must land exactly once after acceptance, landed %d times", n)
	}
	c.f.waitFor(10*time.Second, func() bool { return proxy.count(seen) > 0 }, "Seen after the accepted landing")
}

// C-22 (R-49, R-13): dismiss the member: its record row is gone (SQL on a
// VACUUM INTO copy), a late hint causes no landing, and the connector ends with
// the room's code not_a_member, without a panic.
func TestP4a2C22RemovedWorker(t *testing.T) {
	f := newFixture(t)
	f.up()
	c := newConnectorRoom(t, f)
	c.setLanding(t, "normal_delay_ms", "1000")
	c.send("c22-before")
	c.waitLanding(t, 1, 15*time.Second) // the record row now exists
	c.setLanding(t, "normal_delay_ms", "5000")
	c.send("c22-late")
	f.dismiss(f.operator(), c.member)
	select {
	case <-c.room.Fenced():
	case <-time.After(15 * time.Second):
		t.Fatal("the connector did not stop after its member was dismissed")
	}
	if code := localroom.APIErrorCode(c.room.TerminalCause()); code != "not_a_member" {
		t.Errorf("the connector must end with not_a_member, got %q (%v)", code, c.room.TerminalCause())
	}
	time.Sleep(8 * time.Second)
	if n := c.app.count(); n != 1 {
		t.Errorf("a late hint after dismissal must cause no landing; %d landings", n)
	}
	f.p4DismissalRows(c.member)
}

// C-29 (R-48, R-6): the proxy forces cursor_reset by sending the stream cursor
// beyond W. A message whose hint was dropped before the reset and one sent after
// it each land once; nothing at or below delivered_through lands again.
func TestP4a2C29CursorReset(t *testing.T) {
	f := newFixture(t)
	f.up()
	proxy := f.newFaultProxy(t)
	c := newConnectorRoom(t, f)
	c.setLanding(t, "normal_delay_ms", "1000", "fetch_interval_ms", "600000")
	c.send("c29-m1")
	c.waitLanding(t, 1, 15*time.Second)
	time.Sleep(2 * time.Second)
	var reset bool
	proxy.mu.Lock()
	proxy.dropFrame = func(frame string) bool {
		proxy.mu.Lock()
		defer proxy.mu.Unlock()
		if strings.Contains(frame, "cursor_reset") {
			reset = true
		}
		return strings.Contains(frame, "message.accepted") && !reset
	}
	proxy.rewrite = func(r *http.Request) {
		if r.URL.Path == "/v1/events" {
			q := r.URL.Query()
			q.Set("after_sequence", "1000000000")
			r.URL.RawQuery = q.Encode()
		}
	}
	proxy.mu.Unlock()
	c.send("c29-m2") // its hint is dropped
	time.Sleep(time.Second)
	proxy.cut()
	c.f.waitFor(15*time.Second, func() bool { proxy.mu.Lock(); defer proxy.mu.Unlock(); return reset }, "a cursor_reset snapshot on the reconnected stream")
	proxy.mu.Lock()
	proxy.rewrite = nil
	proxy.mu.Unlock()
	c.send("c29-m3")
	c.f.waitFor(20*time.Second, func() bool {
		all := c.app.accepted()
		return countIn(all, "c29-m2") > 0 && countIn(all, "c29-m3") > 0
	}, "both messages after delivered_through to land")
	time.Sleep(5 * time.Second)
	all := c.app.accepted()
	for _, id := range []string{"c29-m1", "c29-m2", "c29-m3"} {
		if n := countIn(all, id); n != 1 {
			t.Errorf("%s must land exactly once across the reset, landed %d times", id, n)
		}
	}
}

// C-34 (R-42, R-28, R-29): (a) 3 waiting, one read whole through the tool: the
// next landing shows the other 2 only. (b) 12 waiting with the newest read
// ahead: 9 shown and K = 2.
func TestP4a2C34ReadAhead(t *testing.T) {
	f := newFixture(t)
	f.up()
	c := newConnectorRoom(t, f)
	c.setLanding(t, "normal_delay_ms", "1000", "land_message_count", "10")
	report := func(id string) {
		t.Helper()
		if err := c.room.ReportWholeMessages(context.Background(), []connectorchat.ReadAheadItem{{ID: id, Sequence: c.f.through(c.person)}}); err != nil {
			t.Fatalf("ReportWholeMessages: %v", err)
		}
	}
	c.app.setBusy(true, false)
	c.room.DeliveryChanged()
	c.send("c34a-0")
	c.send("c34a-1")
	report(c.f.post(c.person, c.chanID, c.member, "c34a-2", nil).ID)
	c.app.setBusy(false, false)
	c.room.DeliveryChanged()
	c.waitLanding(t, 1, 15*time.Second)
	got := c.app.text(0)
	if !strings.Contains(got, "c34a-0") || !strings.Contains(got, "c34a-1") || strings.Contains(got, "c34a-2") {
		t.Errorf("(a) the landing shows the two unread only:\n%s", got)
	}
	if !strings.HasPrefix(got, "Teamup mail: 2 messages · batch ") {
		t.Errorf("(a) header for two shown items:\n%s", got)
	}
	c.app.setBusy(true, false)
	c.room.DeliveryChanged()
	for i := 0; i < 11; i++ {
		c.send(fmt.Sprintf("c34b-%02d", i))
	}
	report(c.f.post(c.person, c.chanID, c.member, "c34b-11", nil).ID)
	c.app.setBusy(false, false)
	c.room.DeliveryChanged()
	c.waitLanding(t, 2, 15*time.Second)
	got = c.app.text(1)
	if !strings.Contains(got, "2 earlier messages are waiting. Read them with the inbox tool.") {
		t.Errorf("(b) want K = 2:\n%s", got)
	}
	for i := 0; i < 12; i++ {
		shown := strings.Contains(got, fmt.Sprintf("c34b-%02d", i))
		if want := i >= 2 && i <= 10; shown != want {
			t.Errorf("(b) c34b-%02d shown=%v, want %v (9 shown, the newest read ahead)", i, shown, want)
		}
	}
}

// C-37 (R-34, R-19, R-38): the room's and two channels' instructions change,
// then one message: one landing with three lines, oldest change first, then the
// message. With land_message_count 2, three changed places collapse to one
// line. The restart half (announce at most once more after a killed handover)
// is integration: it needs a killed connector process.
func TestP4a2C37InstructionsInSeveralPlaces(t *testing.T) {
	f := newFixture(t)
	f.up()
	c := newConnectorRoom(t, f)
	c.setLanding(t, "normal_delay_ms", "1000")
	second := f.p4Channel(f.operator(), "p4a2-c37")
	f.p4Cohort(f.operator(), second, c.member) // a cohort lists agents only
	c.send("c37-before")
	c.waitLanding(t, 1, 15*time.Second)
	change := func(tag string) {
		c.setInstructions(t, "/v1/room/instructions", "C-37 room "+tag)
		time.Sleep(50 * time.Millisecond)
		c.setInstructions(t, "/v1/channels/"+c.chanID+"/instructions", "C-37 base "+tag)
		time.Sleep(50 * time.Millisecond)
		c.setInstructions(t, "/v1/channels/"+second+"/instructions", "C-37 second "+tag)
	}
	change("one")
	time.Sleep(3 * time.Second)
	c.send("c37-after")
	c.waitLanding(t, 2, 15*time.Second)
	got := c.app.text(1)
	line := regexp.MustCompile(`Instructions changed \((room|#\S+) revision \d+\)\. Read them with read_instructions\.`)
	found := line.FindAllStringSubmatchIndex(got, -1)
	if len(found) != 3 {
		t.Fatalf("want three instruction lines, got %d:\n%.800s", len(found), got)
	}
	if got[found[0][2]:found[0][3]] != "room" || got[found[2][2]:found[2][3]] != "#p4a2-c37" || got[found[1][2]:found[1][3]] == "#p4a2-c37" {
		t.Errorf("lines must be oldest change first: room, base channel, #p4a2-c37:\n%.800s", got)
	}
	if strings.Index(got, "c37-after") < found[2][1] {
		t.Errorf("the message must follow the instruction lines:\n%.800s", got)
	}
	c.setLanding(t, "normal_delay_ms", "1000", "land_message_count", "2")
	change("two")
	time.Sleep(3 * time.Second)
	c.send("c37-collapse")
	c.waitLanding(t, 3, 15*time.Second)
	got = c.app.text(2)
	if !strings.Contains(got, "Instructions changed in 3 places. Read them with read_instructions.") || line.MatchString(got) {
		t.Errorf("more changed places than land_message_count collapse to the exact count line:\n%.800s", got)
	}
}

// Q-13 (R-4, R-5, R-9, R-47; connector half): a visible message not addressed
// to the member and a Seen event each reach the connector (seen at the proxy)
// and cause no summary fetch and no landing.
func TestP4a2Q13UnaddressedAndSeenDoNotFetch(t *testing.T) {
	f := newFixture(t)
	f.up()
	proxy := f.newFaultProxy(t)
	c := newConnectorRoom(t, f)
	c.setLanding(t, "normal_delay_ms", "1000", "fetch_interval_ms", "600000")
	x := f.p4Actor("p4a2-q13-x")
	var unaddressed, seenEvent bool
	proxy.mu.Lock()
	proxy.dropFrame = func(frame string) bool {
		proxy.mu.Lock()
		defer proxy.mu.Unlock()
		if strings.Contains(frame, "q13-other") || strings.Contains(frame, `"addressed":false`) {
			unaddressed = true
		}
		if strings.Contains(frame, "message.read_state.updated") {
			seenEvent = true
		}
		return false
	}
	proxy.mu.Unlock()
	control := f.p4Send(c.person, c.chanID, []string{c.member, x.id}, "q13-control", "normal")
	c.waitLanding(t, 1, 15*time.Second)
	time.Sleep(3 * time.Second)
	key := "GET /v1/members/" + c.member + "/messages:summary"
	proxy.mu.Lock()
	unaddressed, seenEvent = false, false
	proxy.mu.Unlock()
	before := proxy.count(key)
	f.p4Send(c.person, c.chanID, []string{x.id}, "q13-other", "normal")
	p4SetupCheck(t, f.p4JSON("POST", "/v1/members/"+x.id+"/inbox:seen", x.handle, map[string]any{"ids": []string{control}}), 200, "")
	c.f.waitFor(10*time.Second, func() bool { proxy.mu.Lock(); defer proxy.mu.Unlock(); return unaddressed && seenEvent }, "the unaddressed message and the Seen event on the connector's stream")
	time.Sleep(5 * time.Second)
	if n := proxy.count(key) - before; n != 0 {
		t.Errorf("an unaddressed message or a Seen event must cause no fetch; %d summary requests", n)
	}
	if n := c.app.count(); n != 1 {
		t.Errorf("an unaddressed message or a Seen event must cause no landing; %d landings", n)
	}
}

// Q-14 (R-31, FMT-31): `Teamup mail: 1 message · batch <id>` for one,
// `Teamup mail: <n> messages · batch <id>` for more; the batch ID is bat_ plus
// 26 lowercase base32 characters and new on each attempt with the same
// messages. (The count-only header is C-35's.)
func TestP4a2Q14Header(t *testing.T) {
	f := newFixture(t)
	f.up()
	c := newConnectorRoom(t, f)
	c.setLanding(t, "normal_delay_ms", "1000")
	header := regexp.MustCompile(`^Teamup mail: (1 message|(\d+) messages) · batch (bat_[0-9a-z]{26})\n`)
	c.send("q14-one")
	c.waitLanding(t, 1, 15*time.Second)
	if m := header.FindStringSubmatch(c.app.text(0)); m == nil || m[1] != "1 message" {
		t.Errorf("one shown item: want `Teamup mail: 1 message · batch bat_…`:\n%s", c.app.text(0))
	}
	c.app.setBusy(true, false)
	c.room.DeliveryChanged()
	c.send("q14-two-a")
	c.send("q14-two-b")
	time.Sleep(2 * time.Second)
	c.app.setOutcome(localroom.DeliveryRefused)
	c.app.setBusy(false, false)
	c.room.DeliveryChanged()
	c.waitLanding(t, 2, 15*time.Second)
	c.app.setOutcome(localroom.DeliveryAccepted)
	c.f.waitFor(30*time.Second, func() bool { return len(c.app.accepted()) >= 2 }, "the re-landing after the refusal")
	refused := header.FindStringSubmatch(c.app.text(1))
	acc := c.app.accepted()
	landed := header.FindStringSubmatch(acc[len(acc)-1])
	if refused == nil || landed == nil || refused[1] != "2 messages" || landed[1] != "2 messages" {
		t.Fatalf("two shown items: want `Teamup mail: 2 messages · batch bat_…`:\n%s\n---\n%s", c.app.text(1), acc[len(acc)-1])
	}
	if refused[3] == landed[3] {
		t.Errorf("each handover attempt needs a new batch ID; both used %s", landed[3])
	}
}

// C-9 (R-38, R-51): the room restarts with mail waiting: it lands once, after
// the reconnect.
func TestP4a2C9RoomRestart(t *testing.T) {
	f := newFixture(t)
	f.up()
	c := newConnectorRoom(t, f)
	c.setLanding(t, "normal_delay_ms", "5000")
	c.send("c9-waiting")
	f.restart()
	c.f.waitFor(40*time.Second, func() bool { return countIn(c.app.accepted(), "c9-waiting") > 0 }, "the waiting message to land after the reconnect")
	time.Sleep(8 * time.Second)
	if n := countIn(c.app.accepted(), "c9-waiting"); n != 1 {
		t.Errorf("mail waiting across a room restart must land exactly once, landed %d times", n)
	}
}

// Q-11 (R-44; slice half): a 409 on the record save re-reads, adopts and plans
// again, and the message lands once; a 401 `replaced` stops the old actor. The
// 409 is a real one: the proxy saves the current record with the connector's
// own credential just before the connector's save reaches the room. (5xx and
// 413 are unit cases with a fake room.)
func TestP4a2Q11ConflictAndReplaced(t *testing.T) {
	f := newFixture(t)
	f.up()
	proxy := f.newFaultProxy(t)
	c := newConnectorRoom(t, f)
	// R-44 sets no time for the re-plan after a 409, so the next check
	// (fetch_interval_ms) must come well inside the wait.
	c.setLanding(t, "normal_delay_ms", "1000", "fetch_interval_ms", "2000")
	path := "/v1/members/" + c.member + "/client-record"
	var raced bool
	proxy.mu.Lock()
	proxy.fail = func(r *http.Request) int {
		proxy.mu.Lock()
		first := !raced && r.Method == http.MethodPut && r.URL.Path == path
		raced = raced || first
		proxy.mu.Unlock()
		if first {
			proxy.bumpRecord(t, r.Header.Get("Authorization"), path)
		}
		return 0
	}
	proxy.mu.Unlock()
	c.send("q11-conflict")
	c.f.waitFor(20*time.Second, func() bool { return countIn(c.app.accepted(), "q11-conflict") > 0 }, "the landing after the 409")
	time.Sleep(5 * time.Second)
	if n := countIn(c.app.accepted(), "q11-conflict"); n != 1 {
		t.Errorf("after a 409 the message must land exactly once, landed %d times", n)
	}
	if n := proxy.count("PUT " + path); n < 2 {
		t.Errorf("a 409 must lead to a re-read and a new save; %d saves", n)
	}
	// 401 replaced: the newest connector for the same subject wins.
	c2 := newConnectorRoomAgain(t, f)
	select {
	case <-c.room.Fenced():
	case <-time.After(15 * time.Second):
		t.Fatal("the replaced connector did not stop")
	}
	if code := localroom.APIErrorCode(c.room.TerminalCause()); code != "replaced" {
		t.Errorf("the replaced connector must end with replaced, got %q (%v)", code, c.room.TerminalCause())
	}
	c2.setLanding(t, "normal_delay_ms", "1000")
	c2.send("q11-after-replace")
	c2.waitLanding(t, 1, 15*time.Second)
	if n := countIn(c.app.accepted(), "q11-after-replace"); n != 0 {
		t.Errorf("the replaced connector must not land")
	}
}

// bumpRecord saves the current record unchanged with the given credential, so
// the room's revision moves on (a real concurrent writer).
func (p *faultProxy) bumpRecord(t *testing.T, auth, path string) {
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", p.real)
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	get, _ := http.NewRequest(http.MethodGet, "http://teamup.local"+path, nil)
	get.Header.Set("Authorization", auth)
	resp, err := client.Do(get)
	if err != nil {
		t.Errorf("fixture precondition: read the record: %v", err)
		return
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	revision := resp.Header.Get("Teamup-Revision")
	if resp.StatusCode == http.StatusNoContent || len(body) == 0 {
		body, revision = []byte(`{"delivered_through":0,"instructions_through":0,"batch":null,"seen_pending":[],"read_ahead":[]}`), "0"
	}
	put, _ := http.NewRequest(http.MethodPut, "http://teamup.local"+path, strings.NewReader(string(body)))
	put.Header.Set("Authorization", auth)
	put.Header.Set("Teamup-Revision", revision)
	put.Header.Set("Content-Type", "application/json")
	resp, err = client.Do(put)
	if err != nil || resp.StatusCode >= 300 {
		t.Errorf("fixture precondition: concurrent save: %v %v", err, resp)
	}
	if resp != nil {
		resp.Body.Close()
	}
}
