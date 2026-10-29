package opencode

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/settings"
)

// persistentFakeRoom adds the mailbox, status and wake surfaces to fakeRoom.
type persistentFakeRoom struct {
	fakeRoom
	mu           sync.Mutex
	statuses     []localroom.AgentStatus
	runtimes     []connectorchat.RuntimePatch
	acknowledged []string
	seen         []string
	inbox        []map[string]any
	generation   uint64
	wakes        chan connectorchat.MailboxWake
	stopWakes    chan struct{}
	stopOnce     sync.Once
}

func newPersistentFakeRoom(attachment connectorchat.Attachment) *persistentFakeRoom {
	return &persistentFakeRoom{fakeRoom: fakeRoom{attachment: attachment}, generation: 1,
		wakes: make(chan connectorchat.MailboxWake, 8), stopWakes: make(chan struct{})}
}

func (*persistentFakeRoom) EnsureConnected(context.Context) error { return nil }
func (*persistentFakeRoom) PresentationSettings(context.Context) (settings.Settings, error) {
	return settings.Defaults(), nil
}
func (r *persistentFakeRoom) MarkSeen(ctx context.Context, ids []string) (connectorchat.MailboxSeen, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !connectorchat.IsPassive(ctx) {
		return connectorchat.MailboxSeen{}, errors.New("seen is not passive")
	}
	r.seen = append(r.seen, ids...)
	return connectorchat.MailboxSeen{}, nil
}
func (r *persistentFakeRoom) UpdateRuntime(_ context.Context, patch connectorchat.RuntimePatch) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.runtimes = append(r.runtimes, patch)
	return nil
}

func (r *persistentFakeRoom) UpdateStatus(_ context.Context, status localroom.AgentStatus) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.statuses = append(r.statuses, status)
	return nil
}
func (r *persistentFakeRoom) Close(ctx context.Context) error {
	r.stopOnce.Do(func() { close(r.stopWakes) })
	return r.fakeRoom.Close(ctx)
}
func (r *persistentFakeRoom) Mailbox(context.Context, connectorchat.MailboxRequest) (connectorchat.MailboxPage, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return connectorchat.MailboxPage{Messages: append([]map[string]any(nil), r.inbox...), Notices: []map[string]any{}}, nil
}
func (r *persistentFakeRoom) Message(_ context.Context, id string) (map[string]any, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, message := range r.inbox {
		if message["id"] == id {
			return message, nil
		}
	}
	return nil, errors.New("not found")
}
func (*persistentFakeRoom) Notice(context.Context, string) (map[string]any, error) {
	return nil, errors.New("not found")
}
func (r *persistentFakeRoom) AcknowledgeEntries(_ context.Context, ids []string) (connectorchat.MailboxAcknowledgment, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.acknowledged = append(r.acknowledged, ids...)
	now := time.Date(2026, 10, 11, 1, 1, 0, 0, time.UTC)
	result := connectorchat.MailboxAcknowledgment{}
	for _, id := range ids {
		result.Items = append(result.Items, connectorchat.MailboxAcknowledgedItem{ID: id, State: "acknowledged", AcknowledgedAt: &now})
	}
	return result, nil
}
func (r *persistentFakeRoom) Instruction(_ context.Context, channelID string) (*connectorchat.Instruction, error) {
	for _, value := range r.Attachment().Instructions {
		if value.ChannelID == channelID {
			return &value, nil
		}
	}
	return nil, nil
}
func (*persistentFakeRoom) Leave(context.Context, connectorchat.LeaveInput) (map[string]any, error) {
	return map[string]any{"outcome": "left"}, nil
}
func (r *persistentFakeRoom) NextMailboxWake(ctx context.Context) (connectorchat.MailboxWake, error) {
	select {
	case wake := <-r.wakes:
		return wake, nil
	case <-r.stopWakes:
		return connectorchat.MailboxWake{}, errors.New("room closed")
	case <-ctx.Done():
		return connectorchat.MailboxWake{}, ctx.Err()
	}
}
func (r *persistentFakeRoom) IsCurrentSession(generation uint64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return generation == r.generation
}
func (*persistentFakeRoom) DeliveryFenceState(context.Context) (string, error) {
	return "released", nil
}

