package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/discord-bridge/internal/config"
	"github.com/4piu/agent-teamup/plugins/discord-bridge/internal/discord"
	"github.com/4piu/agent-teamup/plugins/discord-bridge/internal/store"
	"github.com/4piu/agent-teamup/plugins/discord-bridge/internal/teamup"
)

const (
	testProject = "prj_00000000000000000000000000"
	testHuman   = "mem_00000000000000000000000000"
	testAgent   = "mem_11111111111111111111111111"
	testChannel = "chn_00000000000000000000000000"
	testMessage = "msg_00000000000000000000000000"
)

type streamPlan struct {
	events  []teamup.Event
	err     error
	block   bool
	release <-chan struct{}
}

type fakeCore struct {
	mu sync.Mutex

	snapshot      teamup.Snapshot
	messages      []teamup.Message
	deliveries    map[string]teamup.DeliveryPage
	plans         []streamPlan
	streamCalls   []int64
	health        []bool
	healthSeen    chan bool
	sendErrors    []error
	sendBodies    [][]byte
	sendKeys      []string
	snapshotCalls int
	snapshotGate  <-chan struct{}
}

func (fake *fakeCore) PublishHealth(_ context.Context, ready bool) error {
	fake.mu.Lock()
	fake.health = append(fake.health, ready)
	fake.mu.Unlock()
	if fake.healthSeen != nil {
		select {
		case fake.healthSeen <- ready:
		default:
		}
	}
	return nil
}

func (fake *fakeCore) GetSnapshot(ctx context.Context) (teamup.Snapshot, error) {
	fake.mu.Lock()
	fake.snapshotCalls++
	call := fake.snapshotCalls
	snapshot := fake.snapshot
	gate := fake.snapshotGate
	fake.mu.Unlock()
	if gate != nil && call > 1 {
		select {
		case <-ctx.Done():
			return teamup.Snapshot{}, ctx.Err()
		case <-gate:
		}
	}
	return snapshot, nil
}

func (fake *fakeCore) GetMessage(_ context.Context, id string) (teamup.Message, error) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	for _, message := range fake.messages {
		if message.ID == id {
			return message, nil
		}
	}
	return teamup.Message{}, errors.New("message not found")
}

func (fake *fakeCore) ListMessages(_ context.Context, query url.Values) (teamup.MessagePage, error) {
	fake.mu.Lock()
	messages := append([]teamup.Message(nil), fake.messages...)
	fake.mu.Unlock()
	limit, _ := strconv.Atoi(query.Get("limit"))
	if limit == 0 {
		limit = 50
	}
	var selected []teamup.Message
	if raw := query.Get("at_or_before_sequence"); raw != "" {
		through, _ := strconv.ParseInt(raw, 10, 64)
		for _, message := range messages {
			if message.AcceptedSequence <= through && matchesMessageQuery(message, query) {
				selected = append(selected, message)
			}
		}
		sort.Slice(selected, func(i, j int) bool { return selected[i].AcceptedSequence > selected[j].AcceptedSequence })
		hasMore := len(selected) > limit
		if hasMore {
			selected = selected[:limit]
		}
		for left, right := 0, len(selected)-1; left < right; left, right = left+1, right-1 {
			selected[left], selected[right] = selected[right], selected[left]
		}
		return teamup.MessagePage{Messages: selected, HasMore: hasMore}, nil
	}
	after, _ := strconv.ParseInt(query.Get("after_sequence"), 10, 64)
	for _, message := range messages {
		if message.AcceptedSequence > after && matchesMessageQuery(message, query) {
			selected = append(selected, message)
		}
	}
	sort.Slice(selected, func(i, j int) bool { return selected[i].AcceptedSequence < selected[j].AcceptedSequence })
	hasMore := len(selected) > limit
	if hasMore {
		selected = selected[:limit]
	}
	return teamup.MessagePage{Messages: selected, HasMore: hasMore}, nil
}

func matchesMessageQuery(message teamup.Message, query url.Values) bool {
	if channel := query.Get("channel_id"); channel != "" && message.ChannelID != channel {
		return false
	}
	if recipient := query.Get("recipient_member_id"); recipient != "" && !contains(message.RecipientMemberIDs, recipient) {
		return false
	}
	return true
}

