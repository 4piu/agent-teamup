//go:build acceptance && p4a2seam

package followup

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

// SCALECONN slice cases (dev-notes implementation/2026-11-04-scaleconn-connector-
// bounds-contract-claude.md). The hand-over rules run against the product entry
// (*localroom.Room).StartDelivery with a tester-owned port and a real room.
// Times are the contract's, scaled down: the shape (2 hand-overs at the normal
// spacing, then one per low_delay_ms) is the oracle, not the minutes.

// scalePort is a delivery port whose outcomes and route the test controls.
type scalePort struct {
	mu       sync.Mutex
	route    string
	submits  []time.Time
	prompts  []connectorchat.Prompt
	lookupOK bool
	outcome  localroom.DeliveryOutcome
}

func newScalePort() *scalePort {
	return &scalePort{route: "route-1", outcome: localroom.DeliveryUncertain}
}
func (p *scalePort) ReplayMode() localroom.ReplayMode       { return localroom.ReplayNewID }
func (p *scalePort) Name() string                           { return "Scale stand-in" }
func (p *scalePort) Capacity() int64                        { return 1 << 20 }
func (p *scalePort) EncodedSize(q connectorchat.Prompt) int { return len(q.Text) }
func (p *scalePort) State() localroom.DeliveryAppState      { return localroom.DeliveryAppState{} }
func (p *scalePort) RouteID() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.route
}
func (p *scalePort) Submit(_ context.Context, q connectorchat.Prompt, _ bool) localroom.DeliveryResult {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.submits = append(p.submits, time.Now())
	p.prompts = append(p.prompts, q)
	return localroom.DeliveryResult{Outcome: p.outcome}
}
func (p *scalePort) Lookup(context.Context, connectorchat.LandingBatch) localroom.DeliveryResult {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.lookupOK {
		return localroom.DeliveryResult{Outcome: localroom.DeliveryAccepted}
	}
	return localroom.DeliveryResult{Outcome: localroom.DeliveryUncertain}
}
func (p *scalePort) setRoute(id string)  { p.mu.Lock(); p.route = id; p.mu.Unlock() }
func (p *scalePort) setLookupOK(ok bool) { p.mu.Lock(); p.lookupOK = ok; p.mu.Unlock() }
func (p *scalePort) times() []time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]time.Time(nil), p.submits...)
}
func (p *scalePort) count() int { p.mu.Lock(); defer p.mu.Unlock(); return len(p.submits) }

// scaleRoom attaches a connector (as newConnectorRoomAs does) with the given port.
func scaleRoom(t *testing.T, f *fixture, port *scalePort) (room *localroom.Room, member, person, channel string) {
	t.Helper()
	ctx := context.Background()
	subject := "123e4567-e89b-12d3-a456-4266141740a9"
	options := localroom.Options{
		ProjectRoot: f.project, Subject: subject,
		Profile: connectorchat.Profile{AdapterID: "teamup.fixture", AdapterVersion: "1", SubjectNamespace: "fixture", DisplayPrefix: "Scale", Description: "SCALECONN stand-in"},
	}
	joined, err := localroom.Enroll(ctx, options, "scaleconn-join-"+subject)
	if err != nil || joined.Outcome != localroom.JoinEnrolled {
		t.Fatalf("fixture precondition: the connector cannot join: %v (outcome %q)", err, joined.Outcome)
	}
	room, err = localroom.New(ctx, options)
	if err != nil {
		t.Fatalf("fixture precondition: the connector cannot attach: %v", err)
	}
	t.Cleanup(func() { _ = room.Close(ctx) })
	if err := room.StartDelivery(port); err != nil {
		t.Fatalf("fixture precondition: StartDelivery: %v", err)
	}
	return room, room.Attachment().MemberID, f.sender(), f.channelID(f.operator())
}

func (f *fixture) seenByMember(id, member string) bool {
	f.t.Helper()
	var shown struct {
		ReadState []struct {
			Member string  `json:"member_id"`
			Seen   *string `json:"seen_at"`
		} `json:"read_state"`
	}
	res := f.do(http.MethodGet, "/v1/messages/"+id, f.operator(), nil)
	if res.Status != http.StatusOK {
		return false
	}
	res.decode(f.t, &shown)
	for _, rs := range shown.ReadState {
		if rs.Member == member && rs.Seen != nil {
			return true
		}
	}
	return false
}

