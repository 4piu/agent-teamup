package claude

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/settings"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type servingSettingsRoom struct {
	*fakeRoom
	latest      settings.Settings
	served      *settings.Settings
	workerCalls int
}

type joinRaceSettingsRoom struct {
	*fakeRoom
	mu       sync.RWMutex
	selected settings.Settings
}

func (r *joinRaceSettingsRoom) PresentationSettings(context.Context) (settings.Settings, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.selected, nil
}

func (r *joinRaceSettingsRoom) selectSettings(value settings.Settings) {
	r.mu.Lock()
	r.selected = value
	r.mu.Unlock()
}

func (*servingSettingsRoom) OperationSettingsBound() {}
func (r *servingSettingsRoom) PresentationSettings(context.Context) (settings.Settings, error) {
	return r.latest, nil
}
func (r *servingSettingsRoom) Send(ctx context.Context, _ connectorchat.SendRequest) (map[string]any, error) {
	served, _ := settings.NewSnapshot(r.latest)
	connectorchat.RecordOperationSettings(ctx, served)
	r.latest.MaxToolResultBytes *= 2
	return map[string]any{"text": strings.Repeat("x", 70000)}, nil
}

func (r *servingSettingsRoom) RoomAdmin(ctx context.Context, call connectorchat.RoomAdminCall) (connectorchat.RoomAdminResponse, error) {
	value := r.latest
	if r.served != nil {
		value = *r.served
	}
	served, _ := settings.NewSnapshot(value)
	connectorchat.RecordOperationSettings(ctx, served)
	if call.Tool == connectorchat.ToolWorkerConversation {
		r.workerCalls++
		if r.workerCalls%2 == 1 {
			return connectorchat.RoomAdminResponse{Status: 200, Body: map[string]any{"services": []any{map[string]any{
				"service_id": "svc_manager", "plugin_id": "teamup.session-manager", "availability": "ready",
				"operations": []any{map[string]any{"id": "worker.conversation", "version": json.Number("1")}},
			}}}}, nil
		}
		result := map[string]any{"binding_id": "bnd_worker", "entries": []any{map[string]any{
			"source": "worker", "trigger": "message", "at": "2026-10-23T00:00:00Z",
			"native": map[string]any{"items": []any{map[string]any{"text": strings.Repeat("x", 9000)}}},
		}}, "history": map[string]any{"available": true}, "next_cursor": nil}
		return connectorchat.RoomAdminResponse{Status: 201, Body: map[string]any{"command": map[string]any{
			"command_id": "cmd_worker", "state": "succeeded", "result": result,
		}}}, nil
	}
	r.latest.MaxToolResultBytes *= 2
	r.adminCalls = append(r.adminCalls, call)
	return connectorchat.RoomAdminResponse{Status: 201, Body: r.adminResponse}, nil
}

func (r *servingSettingsRoom) Leave(ctx context.Context, _ connectorchat.LeaveInput) (map[string]any, error) {
	served, _ := settings.NewSnapshot(r.latest)
	connectorchat.RecordOperationSettings(ctx, served)
	return map[string]any{"detail": strings.Repeat("x", 9000)}, nil
}

