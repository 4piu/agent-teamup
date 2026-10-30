package opencode

import (
	"bytes"
	"context"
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
	"github.com/4piu/agent-teamup/internal/settings"
)

// persistentFakeRoom adds the mailbox and status surfaces to fakeRoom.
type persistentFakeRoom struct {
	fakeRoom
	mu           sync.Mutex
	statuses     []localroom.AgentStatus
	runtimes     []connectorchat.RuntimePatch
	acknowledged []string
	seen         []string
	inbox        []map[string]any
	generation   uint64
	settingsErr  error
}

func newPersistentFakeRoom(attachment connectorchat.Attachment) *persistentFakeRoom {
	return &persistentFakeRoom{fakeRoom: fakeRoom{attachment: attachment}, generation: 1}
}

func (*persistentFakeRoom) EnsureConnected(context.Context) error { return nil }
func (r *persistentFakeRoom) PresentationSettings(context.Context) (settings.Settings, error) {
	return settings.Defaults(), r.settingsErr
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
	return r.fakeRoom.Close(ctx)
}
func (r *persistentFakeRoom) Mailbox(context.Context, connectorchat.MailboxRequest) (connectorchat.MailboxPage, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return connectorchat.MailboxPage{Messages: append([]map[string]any(nil), r.inbox...)}, nil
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
func (r *persistentFakeRoom) IsCurrentSession(generation uint64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return generation == r.generation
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
	bridge := &presentedToolFixture{}
	response := handlePresentedRequest(context.Background(), bridge, bridgeFrame{Version: 1, Kind: "request", ID: "retired", Method: "chat.reply", Payload: json.RawMessage(`{}`)})
	if response.Error == nil || response.Error.Code != "unsupported_method" || !strings.Contains(response.Error.Message, "reinstall") || response.ID != "retired" {
		t.Fatalf("retired method response = %+v", response)
	}
}

// The receipt-era private methods are gone: nothing reports a native outcome.
func TestBridgeRefusesRetiredNativeReportMethods(t *testing.T) {
	bridge := &presentedToolFixture{}
	for _, method := range []string{"delivery." + "claim", "delivery.effect_started", "delivery." + "finish", "chat.send_" + "budget"} {
		response := handlePresentedRequest(context.Background(), bridge, bridgeFrame{Version: 1, Kind: "request", ID: "old", Method: method, Payload: json.RawMessage(`{}`)})
		if response.Error == nil || response.Error.Code != "unsupported_method" {
			t.Fatalf("%s = %+v", method, response)
		}
	}
}

// runManaged drives runBridge with requests, then stops it once every
// response (and the wanted number of events) arrived.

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

func TestManagedBridgePresentsInstructionsWithTheFirstToolResult(t *testing.T) {
	instructions := []connectorchat.Instruction{{ChannelID: testChannelID, Text: "coordinate carefully", Revision: 1}}
	r := newPersistentFakeRoom(connectorchat.Attachment{MemberID: "mem_00000000000000000000000004", AuthorityEpoch: 1, NativeSubject: testSessionID, Instructions: instructions})
	messageID := "msg_00000000000000000000000040"
	r.inbox = []map[string]any{inboxMessage(messageID)}
	bridge := &presentedToolFixture{room: r}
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
	room.settingsErr = errors.New("config unavailable")
	bridge := &presentedToolFixture{room: room}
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

// presentedToolFixture drives the shared tool seam; it has no native bridge protocol or lifecycle.
type presentedToolFixture struct {
	room        persistentRoom
	projectRoot string
	state       toolPresentation
}

func (f *presentedToolFixture) dispatch(ctx context.Context, method string, payload json.RawMessage) (any, error) {
	tool, ok := cutChatMethod(method)
	if !ok {
		return nil, connectorchat.ErrUnsupportedToolMethod
	}
	return runPresentedTool(ctx, f.room, f.projectRoot, &f.state, tool, payload)
}
func handlePresentedRequest(ctx context.Context, f *presentedToolFixture, frame bridgeFrame) bridgeFrame {
	return encodeBridgeResult(frame, func() (any, error) { return f.dispatch(ctx, frame.Method, frame.Payload) })
}
