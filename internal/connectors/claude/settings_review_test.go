package claude

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/settings"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type servingSettingsRoom struct {
	*fakeRoom
	latest      settings.Settings
	served      *settings.Settings
	workerCalls int
}

type reconnectingSettingsRoom struct {
	*fakeRoom
	mu            sync.Mutex
	current       settings.Settings
	replacement   settings.Settings
	readyCalls    int
	snapshotCalls int
	historyCalls  int
	servedMax     int64
	leaveCalls    int
	ackCalls      int
}

func (*reconnectingSettingsRoom) OperationSettingsBound() {}
func (r *reconnectingSettingsRoom) PresentationSettings(context.Context) (settings.Settings, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.current, nil
}
func (r *reconnectingSettingsRoom) CommitReadySettings(context.Context) (settings.Settings, error) {
	r.mu.Lock()
	r.readyCalls++
	r.mu.Unlock()
	return settings.Settings{}, errors.New("Teamup agent session is disconnected")
}
func (r *reconnectingSettingsRoom) Snapshot(context.Context) (map[string]any, error) {
	r.mu.Lock()
	r.snapshotCalls++
	r.current = r.replacement
	r.mu.Unlock()
	return map[string]any{"through_sequence": 1, "members": []any{}}, nil
}
func (r *reconnectingSettingsRoom) History(ctx context.Context, _ connectorchat.HistoryRequest, _ bool) (map[string]any, error) {
	r.mu.Lock()
	r.historyCalls++
	served, _ := settings.NewSnapshot(r.current)
	r.servedMax = r.current.MaxToolResultBytes
	r.mu.Unlock()
	connectorchat.RecordOperationSettings(ctx, served)
	return map[string]any{"messages": []any{}, "has_more": false}, nil
}
func (r *reconnectingSettingsRoom) Leave(context.Context, connectorchat.LeaveInput) (map[string]any, error) {
	r.mu.Lock()
	r.leaveCalls++
	r.mu.Unlock()
	return nil, errors.New("Teamup agent session is disconnected")
}
func (r *reconnectingSettingsRoom) AcknowledgeEntries(context.Context, []string) (connectorchat.MailboxAcknowledgment, error) {
	r.mu.Lock()
	r.ackCalls++
	r.mu.Unlock()
	return connectorchat.MailboxAcknowledgment{}, errors.New("Teamup agent session is disconnected")
}