func TestSendReceiptUsesServedNotLatestSnapshot(t *testing.T) {
	room := &servingSettingsRoom{fakeRoom: byocRoom(), latest: settings.Defaults()}
	connector, err := NewBYOCConnector(context.Background(), testSessionID, func(context.Context, string) (Room, error) { return room, nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connector.Close(context.Background()) })
	result, _, err := connector.send(context.Background(), &mcp.CallToolRequest{}, connectorchat.SendRequest{IdempotencyKey: "probe", Text: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(toolText(t, result), "[oversized result:") {
		t.Fatal("send receipt rendered with latest policy instead of serving policy")
	}
}

func TestRoomAdminPresentationUsesServedNotLatestSnapshot(t *testing.T) {
	chosen := settings.Defaults()
	chosen.MaxMessageBytes, chosen.MaxToolResultBytes, chosen.MaxMessageAttachments = 1024, 8192, 1
	base := byocRoom()
	base.adminResponse = map[string]any{"id": "chn_new", "revision": json.Number("1"), "name": "ops"}
	policy := claudeTestPolicy(2, strings.Repeat("p", 10000))
	base.policy = policy
	base.pendingPolicy = &connectorchat.PresentedRoomInstructions{Instructions: policy.Clone(), SessionGeneration: 1}
	room := &servingSettingsRoom{fakeRoom: base, latest: chosen}
	connector, err := NewBYOCConnector(context.Background(), testSessionID, func(context.Context, string) (Room, error) { return room, nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connector.Close(context.Background()) })
	if _, _, err := connector.roomAdmin(context.Background(), &mcp.CallToolRequest{}, connectorchat.ToolCreateChannel, []byte(`{"idempotency_key":"k","name":"ops"}`)); err != nil {
		t.Fatal(err)
	}
	if room.pendingPolicy == nil {
		t.Fatal("admin receipt consumed policy using a newer generation budget")
	}
}

func TestJoinResultUsesAttachedRoomSnapshot(t *testing.T) {
	chosen := settings.Defaults()
	chosen.MaxMessageBytes, chosen.MaxToolResultBytes, chosen.MaxMessageAttachments = 1024, 8192, 1
	policy := claudeTestPolicy(3, strings.Repeat("p", 9000))
	member := claudeRouterMember(testSessionID)
	room := &servingSettingsRoom{fakeRoom: byocRoom(), latest: chosen}
	room.attachment = connectorchat.Attachment{MemberID: member, AuthorityEpoch: 1, NativeSubject: testSessionID}
	room.policy = policy
	router, err := NewRouter(context.Background(), testSessionID,
		func(context.Context, string) (Room, error) { return room, nil },
		func(context.Context, string, string) (localroom.JoinResult, error) {
			return localroom.JoinResult{Outcome: localroom.JoinEnrolled, MemberID: member, AuthorityEpoch: 1, EnrollmentRevision: 1, RoomInstructions: policy}, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = router.Close(context.Background()) })
	result, _, err := router.joinResult(context.Background(), &mcp.CallToolRequest{}, claudeJoinInput{SessionID: testSessionID, IdempotencyKey: "join"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(toolText(t, result), "[oversized result:") {
		t.Fatal("join used defaults instead of attached snapshot")
	}
}

func TestJoinResultCarriesReadyGenerationSnapshotAcrossReplacement(t *testing.T) {
	served := settings.Defaults()
	served.MaxMessageBytes, served.MaxToolResultBytes, served.MaxMessageAttachments = 1024, 8192, 1
	replacement := settings.Defaults()
	policy := claudeTestPolicy(4, strings.Repeat("p", 9000))
	member := claudeRouterMember(testSessionID)
	room := &joinRaceSettingsRoom{fakeRoom: byocRoom(), selected: served}
	room.attachment = connectorchat.Attachment{MemberID: member, AuthorityEpoch: 1, NativeSubject: testSessionID}
	room.policy = policy
	joins := 0
	router, err := NewRouter(context.Background(), testSessionID,
		func(context.Context, string) (Room, error) { return room, nil },
		func(context.Context, string, string) (localroom.JoinResult, error) {
			joins++
			return localroom.JoinResult{Outcome: localroom.JoinEnrolled, Replayed: joins > 1, MemberID: member, AuthorityEpoch: 1, EnrollmentRevision: 1, RoomInstructions: policy}, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = router.Close(context.Background()) })
	ready, release := make(chan struct{}), make(chan struct{})
	router.joinResultReady = func() { close(ready); <-release }
	type result struct {
		call *mcp.CallToolResult
		err  error
	}
	done := make(chan result, 1)
	go func() {
		call, _, callErr := router.joinResult(context.Background(), &mcp.CallToolRequest{}, claudeJoinInput{SessionID: testSessionID, IdempotencyKey: "join-race"})
		done <- result{call: call, err: callErr}
	}()
	<-ready
	room.selectSettings(replacement)
	close(release)
	got := <-done
	if got.err != nil {
		t.Fatal(got.err)
	}
	if !strings.HasPrefix(toolText(t, got.call), "[oversized result:") {
		t.Fatal("join result used replacement generation settings")
	}
	router.joinResultReady = nil
	next, _, err := router.joinResult(context.Background(), &mcp.CallToolRequest{}, claudeJoinInput{SessionID: testSessionID, IdempotencyKey: "join-race-next"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(toolText(t, next), "[oversized result:") {
		t.Fatal("next join result did not use replacement generation settings")
	}
}

func TestLeaveReceiptUsesServingSnapshot(t *testing.T) {
	chosen := settings.Defaults()
	chosen.MaxMessageBytes, chosen.MaxToolResultBytes, chosen.MaxMessageAttachments = 1024, 8192, 1
	room := &servingSettingsRoom{fakeRoom: byocRoom(), latest: chosen}
	connector, err := NewBYOCConnector(context.Background(), testSessionID, func(context.Context, string) (Room, error) { return room, nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connector.Close(context.Background()) })
	result, _, err := connector.leave(context.Background(), &mcp.CallToolRequest{}, connectorchat.LeaveInput{IdempotencyKey: "leave"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(toolText(t, result), "[oversized result:") {
		t.Fatal("leave used defaults instead of serving snapshot")
	}
}

func TestWorkerConversationUsesLateServingSnapshot(t *testing.T) {
	initial := settings.Defaults()
	served := initial
	served.MaxMessageBytes, served.MaxToolResultBytes, served.MaxMessageAttachments = 1024, 8192, 1
	room := &servingSettingsRoom{fakeRoom: byocRoom(), latest: initial, served: &served}
	connector, err := NewBYOCConnector(context.Background(), testSessionID, func(context.Context, string) (Room, error) { return room, nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connector.Close(context.Background()) })
	result, _, err := connector.roomAdmin(context.Background(), &mcp.CallToolRequest{}, connectorchat.ToolWorkerConversation, []byte(`{"binding_id":"bnd_worker","limit":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(toolText(t, result), `"too_large"`) {
		t.Fatal("worker read used pre-operation settings")
	}
}