func (r *persistentFakeRoom) wake(kind string, generation uint64, sender string) {
	r.wakes <- connectorchat.MailboxWake{Kind: kind, Generation: generation, MailboxSummary: connectorchat.MailboxSummary{
		UnreadTotal: 1, Senders: []connectorchat.MailboxSender{{MemberID: "mem_00000000000000000000000008", Label: sender}}}}
}

const testChannelID = "chn_00000000000000000000000040"

func inboxMessage(id string) map[string]any {
	return map[string]any{
		"id": id, "accepted_sequence": json.Number("3"), "sender_member_id": "mem_00000000000000000000000008", "channel_id": testChannelID,
		"recipient_member_ids": []any{"mem_00000000000000000000000004"}, "priority": "normal", "complete": true, "created_at": "2026-10-11T01:00:00Z",
		"content":    map[string]any{"format": "text/plain", "text": "Review <this> & \"that\"."},
		"read_state": []any{map[string]any{"member_id": "mem_00000000000000000000000004", "state": "unread"}},
	}
}

func TestRetiredReplyReturnsReinstallErrorWithoutRoomUse(t *testing.T) {
	bridge := &managedBridge{}
	response := handleBridgeRequest(context.Background(), bridge, bridgeFrame{Version: 1, Kind: "request", ID: "retired", Method: "chat.reply", Payload: json.RawMessage(`{}`)})
	if response.Error == nil || response.Error.Code != "unsupported_method" || !strings.Contains(response.Error.Message, "reinstall") || response.ID != "retired" {
		t.Fatalf("retired method response = %+v", response)
	}
}

// The receipt-era private methods are gone: nothing reports a native outcome.
func TestBridgeRefusesRetiredNativeReportMethods(t *testing.T) {
	bridge := &managedBridge{}
	for _, method := range []string{"delivery." + "claim", "delivery.effect_started", "delivery." + "finish", "chat.send_" + "budget"} {
		response := handleBridgeRequest(context.Background(), bridge, bridgeFrame{Version: 1, Kind: "request", ID: "old", Method: method, Payload: json.RawMessage(`{}`)})
		if response.Error == nil || response.Error.Code != "unsupported_method" {
			t.Fatalf("%s = %+v", method, response)
		}
	}
}

// runManaged drives runBridge with requests, then stops it once every
// response (and the wanted number of wake events) arrived.
func runManaged(t *testing.T, r *persistentFakeRoom, requests []string, wakes int) (map[string]bridgeFrame, []mailboxWakeEvent) {
	t.Helper()
	root, err := canonicalDirectory(".")
	if err != nil {
		t.Fatal(err)
	}
	inputReader, inputWriter := io.Pipe()
	outputReader, outputWriter := io.Pipe()
	hello := fmt.Sprintf(`{"version":1,"kind":"hello","payload":{"session_id":%q,"project_root":%q,"plugin_pid":%d,"child_generation":1}}`, testSessionID, root, os.Getppid())
	done := make(chan error, 1)
	go func() {
		done <- runBridge(context.Background(), inputReader, outputWriter, func(_ context.Context, subject, _ string) (persistentRoom, error) {
			if subject != testSessionID {
				t.Errorf("subject=%s", subject)
			}
			return r, nil
		}, false)
		_ = outputWriter.Close()
	}()
	go func() {
		_, _ = io.WriteString(inputWriter, hello+"\n")
		for _, request := range requests {
			_, _ = io.WriteString(inputWriter, request+"\n")
		}
	}()
	decoder := newBridgeDecoder(outputReader)
	var ready bridgeFrame
	if err := decoder.decode(&ready); err != nil || ready.Method != "bridge.ready" {
		t.Fatalf("ready=%+v err=%v", ready, err)
	}
	responses := map[string]bridgeFrame{}
	var events []mailboxWakeEvent
	for len(responses) < len(requests) || len(events) < wakes {
		var frame bridgeFrame
		if err := decoder.decode(&frame); err != nil {
			t.Fatal(err)
		}
		if frame.Kind == "event" && frame.Method == "mailbox.wake" {
			var event mailboxWakeEvent
			if err := decodePayload(frame.Payload, &event); err != nil {
				t.Fatal(err)
			}
			events = append(events, event)
			continue
		}
		responses[frame.ID] = frame
	}
	go func() { _, _ = io.WriteString(inputWriter, `{"version":1,"kind":"goodbye"}`+"\n") }()
	go func() { _, _ = io.Copy(io.Discard, outputReader) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("managed bridge did not stop")
	}
	return responses, events
}

