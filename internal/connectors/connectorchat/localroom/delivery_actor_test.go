package localroom

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/messagewire"
	"github.com/4piu/agent-teamup/internal/settings"
)

// actorBackend is a unit fake, not a room/acceptance fixture. It models only
// the existing wire operations and validates effects against an independent
// addressed-message/Seen reference ledger.
type actorBackend struct {
	schema                     *jsonschema.Schema
	saves                      int
	mu                         sync.Mutex
	body                       []byte
	revision                   int64
	messages                   []connectorchat.Message
	covered                    map[string]int
	allowedSeen                map[string]bool
	seenSent                   []string
	bad                        string
	seenStatus, saveStatus     int
	summaryReads, messageReads int
	// withoutUsage serves a summary lacking its usage list (UL-8).
	withoutUsage bool
}

func (b *actorBackend) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case strings.HasSuffix(r.URL.Path, "/agent-status"):
		w.WriteHeader(204)
	case strings.HasSuffix(r.URL.Path, "/client-record"):
		w.Header().Set("Teamup-Revision", strconv.FormatInt(b.revision, 10))
		if r.Method == "GET" {
			if b.revision == 0 {
				w.WriteHeader(204)
			} else {
				_, _ = w.Write(b.body)
			}
			return
		}
		b.saves++
		if b.saveStatus != 0 {
			w.WriteHeader(b.saveStatus)
			_, _ = fmt.Fprint(w, `{"error":{"code":"temporary","message":"retry"}}`)
			return
		}
		if r.Header.Get("Teamup-Revision") != strconv.FormatInt(b.revision, 10) {
			w.WriteHeader(409)
			_, _ = fmt.Fprint(w, `{"error":{"code":"revision_conflict"}}`)
			return
		}
		var record connectorchat.DeliveryRecord
		if err := json.NewDecoder(r.Body).Decode(&record); err != nil {
			b.bad = err.Error()
			w.WriteHeader(400)
			return
		}
		body, err := connectorchat.EncodeDeliveryRecord(record)
		if err != nil {
			b.bad = err.Error()
			w.WriteHeader(400)
			return
		}
		var value any
		if err := json.Unmarshal(body, &value); err != nil {
			b.bad = err.Error()
		}
		if err := b.schema.Validate(value); err != nil {
			b.bad = err.Error()
		}
		old := connectorchat.EmptyDeliveryRecord()
		if b.revision > 0 {
			old, _ = connectorchat.DecodeDeliveryRecord(b.body)
		}
		if record.DeliveredThrough < old.DeliveredThrough {
			b.bad = "delivered_through decreased"
		}
		for _, m := range b.messages {
			if m.AcceptedSequence > old.DeliveredThrough && m.AcceptedSequence <= record.DeliveredThrough {
				b.covered[m.ID]++
			}
		}
		b.body = body
		b.revision++
		w.Header().Set("Teamup-Revision", strconv.FormatInt(b.revision, 10))
		w.WriteHeader(204)
	case strings.HasSuffix(r.URL.Path, "/messages:summary"):
		b.summaryReads++
		after, _ := strconv.ParseInt(r.URL.Query().Get("after_sequence"), 10, 64)
		s := connectorchat.LandingSummary{ThroughSequence: after, Usage: []connectorchat.UsageEntry{}}
		for _, m := range b.messages {
			if m.AcceptedSequence <= after {
				continue
			}
			s.Count++
			s.ThroughSequence = m.AcceptedSequence
			p := &s.Normal
			if m.Priority == "urgent" {
				p = &s.Urgent
			}
			if m.Priority == "low" {
				p = &s.Low
			}
			p.Count++
			if p.OldestSentAt == nil {
				at := m.CreatedAt
				p.OldestSentAt = &at
			}
		}
		if b.withoutUsage {
			body, _ := json.Marshal(s)
			var fields map[string]json.RawMessage
			_ = json.Unmarshal(body, &fields)
			delete(fields, "usage")
			_ = json.NewEncoder(w).Encode(fields)
			return
		}
		_ = json.NewEncoder(w).Encode(s)
	case strings.HasSuffix(r.URL.Path, "/messages"):
		b.messageReads++
		after, _ := strconv.ParseInt(r.URL.Query().Get("after_sequence"), 10, 64)
		before, _ := strconv.ParseInt(r.URL.Query().Get("before_sequence"), 10, 64)
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		var messages []connectorchat.Message
		for i := len(b.messages) - 1; i >= 0 && len(messages) < limit; i-- {
			m := b.messages[i]
			if m.AcceptedSequence > after && m.AcceptedSequence < before {
				messages = append(messages, m)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"messages": messages, "has_more": false})
	case strings.Contains(r.URL.Path, "/inbox:seen"):
		if b.seenStatus != 0 {
			w.WriteHeader(b.seenStatus)
			_, _ = fmt.Fprint(w, `{"error":{"code":"temporary","message":"retry"}}`)
			return
		}
		var body struct {
			IDs []string `json:"ids"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if len(body.IDs) == 0 {
			b.bad = "empty Seen unit request"
		}
		b.seenSent = append(b.seenSent, body.IDs...)
		for _, id := range body.IDs {
			if !b.allowedSeen[id] {
				b.bad = "Seen for an item not shown/read whole: " + id
			}
		}
		_, _ = fmt.Fprint(w, `{}`)
	case strings.HasPrefix(r.URL.Path, "/v1/messages/"):
		b.messageReads++
		id := strings.TrimPrefix(r.URL.Path, "/v1/messages/")
		for _, m := range b.messages {
			if m.ID == id {
				_ = json.NewEncoder(w).Encode(m)
				return
			}
		}
		w.WriteHeader(404)
	default:
		b.bad = "unexpected unit request: " + r.URL.String()
		w.WriteHeader(404)
	}
}

type actorPort struct {
	mu          sync.Mutex
	backend     *actorBackend
	room        *Room
	state       DeliveryAppState
	outcome     DeliveryOutcome
	err         error
	known       bool
	submissions int
	prompts     []connectorchat.Prompt
	capacity    int64
	route       string
	// onSubmit runs inside Submit, to model a native call that takes time.
	onSubmit       func()
	reportNativeID bool
}

func (p *actorPort) RouteID() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.route
}
func (p *actorPort) Name() string { return "unit-app" }
func (p *actorPort) Capacity() int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.capacity != 0 {
		return p.capacity
	}
	return 49152
}
func (p *actorPort) EncodedSize(prompt connectorchat.Prompt) int {
	b, _ := json.Marshal(map[string]string{"input": prompt.Text, "id": prompt.BatchID})
	return len(b)
}
func (p *actorPort) ResumeBusy() bool        { return p.State().Busy }
func (p *actorPort) State() DeliveryAppState { p.mu.Lock(); defer p.mu.Unlock(); return p.state }
func (p *actorPort) Submit(_ context.Context, prompt connectorchat.Prompt, urgent bool) DeliveryResult {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.backend.mu.Lock()
	defer p.backend.mu.Unlock()
	if connectorchat.MailPaused(p.room) {
		p.backend.bad = "native admission while paused"
	}
	if p.state.Busy && (!urgent || !p.state.CanSteer) {
		p.backend.bad = "native admission during an unsupported busy turn"
	}
	r, err := connectorchat.DecodeDeliveryRecord(p.backend.body)
	if err != nil || r.Batch == nil || r.Batch.ID != prompt.BatchID {
		p.backend.bad = "native submission before in-flight save"
	}
	if r.Batch != nil && p.outcome != DeliveryRefused {
		for _, id := range r.Batch.Shown {
			p.backend.allowedSeen[id] = true
		}
	}
	p.submissions++
	p.prompts = append(p.prompts, prompt)
	if p.onSubmit != nil {
		p.onSubmit()
	}
	outcome := DeliveryResult{Outcome: p.outcome, Err: p.err}
	if p.reportNativeID && p.outcome == DeliveryAccepted {
		outcome.NativeID = p.NativeIntakeID(prompt.BatchID)
	}
	return outcome
}
func (*actorPort) NativeIntakeID(batchID string) string { return "msg_" + batchID[4:] }

func (p *actorPort) Lookup(context.Context, connectorchat.LandingBatch) DeliveryResult {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.known {
		return DeliveryResult{Outcome: DeliveryAccepted}
	}
	return DeliveryResult{Outcome: DeliveryUncertain}
}

type actorFixture struct {
	t       *testing.T
	backend *actorBackend
	room    *Room
	actor   *deliveryActor
	port    *actorPort
	now     time.Time
	logs    []string
	// clockMu guards now where a port callback on the Submit goroutine moves it.
	clockMu sync.Mutex
}

func (f *actorFixture) clock() time.Time {
	f.clockMu.Lock()
	defer f.clockMu.Unlock()
	return f.now
}

func (f *actorFixture) advance(d time.Duration) time.Time {
	f.clockMu.Lock()
	defer f.clockMu.Unlock()
	f.now = f.now.Add(d)
	return f.now
}

var actorRecordSchema = sync.OnceValues(func() (*jsonschema.Schema, error) {
	schemaBytes, err := os.ReadFile("../testdata/delivery_record.schema.json")
	if err != nil {
		return nil, err
	}
	var schemaDoc any
	if err := json.Unmarshal(schemaBytes, &schemaDoc); err != nil {
		return nil, err
	}
	compiler := jsonschema.NewCompiler()
	if err := compiler.AddResource("urn:delivery-model", schemaDoc); err != nil {
		return nil, err
	}
	schema, err := compiler.Compile("urn:delivery-model")
	if err != nil {
		return nil, err
	}
	return schema, nil
})

func newActorFixture(t *testing.T) *actorFixture {
	t.Helper()
	f := &actorFixture{t: t, now: time.Date(2026, 10, 29, 0, 0, 0, 0, time.UTC)}
	schema, err := actorRecordSchema()
	if err != nil {
		t.Fatal(err)
	}
	f.backend = &actorBackend{schema: schema, covered: map[string]int{}, allowedSeen: map[string]bool{}}
	server := httptest.NewServer(f.backend)
	client := server.Client()
	client.Transport = &recordTestTransport{base: client.Transport, origin: server.URL}
	cfg := settings.Defaults()
	cfg.FetchIntervalMS = 1000
	cfg.NormalDelayMS = 1000
	cfg.LowDelayMS = 2000
	snapshot, err := settings.NewSnapshot(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	f.room = &Room{ctx: ctx, cancel: cancel, connectionState: connectionConnected, connected: true, fenced: make(chan struct{}), options: Options{RequestTimeout: time.Second}, session: session{client: client, handle: "unit", generation: 1, settings: snapshot}, attachment: connectorchat.Attachment{MemberID: "own"}, contextSnapshot: connectorchat.ContextSnapshot{Members: []connectorchat.Member{{ID: "own", Kind: "agent", Membership: "active"}}}}
	f.port = &actorPort{backend: f.backend, room: f.room, outcome: DeliveryAccepted}
	f.newActor()
	t.Cleanup(func() {
		cancel()
		if f.actor.nativeCancel != nil {
			f.actor.nativeCancel()
		}
		f.actor.workers.Wait()
		server.Close()
	})
	return f
}
func (f *actorFixture) newActor() {
	f.actor = &deliveryActor{room: f.room, port: f.port, events: make(chan deliveryEvent, 1), record: connectorchat.EmptyDeliveryRecord(), now: f.clock, log: func(s string) { f.logs = append(f.logs, s) }}
}
func (f *actorFixture) add(priority string, n int) {
	f.backend.mu.Lock()
	seq := len(f.backend.messages) + 1
	f.backend.messages = append(f.backend.messages, connectorchat.Message{ID: actorTestID(seq), AcceptedSequence: int64(seq), SenderMemberID: "other", CreatedAt: f.now.Format(time.RFC3339Nano), Priority: priority, Content: messagewire.Content{Text: strings.Repeat("x", n)}})
	f.backend.mu.Unlock()
	f.actor.handle(f.room.ctx, deliveryEvent{kind: "hint"})
}
func (f *actorFixture) pump() {
	f.t.Helper()
	f.actor.step(f.room.ctx, f.clock())
	for turns := 0; f.actor.nativeActive; turns++ {
		if turns > 20 {
			f.t.Fatal("unbounded immediate native retry")
		}
		select {
		case e := <-f.actor.events:
			f.actor.handle(f.room.ctx, e)
			// Checkpoint the fake's immediate uncertain result so the test can
			// change its next outcome. Real ports wait 30–60 s before uncertainty;
			// pumping an always-uncertain fake to quiescence cannot terminate.
			if e.kind == "native" && e.result.Outcome == DeliveryUncertain {
				break
			}
			f.actor.step(f.room.ctx, f.clock())
		case <-time.After(time.Second):
			f.t.Fatal("native unit completion missing")
		}
	}
	f.backend.mu.Lock()
	bad := f.backend.bad
	f.backend.mu.Unlock()
	if bad != "" {
		f.t.Fatal(bad)
	}
	if f.actor.loaded {
		if _, err := connectorchat.EncodeDeliveryRecord(f.actor.record); err != nil {
			f.t.Fatal(err)
		}
	}
}
func (f *actorFixture) pause(value bool) {
	f.room.mu.Lock()
	f.room.contextSnapshot.Members[0].MailPaused = value
	f.room.mu.Unlock()
	f.actor.handle(f.room.ctx, deliveryEvent{kind: "state"})
}

func TestDeliveryActorRefusalWaitsForAnotherEvaluation(t *testing.T) {
	f := newActorFixture(t)
	f.port.outcome = DeliveryRefused
	f.add("urgent", 40)
	f.pump()
	if f.port.submissions != 1 {
		t.Fatalf("refusal caused %d immediate submissions", f.port.submissions)
	}
	f.port.outcome = DeliveryAccepted
	f.now = f.now.Add(time.Second)
	f.pump()
	if f.actor.record.DeliveredThrough != 1 {
		t.Fatal(f.actor.record)
	}
}

// M-1, M-2: paused mail reads nothing, however many messages arrive, and
// resuming makes exactly one summary read before the landing proceeds.
func TestDeliveryActorPausedMailReadsNothingAndResumeReadsOnce(t *testing.T) {
	f := newActorFixture(t)
	f.add("normal", 40)
	f.pump()
	f.pause(true)
	f.backend.mu.Lock()
	summaries, messages := f.backend.summaryReads, f.backend.messageReads
	f.backend.mu.Unlock()
	for i := 0; i < 100; i++ {
		f.add("normal", 40)
		f.advance(time.Second)
		f.pump()
	}
	f.backend.mu.Lock()
	gotSummaries, gotMessages := f.backend.summaryReads, f.backend.messageReads
	f.backend.mu.Unlock()
	if gotSummaries != summaries || gotMessages != messages {
		t.Fatalf("paused reads: summary %d->%d, message %d->%d", summaries, gotSummaries, messages, gotMessages)
	}
	f.pause(false)
	f.actor.step(f.room.ctx, f.clock())
	f.backend.mu.Lock()
	resumed := f.backend.summaryReads - gotSummaries
	f.backend.mu.Unlock()
	if resumed != 1 {
		t.Fatalf("summary reads on resume = %d, want 1", resumed)
	}
	f.pump()
	if f.actor.record.DeliveredThrough != 101 {
		t.Fatalf("after resume everything due lands once: %+v", f.actor.record)
	}
}

func TestDeliveryActorRestartReplayHonorsPause(t *testing.T) {
	f := newActorFixture(t)
	f.port.outcome = DeliveryUncertain
	f.add("urgent", 40)
	f.pump()
	f.pause(true)
	f.newActor()
	f.pump()
	if f.port.submissions != 1 {
		t.Fatal("replayed into paused app")
	}
	f.pause(false)
	f.port.outcome = DeliveryAccepted
	f.now = f.now.Add(time.Second)
	f.pump()
	if f.actor.record.DeliveredThrough != 1 {
		t.Fatal(f.actor.record)
	}
}

func TestDeliveryActorRandomSequencesMatchReferenceCoverage(t *testing.T) {
	f := newActorFixture(t)
	rng := rand.New(rand.NewSource(740321))
	for i := 0; i < 180; i++ {
		switch rng.Intn(11) {
		case 0, 1:
			f.add([]string{"normal", "low", "urgent"}[rng.Intn(3)], 40+rng.Intn(1400))
		case 2:
			f.now = f.now.Add(time.Second)
		case 3:
			f.backend.mu.Lock()
			if n := len(f.backend.messages); n > 0 {
				m := f.backend.messages[rng.Intn(n)]
				f.backend.allowedSeen[m.ID] = true
				f.backend.mu.Unlock()
				f.actor.handle(f.room.ctx, deliveryEvent{kind: "read", items: []connectorchat.ReadAheadItem{{ID: m.ID, Sequence: m.AcceptedSequence, Urgent: m.Priority == "urgent"}}})
			} else {
				f.backend.mu.Unlock()
			}
		case 4:
			cfg := f.room.deliverySettings()
			cfg.LandMessageCount = int64(rng.Intn(11))
			snapshot, _ := settings.NewSnapshot(cfg)
			f.room.mu.Lock()
			f.room.session.settings = snapshot
			f.room.mu.Unlock()
			f.actor.handle(f.room.ctx, deliveryEvent{kind: "state"})
		case 5:
			f.port.mu.Lock()
			f.port.state = DeliveryAppState{Busy: rng.Intn(2) == 0, CanSteer: rng.Intn(2) == 0}
			f.port.mu.Unlock()
			f.actor.handle(f.room.ctx, deliveryEvent{kind: "state"})
		case 6:
			f.pause(rng.Intn(2) == 0)
		case 7:
			f.actor.handle(f.room.ctx, deliveryEvent{kind: "reset"})
		case 9:
			f.port.mu.Lock()
			f.port.outcome = []DeliveryOutcome{DeliveryAccepted, DeliveryRefused, DeliveryUncertain}[rng.Intn(3)]
			f.port.known = rng.Intn(2) == 0
			f.port.mu.Unlock()
		case 10:
			f.backend.mu.Lock()
			if rng.Intn(2) == 0 {
				f.backend.saveStatus = 503
			} else {
				f.backend.saveStatus = 0
			}
			f.backend.mu.Unlock()
		case 8:
			f.backend.mu.Lock()
			if rng.Intn(2) == 0 {
				f.backend.seenStatus = 503
			} else {
				f.backend.seenStatus = 0
			}
			f.backend.mu.Unlock()
		}
		f.pump()
		if i%29 == 0 && f.actor.pending == nil {
			f.actor.workers.Wait()
			f.newActor()
			f.pump()
		}
	}
	f.pause(false)
	f.port.mu.Lock()
	f.port.state = DeliveryAppState{}
	f.port.outcome = DeliveryAccepted
	f.port.known = true
	f.port.mu.Unlock()
	f.backend.mu.Lock()
	f.backend.seenStatus = 0
	f.backend.saveStatus = 0
	f.backend.mu.Unlock()
	for i := 0; i < 8; i++ {
		f.now = f.now.Add(3 * time.Second)
		f.pump()
	}
	f.backend.mu.Lock()
	defer f.backend.mu.Unlock()
	ids := []string{}
	for _, m := range f.backend.messages {
		if f.backend.covered[m.ID] != 1 {
			ids = append(ids, fmt.Sprintf("%s=%d", m.ID, f.backend.covered[m.ID]))
		}
	}
	sort.Strings(ids)
	if len(ids) > 0 {
		t.Fatalf("reference model coverage: %v", ids)
	}
}

func TestDeliveryNotificationsNeverBlockReattachWhileActorIsInHTTP(t *testing.T) {
	f := newActorFixture(t)
	f.room.mu.Lock()
	f.room.delivery = f.actor
	f.room.mu.Unlock()
	f.actor.events <- deliveryEvent{kind: "state"}
	done := make(chan struct{})
	go func() { f.room.notifyDelivery("connect"); close(done) }()
	select {
	case <-done:
	case <-time.After(100 * time.Millisecond):
		// Release the original implementation before reporting its failure.
		<-f.actor.events
		<-done
		t.Fatal("reattach callback blocked behind actor event/HTTP work")
	}
}

// A failed save retains complete-read metadata and never retries on unrelated
// state notifications before the existing fetch tick. Reattach adopts durable
// authority while preserving that unconfirmed read, without an outbound queue.
func TestDeliveryActorFailedWholeReadSaveSurvivesSessionChange(t *testing.T) {
	f := newActorFixture(t)
	f.pause(true)
	f.add("normal", 40)
	f.pump()
	f.backend.mu.Lock()
	f.backend.saveStatus = 503
	m := f.backend.messages[0]
	f.backend.allowedSeen[m.ID] = true
	f.backend.mu.Unlock()
	f.actor.handle(f.room.ctx, deliveryEvent{kind: "read", items: []connectorchat.ReadAheadItem{{ID: m.ID, Sequence: m.AcceptedSequence}}})
	f.backend.mu.Lock()
	saves := f.backend.saves
	f.backend.mu.Unlock()
	for i := 0; i < 3; i++ {
		f.actor.handle(f.room.ctx, deliveryEvent{kind: "state"})
		f.pump()
	}
	f.backend.mu.Lock()
	after := f.backend.saves
	f.backend.mu.Unlock()
	if saves != after {
		t.Fatalf("save retried before fetch tick: %d -> %d", saves, after)
	}
	f.room.mu.Lock()
	f.room.session.generation++
	f.room.mu.Unlock()
	f.backend.mu.Lock()
	f.backend.saveStatus = 0
	f.backend.mu.Unlock()
	// Paused mail reads nothing (M-1); the all-read advance runs on resume.
	f.pause(false)
	f.pump()
	if len(f.actor.record.SeenPending) != 0 || f.actor.record.DeliveredThrough != 1 {
		t.Fatalf("read lost across session adoption: %+v", f.actor.record)
	}
}

func TestDeliveryActorLateAcceptancePreservesRacingWholeRead(t *testing.T) {
	for _, readFirst := range []bool{true, false} {
		t.Run(fmt.Sprint(readFirst), func(t *testing.T) {
			f := newActorFixture(t)
			f.port.outcome = DeliveryUncertain
			f.add("urgent", 40)
			f.add("normal", 1200)
			f.pump()
			batch := *f.actor.record.Batch
			f.backend.mu.Lock()
			m := f.backend.messages[1]
			f.backend.allowedSeen[m.ID] = true
			f.backend.saveStatus = 503
			f.backend.mu.Unlock()
			read := deliveryEvent{kind: "read", items: []connectorchat.ReadAheadItem{{ID: m.ID, Sequence: m.AcceptedSequence}}}
			accepted := deliveryEvent{kind: "native", id: batch.ID, generation: f.actor.generation, result: DeliveryResult{Outcome: DeliveryAccepted}}
			if readFirst {
				f.actor.handle(f.room.ctx, read)
				f.actor.handle(f.room.ctx, accepted)
			} else {
				f.actor.handle(f.room.ctx, accepted)
				f.actor.handle(f.room.ctx, read)
			}
			f.backend.mu.Lock()
			f.backend.saveStatus = 0
			f.backend.mu.Unlock()
			f.now = f.now.Add(time.Second)
			f.pump()
			if f.actor.record.DeliveredThrough != 2 || f.actor.record.Batch != nil || len(f.actor.record.SeenPending) != 0 || len(f.actor.record.ReadAhead) != 0 {
				t.Fatalf("racing completion lost: %+v", f.actor.record)
			}
		})
	}
}

func TestDeliveryActorNeverSubmitsBeforeJoinIncludingReplay(t *testing.T) {
	f := newActorFixture(t)
	f.room.mu.Lock()
	f.room.contextSnapshot.Members[0].Membership = "pending"
	f.room.mu.Unlock()
	f.add("urgent", 40)
	f.pump()
	if f.port.submissions != 0 {
		t.Fatal("submitted before join")
	}
	f.room.mu.Lock()
	f.room.contextSnapshot.Members[0].Membership = "active"
	f.room.mu.Unlock()
	f.port.outcome = DeliveryUncertain
	f.pump()
	if f.port.submissions != 1 {
		t.Fatal("joined path did not submit")
	}
	f.room.mu.Lock()
	f.room.contextSnapshot.Members[0].Membership = "pending"
	f.room.mu.Unlock()
	f.newActor()
	f.pump()
	if f.port.submissions != 1 {
		t.Fatal("restart replay submitted before join")
	}
}

func TestDeliveryActorSeenLossEpisodeIsBoundedPersistentAndNeverGates(t *testing.T) {
	f := newActorFixture(t)
	cfg := f.room.deliverySettings()
	cfg.LandMessageCount = 100
	snapshot, err := settings.NewSnapshot(cfg)
	if err != nil {
		t.Fatal(err)
	}
	f.room.mu.Lock()
	f.room.session.settings = snapshot
	f.room.mu.Unlock()
	f.backend.mu.Lock()
	f.backend.seenStatus = 503
	f.backend.mu.Unlock()
	for i := 0; i < 100; i++ {
		f.add("urgent", 40)
	}
	f.pump()
	for i := 0; i < 100; i++ {
		f.add("urgent", 40)
	}
	f.pump()
	if f.port.submissions != 2 || len(f.actor.record.SeenPending) != 100 || f.actor.record.SeenDropped != 100 || len(f.logs) != 1 {
		t.Fatalf("loss gated or unbounded: submissions=%d record=%+v logs=%v", f.port.submissions, f.actor.record, f.logs)
	}
	first := f.actor.record.SeenPending[0]
	f.backend.mu.Lock()
	old := f.backend.messages[0]
	f.backend.allowedSeen[old.ID] = true
	f.backend.mu.Unlock()
	f.actor.handle(f.room.ctx, deliveryEvent{kind: "read", items: []connectorchat.ReadAheadItem{{ID: old.ID, Sequence: old.AcceptedSequence}}})
	if f.actor.record.SeenPending[0] == first || f.actor.record.SeenDropped != 101 || len(f.logs) != 1 {
		t.Fatalf("episode did not accumulate: %+v %v", f.actor.record, f.logs)
	}
	f.newActor()
	f.pump()
	lines := strings.Join(f.room.DeliveryDiagnostics(), "\n")
	if !strings.Contains(lines, "for 101 messages:") {
		t.Fatal("warning not restored", lines)
	}
	cfg.LandMessageCount = 0
	snapshot, err = settings.NewSnapshot(cfg)
	if err != nil {
		t.Fatal(err)
	}
	f.room.mu.Lock()
	f.room.session.settings = snapshot
	f.room.mu.Unlock()
	f.pump()
	if len(f.actor.record.SeenPending) != 100 {
		t.Fatal("setting decrease trimmed pending Seen")
	}
	f.backend.mu.Lock()
	f.backend.seenStatus = 0
	f.backend.mu.Unlock()
	f.now = f.now.Add(time.Second)
	f.pump()
	if f.actor.record.SeenDropped != 0 || len(f.actor.record.SeenPending) != 0 || strings.Contains(strings.Join(f.room.DeliveryDiagnostics(), "\n"), "Seen could not") || len(f.logs) != 1 {
		t.Fatalf("Seen recovery did not clear episode: %+v %v", f.actor.record, f.logs)
	}
}

// LANDWHOLE L-1, L-3: a message far over the old 4 KiB cut lands whole, and
// every shown message goes to Seen when its landing is accepted.
func TestDeliveryActorLandsALargeMessageWholeAndMarksItSeen(t *testing.T) {
	f := newActorFixture(t)
	f.port.outcome = DeliveryAccepted
	f.add("urgent", 20000)
	f.pump()
	if f.port.submissions != 1 {
		t.Fatalf("submissions = %d", f.port.submissions)
	}
	prompt := f.port.prompts[0].Text
	if !strings.Contains(prompt, strings.Repeat("x", 20000)) || strings.Contains(prompt, "Read the rest") {
		t.Fatalf("the 20 000-byte body was not landed whole (%d bytes of prompt)", len(prompt))
	}
	if f.actor.record.DeliveredThrough != 1 || f.actor.record.Batch != nil {
		t.Fatalf("record = %+v", f.actor.record)
	}
	f.backend.mu.Lock()
	sent := append([]string(nil), f.backend.seenSent...)
	f.backend.mu.Unlock()
	if len(sent) != 1 || sent[0] != actorTestID(1) || len(f.actor.record.SeenPending) != 0 {
		t.Fatalf("Seen went out for %v (pending %v), want the shown message", sent, f.actor.record.SeenPending)
	}
}

// UL-8: a summary without its usage list is refused, not read as empty.
func TestDeliverySummaryWithoutUsageIsRefused(t *testing.T) {
	f := newActorFixture(t)
	if _, _, err := f.room.deliverySummary(f.room.ctx, 0, 0); err != nil {
		t.Fatalf("a summary with an empty usage list: %v", err)
	}
	f.backend.mu.Lock()
	f.backend.withoutUsage = true
	f.backend.mu.Unlock()
	if _, _, err := f.room.deliverySummary(f.room.ctx, 0, 0); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Fatalf("a summary without usage: %v", err)
	}
}