func (fake *fakeCore) ListDeliveries(_ context.Context, query url.Values) (teamup.DeliveryPage, error) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	return fake.deliveries[query.Get("message_id")], nil
}

func (fake *fakeCore) SendBridgeMessageJSON(_ context.Context, key string, body []byte) (teamup.MessageAdmission, error) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	fake.sendKeys = append(fake.sendKeys, key)
	fake.sendBodies = append(fake.sendBodies, append([]byte(nil), body...))
	if len(fake.sendErrors) != 0 {
		err := fake.sendErrors[0]
		fake.sendErrors = fake.sendErrors[1:]
		if err != nil {
			return teamup.MessageAdmission{}, err
		}
	}
	return teamup.MessageAdmission{Message: teamup.Message{ID: testMessage},
		InitialDeliveries: []teamup.InitialDelivery{{ID: "del_00000000000000000000000000", InitialState: "pending"}}}, nil
}

func (fake *fakeCore) StreamEvents(ctx context.Context, cursor int64, consume func(context.Context, teamup.Event) error) error {
	fake.mu.Lock()
	fake.streamCalls = append(fake.streamCalls, cursor)
	plan := streamPlan{events: []teamup.Event{{Type: "live.snapshot", Data: append([]byte(nil), fake.snapshot.Live...)}}, block: true}
	if len(fake.plans) != 0 {
		plan = fake.plans[0]
		fake.plans = fake.plans[1:]
	}
	fake.mu.Unlock()
	for _, event := range plan.events {
		if err := consume(ctx, event); err != nil {
			return err
		}
	}
	if plan.release != nil {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-plan.release:
		}
	}
	if plan.err != nil {
		return plan.err
	}
	if plan.block {
		<-ctx.Done()
		return ctx.Err()
	}
	return nil
}

type recordedResponse struct {
	id      string
	content string
}

type fakeDiscord struct {
	mu            sync.Mutex
	events        []discord.Event
	opened        []discord.OpenRequest
	deferred      []string
	initial       []recordedResponse
	completed     []recordedResponse
	outbound      []discord.OutboundMessage
	completion    chan recordedResponse
	closeCount    int
	deferError    error
	completeError error
	outboundError error
}

func (fake *fakeDiscord) Open(_ context.Context, request discord.OpenRequest) (discord.Session, error) {
	fake.mu.Lock()
	fake.opened = append(fake.opened, request)
	fake.mu.Unlock()
	return &fakeDiscordSession{owner: fake}, nil
}

type fakeDiscordSession struct{ owner *fakeDiscord }

func (*fakeDiscordSession) Identity(context.Context) (discord.Identity, error) {
	return discord.Identity{ApplicationID: "4", GuildID: "1", ChannelID: "2", OwnerUserID: "3", CanViewChannel: true, CanSendMessages: true}, nil
}

func (session *fakeDiscordSession) Run(ctx context.Context, readiness func(bool), handler discord.EventHandler) error {
	readiness(true)
	session.owner.mu.Lock()
	events := append([]discord.Event(nil), session.owner.events...)
	session.owner.mu.Unlock()
	for _, event := range events {
		if err := handler(ctx, event); err != nil {
			return err
		}
	}
	<-ctx.Done()
	return ctx.Err()
}

func (session *fakeDiscordSession) DeferInteraction(_ context.Context, ref discord.InteractionRef) error {
	session.owner.mu.Lock()
	defer session.owner.mu.Unlock()
	session.owner.deferred = append(session.owner.deferred, ref.ID)
	return session.owner.deferError
}

func (session *fakeDiscordSession) RespondInteraction(_ context.Context, ref discord.InteractionRef, content string) error {
	session.owner.mu.Lock()
	defer session.owner.mu.Unlock()
	session.owner.initial = append(session.owner.initial, recordedResponse{id: ref.ID, content: content})
	return nil
}

func (session *fakeDiscordSession) CompleteDeferredInteraction(_ context.Context, ref discord.InteractionRef, content string) (string, error) {
	session.owner.mu.Lock()
	response := recordedResponse{id: ref.ID, content: content}
	session.owner.completed = append(session.owner.completed, response)
	err := session.owner.completeError
	completion := session.owner.completion
	session.owner.mu.Unlock()
	if completion != nil {
		select {
		case completion <- response:
		default:
		}
	}
	return "90", err
}