func request(id, method, payload string) string {
	return fmt.Sprintf(`{"version":1,"kind":"request","id":%q,"method":%q,"payload":%s}`, id, method, payload)
}

func responseText(t *testing.T, frame bridgeFrame) string {
	t.Helper()
	if frame.Error != nil {
		t.Fatalf("%s: %+v", frame.ID, frame.Error)
	}
	var text string
	if err := json.Unmarshal(frame.Payload, &text); err != nil {
		t.Fatalf("%s is not rendered text: %s", frame.ID, frame.Payload)
	}
	return text
}

func TestRunBridgeBindsExactPluginIdentityAndServesPersistentTools(t *testing.T) {
	r := newPersistentFakeRoom(connectorchat.Attachment{MemberID: "mem_00000000000000000000000004", AuthorityEpoch: 7, NativeSubject: testSessionID})
	responses, _ := runManaged(t, r, []string{request("identity", "bridge.identity", `{}`), request("status", "chat.status", `{}`)}, 0)
	var identity map[string]any
	if err := json.Unmarshal(responses["identity"].Payload, &identity); err != nil {
		t.Fatal(err)
	}
	if identity["native_subject"] != testSessionID || identity["authority_epoch"] != float64(7) || r.closed != 1 {
		t.Fatalf("identity=%+v closed=%d", identity, r.closed)
	}
	status := responseText(t, responses["status"])
	if !strings.Contains(status, `"member_id":"mem_00000000000000000000000004"`) || strings.Contains(status, "channel_ids") || strings.Contains(status, "delivery_methods") {
		t.Fatalf("status = %s", status)
	}
}

// A managed bridge pushes each wake-up of its current session as the unread
// summary and its kind; a wake-up of a replaced session is dropped. Nothing
// is reported back.
func TestManagedBridgePushesCurrentSessionWakes(t *testing.T) {
	r := newPersistentFakeRoom(connectorchat.Attachment{MemberID: "mem_00000000000000000000000004", AuthorityEpoch: 1, NativeSubject: testSessionID})
	r.wake("normal", 0, "Stale")
	r.wake("normal", 1, "Alice")
	r.wake("priority", 1, "Bob")
	_, events := runManaged(t, r, nil, 2)
	if len(events) != 2 || events[0].Kind != "normal" || !strings.Contains(events[0].Prompt, "Alice") || events[1].Kind != "priority" ||
		!strings.Contains(events[1].Prompt, "Bob") || strings.Contains(events[0].Prompt+events[1].Prompt, "Stale") {
		t.Fatalf("wake events = %+v", events)
	}
	if want := connectorchat.FormatMailboxSummary(connectorchat.MailboxSummary{UnreadTotal: 1, Senders: []connectorchat.MailboxSender{{MemberID: "mem_00000000000000000000000008", Label: "Alice"}}}); events[0].Prompt != want {
		t.Fatalf("wake prompt = %q, want %q", events[0].Prompt, want)
	}
}