// A-9 (R-6, R-8): a port that always answers uncertain. Scaled: fetch_interval_ms
// 1 000, low_delay_ms 6 000. First route: 2 Submits at the normal spacing, then
// one per low_delay_ms, never closer; the diagnostic once. After the route
// changes, the next 2 Submits are at the normal spacing again.
func TestScaleconnA9ReplayBound(t *testing.T) {
	f := newFixture(t)
	f.up()
	port := newScalePort()
	room, member, person, channel := scaleRoom(t, f, port)
	f.writeCfg("settings.json", settingsJSON("normal_delay_ms", "1000", "fetch_interval_ms", "1000", "low_delay_ms", "6000"))
	if out, code := f.reload(); code != 0 {
		t.Fatalf("fixture precondition: reload: %d\n%s", code, out)
	}
	f.post(person, channel, member, "scaleconn-a9", nil)
	f.waitFor(20*time.Second, func() bool { return port.count() >= 2 }, "two hand-overs")
	// observe 20 s more on the first route
	time.Sleep(20 * time.Second)
	times := port.times()
	first := times[:len(times)]
	if gap := first[1].Sub(first[0]); gap < 960*time.Millisecond || gap >= 5*time.Second {
		t.Errorf("SCALECONN_PRODUCT_FAILURE: the replay is at the normal spacing (fetch_interval_ms 1 s): gap %s", gap)
	}
	for i := 2; i < len(first); i++ {
		if gap := first[i].Sub(first[i-1]); gap < 5960*time.Millisecond {
			t.Errorf("SCALECONN_PRODUCT_FAILURE: hand-over %d came %s after the previous one, want at least low_delay_ms (6 s)", i+1, gap)
		}
	}
	if n := len(first); n > 2+20/6+1 {
		t.Errorf("SCALECONN_PRODUCT_FAILURE: %d hand-overs in ~22 s on one route, want 2 at the normal spacing then one per 6 s (at most %d)", n, 2+20/6+1)
	}
	pattern := regexp.MustCompile(`Scale stand-in hasn't confirmed the last mail\. Teamup offers it again every 1 minutes until Scale stand-in takes it\.`)
	hits := 0
	for _, line := range append(room.RecentProblems(), room.DeliveryDiagnostics()...) {
		if pattern.MatchString(line) {
			hits++
		}
	}
	if hits == 0 {
		t.Errorf("SCALECONN_PRODUCT_FAILURE: no `hasn't confirmed the last mail` diagnostic after the second uncertain hand-over; have %v", room.RecentProblems())
	}
	// the route changes: the next two hand-overs are at the normal spacing
	before := port.count()
	port.setRoute("route-2")
	f.waitFor(15*time.Second, func() bool { return port.count() >= before+2 }, "SCALECONN_PRODUCT_FAILURE: two hand-overs on the new route within 15 s")
	after := port.times()
	if gap := after[before+1].Sub(after[before]); gap >= 5*time.Second || gap < 960*time.Millisecond {
		t.Errorf("SCALECONN_PRODUCT_FAILURE: on the new route the two hand-overs are at the normal spacing, gap %s", gap)
	}
	_ = fmt.Sprint
	_ = strings.TrimSpace
}

// A-11 (R-6): the route (a managed link, say) is re-established during an
// uncertain hand-over. The batch goes to Lookup on the new route at the next
// normal check (Alice's ruling: within fetch_interval_ms + 2 s), and lands once.
func TestScaleconnA11RouteChangeLooksUp(t *testing.T) {
	f := newFixture(t)
	f.up()
	port := newScalePort()
	_, member, person, channel := scaleRoom(t, f, port)
	f.writeCfg("settings.json", settingsJSON("normal_delay_ms", "1000", "fetch_interval_ms", "30000", "low_delay_ms", "600000"))
	if out, code := f.reload(); code != 0 {
		t.Fatalf("fixture precondition: reload: %d\n%s", code, out)
	}
	m := f.post(person, channel, member, "scaleconn-a11", nil)
	f.waitFor(20*time.Second, func() bool { return port.count() >= 1 }, "the first hand-over (uncertain)")
	port.setLookupOK(true)
	port.setRoute("route-2") // the link closed and reconnected
	f.waitFor(32*time.Second, func() bool { return f.seenByMember(m.ID, member) },
		"SCALECONN_PRODUCT_FAILURE: the batch goes to Lookup on the new route within fetch_interval_ms + 2 s (32 s) and is accepted")
	time.Sleep(3 * time.Second)
	if n := port.count(); n != 1 {
		t.Errorf("SCALECONN_PRODUCT_FAILURE: the batch was handed over %d times, want once (Lookup accepted it on the new route)", n)
	}
}