func (session *fakeDiscordSession) SendChannelMessage(_ context.Context, message discord.OutboundMessage) (string, error) {
	session.owner.mu.Lock()
	defer session.owner.mu.Unlock()
	session.owner.outbound = append(session.owner.outbound, message)
	if session.owner.outboundError != nil {
		return "", session.owner.outboundError
	}
	return strconv.Itoa(900 + len(session.owner.outbound)), nil
}

func (session *fakeDiscordSession) Close() error {
	session.owner.mu.Lock()
	session.owner.closeCount++
	session.owner.mu.Unlock()
	return nil
}

func validSnapshot(agentOnline bool, through int64) teamup.Snapshot {
	var snapshot teamup.Snapshot
	snapshot.Project.ProjectID = testProject
	snapshot.ThroughSequence = through
	snapshot.Members = []json.RawMessage{
		[]byte(`{"id":"` + testHuman + `","kind":"human","display_name":"Owner","status":"active","online":false}`),
		[]byte(`{"id":"` + testAgent + `","kind":"agent","display_name":"Worker","status":"active","online":` + strconv.FormatBool(agentOnline) + `}`),
	}
	snapshot.Channels = []json.RawMessage{[]byte(`{"id":"` + testChannel + `","name":"global","status":"active"}`)}
	liveAgent := `{"member_id":"` + testAgent + `","online":false}`
	if agentOnline {
		liveAgent = `{"member_id":"` + testAgent + `","online":true,"agent_status":{"methods":[{"method_id":"fixture/queue","contract_version":1,"display_label":"Queue","maximum_arguments_bytes":1024}],"availability":{"state":"available"},"work_state":"idle"}}`
	}
	snapshot.Live = []byte(`{"members":[{"member_id":"` + testHuman + `","online":false},` + liveAgent + `],"runtime":{"state":"ready","idle_grace_active":false}}`)
	return snapshot
}

func openState(t *testing.T) *store.Store {
	t.Helper()
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	state, err := store.Open(context.Background(), directory, testProject)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	return state
}

func testOptions() Options {
	return Options{HeartbeatInterval: time.Second, MaxInteractionWorkers: 4, InteractionTimeout: 5 * time.Second,
		ReconnectInitial: 10 * time.Millisecond, ReconnectMaximum: 20 * time.Millisecond,
		Configuration: config.Document{FormatVersion: 1, DiscordGuildID: "1", DiscordChannelID: "2", DiscordOwnerUserID: "3", BotTokenPath: "/token", StateDirectory: "/state"},
		BotToken:      "secret"}
}

func runService(t *testing.T, core *fakeCore, state *store.Store, provider *fakeDiscord, options Options) (context.CancelFunc, <-chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, core, state, provider, options) }()
	return cancel, done
}

func waitReady(t *testing.T, core *fakeCore, done <-chan error) {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case err := <-done:
			t.Fatalf("bridge exited before readiness: %v", err)
		case ready := <-core.healthSeen:
			if ready {
				return
			}
		case <-deadline:
			t.Fatal("bridge did not become ready")
		}
	}
}

func finishService(t *testing.T, cancel context.CancelFunc, done <-chan error) {
	t.Helper()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("bridge did not stop")
	}
}

func commandEvent(id, user string, command discord.Command, options ...discord.Option) discord.Event {
	return discord.Event{ID: id, ApplicationID: "4", GuildID: "1", ChannelID: "2", UserID: user,
		Token: "memory-only", Command: command, Options: options}
}

func sendOptions(recipient string) []discord.Option {
	return []discord.Option{
		{Name: "channel", Kind: discord.OptionKindString, String: testChannel},
		{Name: "recipient", Kind: discord.OptionKindString, String: recipient},
		{Name: "content", Kind: discord.OptionKindString, String: "hello"},
		{Name: "importance", Kind: discord.OptionKindString, String: "normal"},
		{Name: "method_id", Kind: discord.OptionKindString, String: "fixture/queue"},
		{Name: "method_version", Kind: discord.OptionKindInteger, Integer: 1},
		{Name: "arguments", Kind: discord.OptionKindString, String: `{}`},
	}
}