// Managed tools render text; onboarding presents identity only and consumes
// nothing, so the first tool result carries the instructions once.
func TestManagedBridgePresentsInstructionsWithTheFirstToolResult(t *testing.T) {
	instructions := []connectorchat.Instruction{{ChannelID: testChannelID, Text: "coordinate carefully", Revision: 1}}
	r := newPersistentFakeRoom(connectorchat.Attachment{MemberID: "mem_00000000000000000000000004", AuthorityEpoch: 1, NativeSubject: testSessionID, Instructions: instructions})
	messageID := "msg_00000000000000000000000040"
	r.inbox = []map[string]any{inboxMessage(messageID)}
	responses, _ := runManaged(t, r, []string{request("onboard", "chat.onboard", `{}`)}, 0)
	var onboard map[string]any
	if err := json.Unmarshal(responses["onboard"].Payload, &onboard); err != nil || strings.Contains(string(responses["onboard"].Payload), "coordinate") {
		t.Fatalf("onboard = %s", responses["onboard"].Payload)
	}
	if hint, _ := onboard["hint"].(string); !strings.Contains(hint, "send a Teamup message to the room's human member") || !strings.Contains(hint, "built-in ask-the-user tool") {
		t.Fatalf("managed onboard hint omits the ask-the-user guidance: %q", hint)
	}
	bridge := &managedBridge{room: r}
	if _, err := bridge.dispatch(context.Background(), "chat.onboard", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	first, err := bridge.dispatch(context.Background(), "chat.inbox", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	text, _ := first.(string)
	if !strings.Contains(text, messageID) || !strings.Contains(text, "coordinate carefully") {
		t.Fatalf("first inbox = %#v", first)
	}
	second, err := bridge.dispatch(context.Background(), "chat.inbox", json.RawMessage(`{}`))
	if err != nil || strings.Contains(second.(string), "coordinate carefully") {
		t.Fatalf("instructions repeated: %#v %v", second, err)
	}
	if len(r.acknowledged) != 0 {
		t.Fatal("reading the inbox acknowledged an entry")
	}
	if len(r.seen) != 2 || r.seen[0] != messageID || r.seen[1] != messageID {
		t.Fatalf("presented IDs not reported seen: %v", r.seen)
	}
}

func TestRunBridgeRejectsWrongLauncher(t *testing.T) {
	root, err := canonicalDirectory(".")
	if err != nil {
		t.Fatal(err)
	}
	hello := fmt.Sprintf(`{"version":1,"kind":"hello","payload":{"session_id":%q,"project_root":%q,"plugin_pid":%d,"child_generation":1}}`, testSessionID, root, os.Getppid()+1)
	err = runBridge(context.Background(), strings.NewReader(hello+"\n"), io.Discard, func(context.Context, string, string) (persistentRoom, error) {
		t.Fatal("factory called")
		return nil, nil
	}, false)
	if err == nil || !strings.Contains(err.Error(), "launcher") {
		t.Fatalf("error=%v", err)
	}
}

func TestBridgeNativeStatusUsesEvidenceNotAttachment(t *testing.T) {
	r := newPersistentFakeRoom(connectorchat.Attachment{})
	bridge := &managedBridge{room: r}
	for _, kind := range []string{"working", "idle", "unknown"} {
		if _, err := bridge.dispatch(context.Background(), "session.signal", json.RawMessage(fmt.Sprintf(`{"kind":%q}`, kind))); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := bridge.dispatch(context.Background(), "session.signal", json.RawMessage(`{"kind":"busy"}`)); err == nil {
		t.Fatal("an invalid signal was accepted")
	}
	if len(r.statuses) != 3 || r.statuses[0].Status != "busy" || r.statuses[0].ObservedAt == nil || r.statuses[1].Status != "idle" || r.statuses[2].Status != "unknown" || r.statuses[2].ObservedAt != nil {
		t.Fatalf("status=%+v", r.statuses)
	}
}

func TestBridgeDecoderRejectsTruncatedAndOversizedFrames(t *testing.T) {
	var frame bridgeFrame
	if err := newBridgeDecoder(strings.NewReader(`{"version":1}`)).decode(&frame); !errors.Is(err, errTruncatedFrame) {
		t.Fatalf("truncated=%v", err)
	}
	if err := newBridgeDecoder(strings.NewReader(strings.Repeat("x", maximumFrameBytes+1) + "\n")).decode(&frame); !errors.Is(err, errFrameTooLarge) {
		t.Fatalf("oversized=%v", err)
	}
}

// The bridge frame is sized from the largest configurable tool result, so a
// whole rendered result fits; anything larger is still refused.
func TestBridgeFrameCarriesTheLargestConfigurableResult(t *testing.T) {
	text := strings.Repeat("x", maximumPayloadBytes-1024)
	response := encodeBridgeResult(bridgeFrame{Version: 1, Kind: "request", ID: "large"}, func() (any, error) { return text, nil })
	if response.Error != nil {
		t.Fatalf("large rendered result refused: %+v", response.Error)
	}
	if err := newBridgeEncoder(io.Discard).encode(response); err != nil {
		t.Fatalf("large rendered result not encodable: %v", err)
	}
	if size, err := bridgeResultSize(text); err != nil || size > maximumFrameBytes {
		t.Fatalf("measured frame = %d, %v", size, err)
	}
	oversized := encodeBridgeResult(bridgeFrame{Version: 1, Kind: "request", ID: "huge"}, func() (any, error) { return strings.Repeat("x", maximumPayloadBytes+1), nil })
	if oversized.Error == nil || oversized.Error.Code != "response_too_large" {
		t.Fatalf("oversized result = %+v", oversized.Error)
	}
	var out bytes.Buffer
	if err := newBridgeEncoder(&out).encode(bridgeFrame{Version: 1, Kind: "response", ID: "r", Payload: json.RawMessage(`"` + strings.Repeat("x", maximumFrameBytes) + `"`)}); !errors.Is(err, errFrameTooLarge) {
		t.Fatalf("frame bound bypassed=%v", err)
	}
}

// foregroundCountingRoom counts foreground connection checks.
type foregroundCountingRoom struct {
	*persistentFakeRoom
	foreground int
}

func (room *foregroundCountingRoom) EnsureConnected(ctx context.Context) error {
	if connectorchat.IntentOf(ctx) != connectorchat.IntentUse {
		return errors.New("connection check was not foreground use")
	}
	room.foreground++
	return nil
}

// The acknowledge POST is passive, so the agent's explicit handling
// registers foreground use before it.
func TestAcknowledgeRegistersForegroundUse(t *testing.T) {
	room := &foregroundCountingRoom{persistentFakeRoom: newPersistentFakeRoom(connectorchat.Attachment{MemberID: "mem_00000000000000000000000004", NativeSubject: testSessionID})}
	bridge := &managedBridge{room: room}
	if _, err := bridge.dispatch(context.Background(), "chat.acknowledge", json.RawMessage(`{"ids":["msg_00000000000000000000000040"]}`)); err != nil {
		t.Fatal(err)
	}
	if room.foreground != 1 {
		t.Fatalf("foreground checks = %d, want 1", room.foreground)
	}
}

// sendCountingRoom counts committed sends.
type sendCountingRoom struct {
	*persistentFakeRoom
	sends int
}

func (room *sendCountingRoom) Send(context.Context, connectorchat.SendRequest) (map[string]any, error) {
	room.sends++
	return map[string]any{"message": map[string]any{"id": "msg_00000000000000000000000040"}}, nil
}

// A configuration failure is reported before the send, never after it
// committed.
func TestPolicyFailurePrecedesSend(t *testing.T) {
	saved := opencodeProjectSettings
	defer func() { opencodeProjectSettings = saved }()
	opencodeProjectSettings = func(context.Context, string) (settings.Settings, error) {
		return settings.Settings{}, errors.New("config unavailable")
	}
	room := &sendCountingRoom{persistentFakeRoom: newPersistentFakeRoom(connectorchat.Attachment{MemberID: "mem_00000000000000000000000004", NativeSubject: testSessionID})}
	bridge := &managedBridge{room: room}
	_, err := bridge.dispatch(context.Background(), "chat.send", json.RawMessage(`{"idempotency_key":"policy-first","channel_id":"chn_00000000000000000000000040","recipient_member_ids":["mem_00000000000000000000000004"],"text":"hello"}`))
	if err == nil || room.sends != 0 {
		t.Fatalf("err = %v, sends = %d; want a failure before any send", err, room.sends)
	}
}

func (room *persistentFakeRoom) React(context.Context, bool, string, string, string) (map[string]any, error) {
	return nil, errors.New("reactions are not wired in this fake room")
}

func (room *persistentFakeRoom) Reactions(context.Context, string, string, string, int) (map[string]any, error) {
	return nil, errors.New("reactions are not wired in this fake room")
}

func (r *persistentFakeRoom) ReportWholeMessages(ctx context.Context, items []connectorchat.ReadAheadItem) error {
	ids := make([]string, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.ID)
	}
	_, err := r.MarkSeen(ctx, ids)
	return err
}

func (r *persistentFakeRoom) OwnMember() connectorchat.Member {
	return connectorchat.Member{Membership: "active"}
}