func TestForegroundHistoryLetsTheOperationReconnectAndServeReplacementSettings(t *testing.T) {
	replacement := settings.Defaults()
	replacement.MaxMessageBytes, replacement.MaxToolResultBytes, replacement.MaxMessageAttachments = 1024, 8192, 1
	replacement.LandMessageBytes = 512
	room := &reconnectingSettingsRoom{fakeRoom: byocRoom(), current: settings.Defaults(), replacement: replacement}
	factoryCalls := 0
	connector, err := NewBYOCConnector(context.Background(), testSessionID, func(context.Context, string) (Room, error) {
		factoryCalls++
		return room, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connector.Close(context.Background()) })
	result, _, err := connector.history(context.Background(), &mcp.CallToolRequest{}, connectorchat.HistoryRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if result == nil {
		t.Fatal("history returned no result")
	}
	room.mu.Lock()
	readyCalls, snapshotCalls, historyCalls, servedMax := room.readyCalls, room.snapshotCalls, room.historyCalls, room.servedMax
	room.mu.Unlock()
	if factoryCalls != 1 || readyCalls != 0 || snapshotCalls != 1 || historyCalls != 1 || servedMax != replacement.MaxToolResultBytes {
		t.Fatalf("calls: factory=%d premature_readiness=%d snapshot=%d history=%d served_max=%d", factoryCalls, readyCalls, snapshotCalls, historyCalls, servedMax)
	}
}

func TestStrictReadinessAndNonReplayExceptionsStayDisconnected(t *testing.T) {
	newRoom := func() *reconnectingSettingsRoom {
		return &reconnectingSettingsRoom{fakeRoom: byocRoom(), current: settings.Defaults(), replacement: settings.Defaults()}
	}
	t.Run("attach", func(t *testing.T) {
		room := newRoom()
		connector, err := NewBYOCConnector(context.Background(), testSessionID, func(context.Context, string) (Room, error) { return room, nil })
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = connector.Close(context.Background()) })
		if _, _, err := connector.attach(context.Background(), &mcp.CallToolRequest{}, attachInput{}); err == nil || !strings.Contains(err.Error(), "disconnected") {
			t.Fatalf("attach error = %v", err)
		}
		if room.readyCalls != 1 || room.snapshotCalls != 0 {
			t.Fatalf("attach calls: readiness=%d snapshot=%d", room.readyCalls, room.snapshotCalls)
		}
	})
	t.Run("join", func(t *testing.T) {
		room := newRoom()
		member := claudeRouterMember(testSessionID)
		room.attachment = connectorchat.Attachment{MemberID: member, AuthorityEpoch: 1, NativeSubject: testSessionID}
		router, err := NewRouter(context.Background(), testSessionID,
			func(context.Context, string) (Room, error) { return room, nil },
			func(context.Context, string, string) (localroom.JoinResult, error) {
				return localroom.JoinResult{Outcome: localroom.JoinEnrolled, MemberID: member, AuthorityEpoch: 1, EnrollmentRevision: 1}, nil
			})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = router.Close(context.Background()) })
		result, _, err := router.joinResult(context.Background(), &mcp.CallToolRequest{}, claudeJoinInput{SessionID: testSessionID, IdempotencyKey: "strict-disconnected"})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(toolText(t, result), "joined_offline") || room.readyCalls != 1 || room.snapshotCalls != 0 {
			t.Fatalf("join result=%q readiness=%d snapshot=%d", toolText(t, result), room.readyCalls, room.snapshotCalls)
		}
	})
	t.Run("leave", func(t *testing.T) {
		room := newRoom()
		connector, _ := NewBYOCConnector(context.Background(), testSessionID, func(context.Context, string) (Room, error) { return room, nil })
		t.Cleanup(func() { _ = connector.Close(context.Background()) })
		if _, _, err := connector.leave(context.Background(), &mcp.CallToolRequest{}, connectorchat.LeaveInput{IdempotencyKey: "leave-disconnected"}); err == nil {
			t.Fatal("leave succeeded on disconnected session")
		}
		if room.readyCalls != 0 || room.leaveCalls != 1 {
			t.Fatalf("leave calls: readiness=%d operation=%d", room.readyCalls, room.leaveCalls)
		}
	})
	t.Run("acknowledge", func(t *testing.T) {
		room := newRoom()
		connector, _ := NewBYOCConnector(context.Background(), testSessionID, func(context.Context, string) (Room, error) { return room, nil })
		t.Cleanup(func() { _ = connector.Close(context.Background()) })
		messageID, _ := identity.Generate("msg")
		if _, _, err := connector.acknowledge(context.Background(), &mcp.CallToolRequest{}, connectorchat.AcknowledgeEntriesInput{IDs: []string{messageID}}); err == nil {
			t.Fatal("acknowledge succeeded on disconnected session")
		}
		if room.readyCalls != 0 || room.ackCalls != 1 || room.snapshotCalls != 0 {
			t.Fatalf("ack calls: readiness=%d operation=%d snapshot=%d", room.readyCalls, room.ackCalls, room.snapshotCalls)
		}
	})
}

type joinRaceSettingsRoom struct {
	*fakeRoom
	mu             sync.RWMutex
	selected       settings.Settings
	enterReady     chan struct{}
	releaseReady   chan struct{}
	readyCaptured  chan struct{}
	releaseCapture chan struct{}
	readyCalls     int
}

func (r *joinRaceSettingsRoom) PresentationSettings(context.Context) (settings.Settings, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.selected, nil
}