func TestReadinessOrderingAndShutdownHealth(t *testing.T) {
	core := &fakeCore{snapshot: validSnapshot(true, 0), healthSeen: make(chan bool, 16), deliveries: map[string]teamup.DeliveryPage{}}
	provider := &fakeDiscord{}
	cancel, done := runService(t, core, openState(t), provider, testOptions())
	waitReady(t, core, done)
	finishService(t, cancel, done)
	core.mu.Lock()
	health := append([]bool(nil), core.health...)
	core.mu.Unlock()
	if len(health) < 3 || health[0] || !health[1] || health[len(health)-1] {
		t.Fatalf("health = %v", health)
	}
	provider.mu.Lock()
	defer provider.mu.Unlock()
	if provider.closeCount != 1 || len(provider.opened) != 1 || provider.opened[0].Intents != 0 || provider.opened[0].Token != "secret" {
		t.Fatalf("provider lifecycle = close %d, opens %#v", provider.closeCount, provider.opened)
	}
}

func TestScopeFirstAndLostResponseSendIsExactlyReplayed(t *testing.T) {
	core := &fakeCore{snapshot: validSnapshot(true, 0), healthSeen: make(chan bool, 16), deliveries: map[string]teamup.DeliveryPage{},
		sendErrors: []error{errors.New("response lost")}}
	provider := &fakeDiscord{completion: make(chan recordedResponse, 4), events: []discord.Event{
		commandEvent("10", "999", discord.CommandStatus),
		commandEvent("11", "3", discord.CommandSend, sendOptions(testAgent)...),
	}}
	cancel, done := runService(t, core, openState(t), provider, testOptions())
	var completion recordedResponse
	select {
	case completion = <-provider.completion:
	case <-time.After(3 * time.Second):
		t.Fatal("send did not complete")
	}
	if completion.id != "11" || !strings.Contains(completion.content, "accepted") {
		t.Fatalf("completion = %#v", completion)
	}
	core.mu.Lock()
	if len(core.sendBodies) != 2 || string(core.sendBodies[0]) != string(core.sendBodies[1]) || core.sendKeys[0] != core.sendKeys[1] {
		t.Fatalf("send attempts = keys %v bodies %q", core.sendKeys, core.sendBodies)
	}
	core.mu.Unlock()
	provider.mu.Lock()
	if len(provider.deferred) != 1 || provider.deferred[0] != "11" || len(provider.initial) != 0 {
		t.Fatalf("Discord effects = deferred %v initial %#v", provider.deferred, provider.initial)
	}
	provider.mu.Unlock()
	finishService(t, cancel, done)
}

