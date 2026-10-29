//go:build acceptance && p4a2seam

package followup

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

// P4a-2 connector slice cases (P4a2-case-list.md; rule IDs from dev-notes
// 71cb5760). They drive the product entry (*localroom.Room).StartDelivery with
// a tester-owned stand-in app against a real room. Build tag p4a2seam keeps
// them out of builds that predate the delivery seam (checkpoint 8d71b2f6).

// standIn is the tester's delivery port: it records every submitted prompt and
// answers as configured. It never uses the old wake seam.
type standIn struct {
	mu       sync.Mutex
	prompts  []connectorchat.Prompt
	urgent   []bool
	state    localroom.DeliveryAppState
	capacity int64
	outcome  localroom.DeliveryOutcome
}

func newStandIn() *standIn {
	return &standIn{capacity: 1 << 20, outcome: localroom.DeliveryAccepted}
}
func (s *standIn) Name() string                           { return "p4a2-stand-in" }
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
	ctx := context.Background()
	room, err := localroom.New(ctx, localroom.Options{
		ProjectRoot: f.project, Subject: "123e4567-e89b-12d3-a456-426614174099",
		Profile: connectorchat.Profile{AdapterID: "teamup.fixture", AdapterVersion: "1", SubjectNamespace: "fixture", DisplayPrefix: "P4a2", Description: "P4a-2 stand-in"},
	})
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
	for _, m := range f.members(c.person) {
		if m.Kind == "agent" {
			c.member = m.ID
		}
	}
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