func (r *joinRaceSettingsRoom) CommitReadySettings(context.Context) (settings.Settings, error) {
	if r.enterReady != nil {
		close(r.enterReady)
		<-r.releaseReady
	}
	r.mu.RLock()
	selected := r.selected
	r.mu.RUnlock()
	r.mu.Lock()
	r.readyCalls++
	r.mu.Unlock()
	if r.readyCaptured != nil {
		close(r.readyCaptured)
		<-r.releaseCapture
	}
	return selected, nil
}

func (r *joinRaceSettingsRoom) selectSettings(value settings.Settings) {
	r.mu.Lock()
	r.selected = value
	r.mu.Unlock()
}

func (r *joinRaceSettingsRoom) readinessCalls() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.readyCalls
}

func (*servingSettingsRoom) OperationSettingsBound() {}
func (r *servingSettingsRoom) PresentationSettings(context.Context) (settings.Settings, error) {
	return r.latest, nil
}

func (r *servingSettingsRoom) CommitReadySettings(context.Context) (settings.Settings, error) {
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
	chosen.LandMessageBytes = 512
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
	chosen.LandMessageBytes = 512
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
	served.LandMessageBytes = 512
	replacement := settings.Defaults()
	policy := claudeTestPolicy(4, strings.Repeat("p", 9000))
	member := claudeRouterMember(testSessionID)
	room := &joinRaceSettingsRoom{fakeRoom: byocRoom(), selected: served}
	room.attachment = connectorchat.Attachment{MemberID: member, AuthorityEpoch: 1, NativeSubject: testSessionID}
	room.policy = policy
	joins := 0
	factoryCalls := 0
	router, err := NewRouter(context.Background(), testSessionID,
		func(context.Context, string) (Room, error) { factoryCalls++; return room, nil },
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
	if joins != 2 || factoryCalls != 1 || room.readinessCalls() != 2 {
		t.Fatalf("join side effects changed: enroll=%d factory=%d readiness=%d", joins, factoryCalls, room.readinessCalls())
	}
}

func TestJoinResultKeepsSnapshotAcrossActiveRoomReplacement(t *testing.T) {
	served := settings.Defaults()
	served.MaxMessageBytes, served.MaxToolResultBytes, served.MaxMessageAttachments = 1024, 8192, 1
	served.LandMessageBytes = 512
	policy := claudeTestPolicy(7, strings.Repeat("p", 9000))
	member := claudeRouterMember(testSessionID)
	firstRoom := &joinRaceSettingsRoom{fakeRoom: byocRoom(), selected: served}
	firstRoom.attachment = connectorchat.Attachment{MemberID: member, AuthorityEpoch: 1, NativeSubject: testSessionID}
	firstRoom.policy = policy
	replacementRoom := &joinRaceSettingsRoom{fakeRoom: byocRoom(), selected: settings.Defaults()}
	replacementRoom.attachment = firstRoom.attachment
	router, err := NewRouter(context.Background(), testSessionID,
		func(context.Context, string) (Room, error) { return firstRoom, nil },
		func(context.Context, string, string) (localroom.JoinResult, error) {
			return localroom.JoinResult{Outcome: localroom.JoinEnrolled, MemberID: member, AuthorityEpoch: 1, EnrollmentRevision: 1, RoomInstructions: policy}, nil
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
		call, _, callErr := router.joinResult(context.Background(), &mcp.CallToolRequest{}, claudeJoinInput{SessionID: testSessionID, IdempotencyKey: "join-active-replacement"})
		done <- result{call: call, err: callErr}
	}()
	<-ready
	replacement, err := NewBYOCConnector(context.Background(), testSessionID, func(context.Context, string) (Room, error) { return replacementRoom, nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = replacement.Close(context.Background()) })
	if _, err := replacement.readyBYOC(); err != nil {
		t.Fatal(err)
	}
	router.mu.Lock()
	firstConnector := router.active
	router.active = replacement
	router.mu.Unlock()
	t.Cleanup(func() { _ = firstConnector.Close(context.Background()) })
	close(release)
	got := <-done
	if got.err != nil {
		t.Fatal(got.err)
	}
	if !strings.HasPrefix(toolText(t, got.call), "[oversized result:") {
		t.Fatal("join result used replacement active room settings")
	}
}

func TestJoinResultUsesReplacementCommittedBeforeReadinessPoint(t *testing.T) {
	served := settings.Defaults()
	served.MaxMessageBytes, served.MaxToolResultBytes, served.MaxMessageAttachments = 1024, 8192, 1
	served.LandMessageBytes = 512
	replacement := settings.Defaults()
	policy := claudeTestPolicy(5, strings.Repeat("p", 9000))
	member := claudeRouterMember(testSessionID)
	room := &joinRaceSettingsRoom{fakeRoom: byocRoom(), selected: served,
		enterReady: make(chan struct{}), releaseReady: make(chan struct{})}
	room.attachment = connectorchat.Attachment{MemberID: member, AuthorityEpoch: 1, NativeSubject: testSessionID}
	room.policy = policy
	enrollCalls, factoryCalls := 0, 0
	router, err := NewRouter(context.Background(), testSessionID,
		func(context.Context, string) (Room, error) { factoryCalls++; return room, nil },
		func(context.Context, string, string) (localroom.JoinResult, error) {
			enrollCalls++
			return localroom.JoinResult{Outcome: localroom.JoinEnrolled, MemberID: member, AuthorityEpoch: 1, EnrollmentRevision: 1, RoomInstructions: policy}, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = router.Close(context.Background()) })
	type result struct {
		call *mcp.CallToolResult
		err  error
	}
	done := make(chan result, 1)
	go func() {
		call, _, callErr := router.joinResult(context.Background(), &mcp.CallToolRequest{}, claudeJoinInput{SessionID: testSessionID, IdempotencyKey: "join-pre-capture"})
		done <- result{call: call, err: callErr}
	}()
	<-room.enterReady
	room.selectSettings(replacement)
	close(room.releaseReady)
	got := <-done
	if got.err != nil {
		t.Fatal(got.err)
	}
	if strings.HasPrefix(toolText(t, got.call), "[oversized result:") {
		t.Fatal("join result did not use replacement committed before readiness point")
	}
	if enrollCalls != 1 || factoryCalls != 1 || room.readinessCalls() != 1 {
		t.Fatalf("join side effects changed: enroll=%d factory=%d readiness=%d", enrollCalls, factoryCalls, room.readinessCalls())
	}
}

func TestJoinResultKeepsSnapshotAfterReadinessPoint(t *testing.T) {
	served := settings.Defaults()
	served.MaxMessageBytes, served.MaxToolResultBytes, served.MaxMessageAttachments = 1024, 8192, 1
	served.LandMessageBytes = 512
	replacement := settings.Defaults()
	policy := claudeTestPolicy(6, strings.Repeat("p", 9000))
	member := claudeRouterMember(testSessionID)
	room := &joinRaceSettingsRoom{fakeRoom: byocRoom(), selected: served,
		readyCaptured: make(chan struct{}), releaseCapture: make(chan struct{})}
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
	type result struct {
		call *mcp.CallToolResult
		err  error
	}
	done := make(chan result, 1)
	go func() {
		call, _, callErr := router.joinResult(context.Background(), &mcp.CallToolRequest{}, claudeJoinInput{SessionID: testSessionID, IdempotencyKey: "join-at-capture"})
		done <- result{call: call, err: callErr}
	}()
	<-room.readyCaptured
	room.selectSettings(replacement)
	close(room.releaseCapture)
	got := <-done
	if got.err != nil {
		t.Fatal(got.err)
	}
	if !strings.HasPrefix(toolText(t, got.call), "[oversized result:") {
		t.Fatal("join result changed after readiness captured its generation")
	}
}

func TestLeaveReceiptUsesServingSnapshot(t *testing.T) {
	chosen := settings.Defaults()
	chosen.MaxMessageBytes, chosen.MaxToolResultBytes, chosen.MaxMessageAttachments = 1024, 8192, 1
	chosen.LandMessageBytes = 512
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
	served.LandMessageBytes = 512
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