func TestTerminalInteractionReplayUpdatesOriginalWithoutRedefer(t *testing.T) {
	state := openState(t)
	core := &fakeCore{snapshot: validSnapshot(true, 0), healthSeen: make(chan bool, 16), deliveries: map[string]teamup.DeliveryPage{}}
	event := commandEvent("12", "3", discord.CommandSend, sendOptions(testAgent)...)
	provider := &fakeDiscord{completion: make(chan recordedResponse, 2), events: []discord.Event{event}}
	cancel, done := runService(t, core, state, provider, testOptions())
	select {
	case <-provider.completion:
	case <-time.After(3 * time.Second):
		t.Fatal("original send did not complete")
	}
	finishService(t, cancel, done)

	core2 := &fakeCore{snapshot: validSnapshot(true, 0), healthSeen: make(chan bool, 16), deliveries: map[string]teamup.DeliveryPage{}}
	provider2 := &fakeDiscord{completion: make(chan recordedResponse, 2), events: []discord.Event{event}}
	cancel2, done2 := runService(t, core2, state, provider2, testOptions())
	select {
	case replay := <-provider2.completion:
		if replay.id != "12" || !strings.Contains(replay.content, "accepted") {
			t.Fatalf("replay = %#v", replay)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("terminal replay did not update original response")
	}
	provider2.mu.Lock()
	if len(provider2.deferred) != 0 {
		t.Fatalf("terminal replay was deferred again: %v", provider2.deferred)
	}
	provider2.mu.Unlock()
	core2.mu.Lock()
	if len(core2.sendBodies) != 0 {
		t.Fatalf("terminal replay created another Teamup effect: %q", core2.sendBodies)
	}
	core2.mu.Unlock()
	finishService(t, cancel2, done2)
}

func TestStatusRecentAndOfflineAgentRejection(t *testing.T) {
	snapshot := validSnapshot(false, 7)
	message := teamup.Message{ID: testMessage, AcceptedSequence: 7, SenderMemberID: testAgent, ChannelID: testChannel,
		RecipientMemberIDs: []string{testHuman}, Content: teamup.Content{Format: "text/plain", Text: "report"}, Importance: "high", Source: []byte("null")}
	core := &fakeCore{snapshot: snapshot, messages: []teamup.Message{message}, healthSeen: make(chan bool, 16),
		deliveries: map[string]teamup.DeliveryPage{testMessage: {Deliveries: []teamup.Delivery{{ID: "del_00000000000000000000000000", State: "succeeded"}}}}}
	state := openState(t)
	if err := state.SaveSyncState(context.Background(), 0, 7); err != nil {
		t.Fatal(err)
	}
	provider := &fakeDiscord{completion: make(chan recordedResponse, 8), events: []discord.Event{
		commandEvent("20", "3", discord.CommandStatus),
		commandEvent("21", "3", discord.CommandRecent),
		commandEvent("22", "3", discord.CommandSend, sendOptions(testAgent)...),
	}}
	cancel, done := runService(t, core, state, provider, testOptions())
	results := map[string]string{}
	for len(results) < 3 {
		select {
		case result := <-provider.completion:
			results[result.id] = result.content
		case <-time.After(3 * time.Second):
			t.Fatalf("command results = %v", results)
		}
	}
	if !strings.Contains(results["20"], "Teamup status") || !strings.Contains(results["21"], "Recent Teamup messages") ||
		!strings.Contains(results["21"], "succeeded") || !strings.Contains(results["22"], "offline") {
		t.Fatalf("results = %#v", results)
	}
	core.mu.Lock()
	if len(core.sendBodies) != 0 {
		t.Fatalf("offline send reached Teamup: %q", core.sendBodies)
	}
	core.mu.Unlock()
	finishService(t, cancel, done)
}

func TestOutboundHistoryAndDurableReplayAreDeduplicated(t *testing.T) {
	message := teamup.Message{ID: testMessage, AcceptedSequence: 1, SenderMemberID: testAgent, ChannelID: testChannel,
		RecipientMemberIDs: []string{testHuman}, Content: teamup.Content{Format: "text/plain", Text: "hello @owner"}, Importance: "normal", Source: []byte("null")}
	snapshot := validSnapshot(true, 1)
	durable := teamup.Event{ID: "1", Type: "durable.event", Data: []byte(`{"sequence":1,"event_type":"message.accepted","resource_type":"message","resource_id":"` + testMessage + `"}`)}
	core := &fakeCore{snapshot: snapshot, messages: []teamup.Message{message}, healthSeen: make(chan bool, 16), deliveries: map[string]teamup.DeliveryPage{},
		plans: []streamPlan{{events: []teamup.Event{{Type: "live.snapshot", Data: snapshot.Live}, durable}, block: true}}}
	state := openState(t)
	provider := &fakeDiscord{}
	cancel, done := runService(t, core, state, provider, testOptions())
	waitReady(t, core, done)
	time.Sleep(50 * time.Millisecond)
	provider.mu.Lock()
	if len(provider.outbound) != 1 || !strings.HasPrefix(provider.outbound[0].Nonce, "tu_") || strings.Contains(provider.outbound[0].Content, "@owner") {
		t.Fatalf("outbound = %#v", provider.outbound)
	}
	provider.mu.Unlock()
	recovery, err := state.LoadSyncState(context.Background())
	if err != nil || recovery.DurableCursor != 1 || recovery.MessageWatermark != 1 {
		t.Fatalf("recovery = %#v, %v", recovery, err)
	}
	finishService(t, cancel, done)

	core2 := &fakeCore{snapshot: snapshot, messages: []teamup.Message{message}, healthSeen: make(chan bool, 16), deliveries: map[string]teamup.DeliveryPage{}}
	provider2 := &fakeDiscord{}
	cancel2, done2 := runService(t, core2, state, provider2, testOptions())
	waitReady(t, core2, done2)
	provider2.mu.Lock()
	if len(provider2.outbound) != 0 {
		t.Fatalf("restart duplicated outbound: %#v", provider2.outbound)
	}
	provider2.mu.Unlock()
	finishService(t, cancel2, done2)
}

func TestNewServiceEventsOnlyAdvanceDiscordCursor(t *testing.T) {
	core := &fakeCore{}
	state := openState(t)
	control := &controller{client: core, state: state}
	for sequence, eventType := range []string{"service.resource.updated", "service.resources.reset", "service.runtime.updated"} {
		if err := control.advanceDurable(context.Background(), int64(sequence+1), eventType, "service", "svc_00000000000000000000000000"); err != nil {
			t.Fatalf("%s: %v", eventType, err)
		}
	}
	recovery, err := state.LoadSyncState(context.Background())
	if err != nil || recovery.DurableCursor != 3 || recovery.MessageWatermark != 0 {
		t.Fatalf("recovery=%#v err=%v", recovery, err)
	}
	core.mu.Lock()
	defer core.mu.Unlock()
	if core.snapshotCalls != 0 || len(core.sendBodies) != 0 {
		t.Fatalf("unknown service events caused polling/effects: snapshots=%d sends=%d", core.snapshotCalls, len(core.sendBodies))
	}
}

func TestStartupReconcilesPendingTeamupInteraction(t *testing.T) {
	body := []byte(`{"channel_id":"` + testChannel + `","recipient_member_ids":["` + testHuman + `"]}`)
	digestBytes := sha256.Sum256(body)
	input := store.InteractionInput{
		InteractionID: "123", RequestJSON: body, RequestDigest: hex.EncodeToString(digestBytes[:]),
		IdempotencyKey: "discord.recovery",
	}
	state := openState(t)
	if _, claimed, err := state.ClaimInteraction(context.Background(), input); err != nil || !claimed {
		t.Fatalf("seed interaction = %v, %v", claimed, err)
	}
	if err := state.RequeueInteraction(context.Background(), input.InteractionID, input.RequestDigest); err != nil {
		t.Fatal(err)
	}
	core := &fakeCore{snapshot: validSnapshot(true, 0), healthSeen: make(chan bool, 16), deliveries: map[string]teamup.DeliveryPage{}}
	cancel, done := runService(t, core, state, &fakeDiscord{}, testOptions())
	waitReady(t, core, done)
	record, err := state.GetInteraction(context.Background(), input.InteractionID)
	if err != nil || record.State != store.InteractionSucceeded || record.TeamupMessageID != testMessage {
		t.Fatalf("recovered interaction = %#v, %v", record, err)
	}
	core.mu.Lock()
	if len(core.sendBodies) != 1 || string(core.sendBodies[0]) != string(body) || core.sendKeys[0] != input.IdempotencyKey {
		core.mu.Unlock()
		t.Fatalf("recovered Teamup calls bodies=%q keys=%v", core.sendBodies, core.sendKeys)
	}
	core.mu.Unlock()
	finishService(t, cancel, done)
}

func TestOutboundPostCallFailureBecomesOutcomeUnknown(t *testing.T) {
	message := teamup.Message{ID: testMessage, AcceptedSequence: 1, SenderMemberID: testAgent, ChannelID: testChannel,
		RecipientMemberIDs: []string{testHuman}, Content: teamup.Content{Format: "text/plain", Text: "hello"}, Importance: "normal", Source: []byte("null")}
	core := &fakeCore{snapshot: validSnapshot(true, 1), messages: []teamup.Message{message}, healthSeen: make(chan bool, 16), deliveries: map[string]teamup.DeliveryPage{}}
	state := openState(t)
	provider := &fakeDiscord{outboundError: errors.New("response lost")}
	cancel, done := runService(t, core, state, provider, testOptions())
	waitReady(t, core, done)
	record, err := state.GetOutbound(context.Background(), testMessage)
	if err != nil || record.State != store.OutboundOutcomeUnknown || record.DiscordMessageID != "" {
		t.Fatalf("outbound record = %#v, %v", record, err)
	}
	finishService(t, cancel, done)
}

func TestOutboundDefiniteNoEffectBecomesFailed(t *testing.T) {
	message := teamup.Message{ID: testMessage, AcceptedSequence: 1, SenderMemberID: testAgent, ChannelID: testChannel,
		RecipientMemberIDs: []string{testHuman}, Content: teamup.Content{Format: "text/plain", Text: "hello"}, Importance: "normal", Source: []byte("null")}
	core := &fakeCore{snapshot: validSnapshot(true, 1), messages: []teamup.Message{message}, healthSeen: make(chan bool, 16), deliveries: map[string]teamup.DeliveryPage{}}
	state := openState(t)
	provider := &fakeDiscord{outboundError: &discord.EffectError{Outcome: discord.EffectDefiniteNoEffect}}
	cancel, done := runService(t, core, state, provider, testOptions())
	waitReady(t, core, done)
	record, err := state.GetOutbound(context.Background(), testMessage)
	if err != nil || record.State != store.OutboundFailed || record.DiscordMessageID != "" {
		t.Fatalf("outbound record = %#v, %v", record, err)
	}
	finishService(t, cancel, done)
}

func TestReconnectAndCursorExpiryRecoverFromSnapshotWatermark(t *testing.T) {
	snapshot := validSnapshot(true, 3)
	core := &fakeCore{snapshot: snapshot, healthSeen: make(chan bool, 16), deliveries: map[string]teamup.DeliveryPage{}, plans: []streamPlan{
		{err: errors.New("temporary disconnect")},
		{err: &teamup.ResponseError{Status: 410, Code: "cursor_expired", Message: "expired"}},
		{events: []teamup.Event{{Type: "live.snapshot", Data: snapshot.Live}}, block: true},
	}}
	provider := &fakeDiscord{}
	cancel, done := runService(t, core, openState(t), provider, testOptions())
	waitReady(t, core, done)
	core.mu.Lock()
	calls := append([]int64(nil), core.streamCalls...)
	core.mu.Unlock()
	if len(calls) < 3 || calls[0] != 0 || calls[1] != 0 || calls[2] != 3 {
		t.Fatalf("stream cursors = %v", calls)
	}
	finishService(t, cancel, done)
}

func TestReconnectPublishesNotReadyThenReady(t *testing.T) {
	snapshot := validSnapshot(true, 0)
	disconnect := make(chan struct{})
	core := &fakeCore{snapshot: snapshot, healthSeen: make(chan bool, 32), deliveries: map[string]teamup.DeliveryPage{}, plans: []streamPlan{
		{events: []teamup.Event{{Type: "live.snapshot", Data: snapshot.Live}}, release: disconnect, err: errors.New("disconnect")},
		{events: []teamup.Event{{Type: "live.snapshot", Data: snapshot.Live}}, block: true},
	}}
	cancel, done := runService(t, core, openState(t), &fakeDiscord{}, testOptions())
	waitReady(t, core, done)
	close(disconnect)
	deadline := time.After(3 * time.Second)
	for {
		core.mu.Lock()
		health := append([]bool(nil), core.health...)
		core.mu.Unlock()
		if containsBoolSequence(health, []bool{false, true, false, true}) {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("bridge exited during reconnect: %v", err)
		case <-deadline:
			t.Fatalf("health did not reflect reconnect: %v", health)
		case <-time.After(10 * time.Millisecond):
		}
	}
	finishService(t, cancel, done)
}

func containsBoolSequence(values, wanted []bool) bool {
	position := 0
	for _, value := range values {
		if position < len(wanted) && value == wanted[position] {
			position++
		}
	}
	return position == len(wanted)
}

func TestBoundedInteractionConcurrencyReturnsBusy(t *testing.T) {
	gate := make(chan struct{})
	core := &fakeCore{snapshot: validSnapshot(true, 0), healthSeen: make(chan bool, 16), deliveries: map[string]teamup.DeliveryPage{}, snapshotGate: gate}
	provider := &fakeDiscord{completion: make(chan recordedResponse, 4), events: []discord.Event{
		commandEvent("30", "3", discord.CommandStatus), commandEvent("31", "3", discord.CommandStatus),
	}}
	options := testOptions()
	options.MaxInteractionWorkers = 1
	cancel, done := runService(t, core, openState(t), provider, options)
	deadline := time.After(3 * time.Second)
	for {
		provider.mu.Lock()
		busy := len(provider.initial) == 1 && strings.Contains(provider.initial[0].content, "busy")
		provider.mu.Unlock()
		if busy {
			break
		}
		select {
		case <-deadline:
			t.Fatal("second interaction was not rejected as busy")
		case <-time.After(10 * time.Millisecond):
		}
	}
	close(gate)
	select {
	case <-provider.completion:
	case <-time.After(3 * time.Second):
		t.Fatal("first interaction did not finish")
	}
	finishService(t, cancel, done)
}

func TestCancelDuringInteractionDoesNotRaceWorkerJoin(t *testing.T) {
	gate := make(chan struct{})
	core := &fakeCore{snapshot: validSnapshot(true, 0), healthSeen: make(chan bool, 16), deliveries: map[string]teamup.DeliveryPage{}, snapshotGate: gate}
	provider := &fakeDiscord{events: []discord.Event{commandEvent("40", "3", discord.CommandStatus)}}
	cancel, done := runService(t, core, openState(t), provider, testOptions())
	deadline := time.After(3 * time.Second)
	for {
		provider.mu.Lock()
		deferred := len(provider.deferred) == 1
		provider.mu.Unlock()
		if deferred {
			break
		}
		select {
		case <-deadline:
			t.Fatal("interaction was not deferred")
		case <-time.After(5 * time.Millisecond):
		}
	}
	cancel()
	close(gate)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("cancelled bridge did not join workers")
	}
}

func TestProviderAcknowledgementFailuresDegradeService(t *testing.T) {
	for _, test := range []struct {
		name     string
		provider *fakeDiscord
		want     string
	}{
		{name: "defer", provider: &fakeDiscord{events: []discord.Event{commandEvent("50", "3", discord.CommandStatus)}, deferError: errors.New("provider down")}, want: "defer configured"},
		{name: "complete", provider: &fakeDiscord{events: []discord.Event{commandEvent("51", "3", discord.CommandStatus)}, completeError: errors.New("provider down")}, want: "complete configured"},
	} {
		t.Run(test.name, func(t *testing.T) {
			core := &fakeCore{snapshot: validSnapshot(true, 0), healthSeen: make(chan bool, 16), deliveries: map[string]teamup.DeliveryPage{}}
			_, done := runService(t, core, openState(t), test.provider, testOptions())
			select {
			case err := <-done:
				if err == nil || !strings.Contains(err.Error(), test.want) {
					t.Fatalf("error = %v", err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("provider acknowledgement failure did not stop service")
			}
		})
	}
}

func TestRecentRejectsPartialDeliveryPage(t *testing.T) {
	snapshot := validSnapshot(true, 1)
	message := teamup.Message{ID: testMessage, AcceptedSequence: 1, SenderMemberID: testAgent, ChannelID: testChannel,
		RecipientMemberIDs: []string{testHuman}, Content: teamup.Content{Format: "text/plain", Text: "hello"}, Importance: "normal", Source: []byte("null")}
	next := int64(1)
	core := &fakeCore{snapshot: snapshot, messages: []teamup.Message{message}, healthSeen: make(chan bool, 16),
		deliveries: map[string]teamup.DeliveryPage{testMessage: {Deliveries: []teamup.Delivery{{State: "pending"}}, NextAfterCreationSequence: &next}}}
	state := openState(t)
	if err := state.SaveSyncState(context.Background(), 0, 1); err != nil {
		t.Fatal(err)
	}
	provider := &fakeDiscord{completion: make(chan recordedResponse, 2), events: []discord.Event{commandEvent("60", "3", discord.CommandRecent)}}
	cancel, done := runService(t, core, state, provider, testOptions())
	select {
	case result := <-provider.completion:
		if !strings.Contains(result.content, "temporarily unavailable") {
			t.Fatalf("result = %q", result.content)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("recent did not complete")
	}
	finishService(t, cancel, done)
}

func TestMalformedNonNullSourceFailsClosed(t *testing.T) {
	message := teamup.Message{ID: testMessage, AcceptedSequence: 1, SenderMemberID: testAgent, ChannelID: testChannel,
		RecipientMemberIDs: []string{testHuman}, Content: teamup.Content{Format: "text/plain", Text: "hello"}, Importance: "normal", Source: []byte(`{"kind":"bridge"}`)}
	core := &fakeCore{snapshot: validSnapshot(true, 1), messages: []teamup.Message{message}, healthSeen: make(chan bool, 16), deliveries: map[string]teamup.DeliveryPage{}}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	err := Run(ctx, core, openState(t), &fakeDiscord{}, testOptions())
	if err == nil || !strings.Contains(err.Error(), "invalid Teamup message source") {
		t.Fatalf("error = %v", err)
	}
}
