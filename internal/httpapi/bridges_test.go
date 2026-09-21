package httpapi

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/session"
)

type fixtureServiceAuthentication struct {
	manager     *session.Manager
	pluginID    string
	serviceID   string
	revision    int64
	permissions map[plugins.Permission]bool
}

func (auth *fixtureServiceAuthentication) AuthenticateService(_ context.Context, credential session.Credential, required plugins.Permission) (plugins.ServiceSession, error) {
	snapshot, err := auth.manager.Authenticate(credential)
	if err != nil {
		return plugins.ServiceSession{}, err
	}
	return auth.project(snapshot, required)
}

func (auth *fixtureServiceAuthentication) LookupService(_ context.Context, credential session.Credential, required plugins.Permission) (plugins.ServiceSession, error) {
	snapshot, err := auth.manager.Lookup(credential)
	if err != nil {
		return plugins.ServiceSession{}, err
	}
	return auth.project(snapshot, required)
}

func (auth *fixtureServiceAuthentication) project(snapshot session.Session, required plugins.Permission) (plugins.ServiceSession, error) {
	if snapshot.Role != session.RoleService || snapshot.ActingServiceID != auth.serviceID {
		return plugins.ServiceSession{}, plugins.ErrServiceSessionFence
	}
	if required != "" && !auth.permissions[required] {
		return plugins.ServiceSession{}, plugins.ErrEnablementForbidden
	}
	permissions := make([]plugins.Permission, 0, len(auth.permissions))
	for permission, enabled := range auth.permissions {
		if enabled {
			permissions = append(permissions, permission)
		}
	}
	return plugins.ServiceSession{Session: snapshot, PluginID: auth.pluginID, ServiceID: auth.serviceID,
		EnablementRevision: auth.revision, Permissions: permissions}, nil
}

func installHTTPBridgeFixture(t *testing.T, fixture *apiFixture, permissions ...plugins.Permission) (string, *fixtureServiceAuthentication) {
	t.Helper()
	manager, err := session.NewManager("instance-http-test", session.Config{})
	if err != nil {
		t.Fatal(err)
	}
	issued, err := manager.Issue(session.IssueRequest{Role: session.RoleService, ActingServiceID: fixtureServiceID})
	if err != nil {
		t.Fatal(err)
	}
	auth := &fixtureServiceAuthentication{manager: manager, pluginID: "fixture.bridge", serviceID: fixtureServiceID,
		revision: 1, permissions: map[plugins.Permission]bool{}}
	for _, permission := range permissions {
		auth.permissions[permission] = true
	}
	fixture.server.serviceAuthentication = auth
	now := time.Now().UTC().UnixMicro()
	mustExec := func(query string, args ...any) {
		t.Helper()
		if _, err := fixture.store.DB().Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	mustExec(`INSERT INTO plugin_enablements(
plugin_id, component_kind, service_id, enabled, startup_mode,
approved_registration_path, approved_registration_revision, revision,
created_at_us, updated_at_us)
VALUES('fixture.bridge', 'service', ?, 1, 'manual', '/fixture/plugin.json', 1, 1, ?, ?)`, fixtureServiceID, now, now)
	for _, permission := range permissions {
		mustExec("INSERT INTO plugin_enablement_permissions(plugin_id, permission) VALUES('fixture.bridge', ?)", permission)
	}
	mustExec(`INSERT INTO plugin_service_sessions(
session_id, service_id, enablement_revision, server_instance_id, status,
issued_at_us, last_renewed_at_us, expires_at_us)
VALUES(?, ?, 1, 'instance-http-test', 'active', ?, ?, ?)`, issued.Session.ID, fixtureServiceID,
		issued.Session.IssuedAt.UnixMicro(), issued.Session.LastRenewedAt.UnixMicro(), issued.Session.ExpiresAt.UnixMicro())
	mustExec("INSERT INTO plugin_service_current_sessions(service_id, session_id) VALUES(?, ?)", fixtureServiceID, issued.Session.ID)
	for _, permission := range permissions {
		mustExec("INSERT INTO plugin_service_session_permissions(session_id, permission) VALUES(?, ?)", issued.Session.ID, permission)
	}
	return issued.Handle.Value(), auth
}

func TestServiceRoomReadUsesExactRouteMatrix(t *testing.T) {
	fixture := newAPIFixture(t, nil)
	handle, _ := installHTTPBridgeFixture(t, fixture, plugins.PermissionRoomRead)
	operator, humanID := bootstrapOperator(t, fixture, true)
	channels := fixture.request(http.MethodGet, "/v1/channels", "", operator, nil)
	var channelList struct {
		Channels []channelDocument `json:"channels"`
	}
	decodeResponse(t, channels, &channelList)
	globalID := channelList.Channels[0].ID

	snapshotResponse := fixture.request(http.MethodGet, "/v1/snapshot", "", handle, nil)
	if snapshotResponse.Code != http.StatusOK {
		t.Fatalf("room.read snapshot status=%d body=%s", snapshotResponse.Code, snapshotResponse.Body.String())
	}
	var snapshot snapshotDocument
	decodeResponse(t, snapshotResponse, &snapshot)
	if snapshot.Caller.Role != string(session.RoleService) || snapshot.Caller.ServiceID != fixtureServiceID || snapshot.Caller.MemberID != "" {
		t.Fatalf("service snapshot caller = %#v", snapshot.Caller)
	}

	for _, path := range []string{
		"/v1/project", "/v1/members", "/v1/members/" + humanID,
		"/v1/channels", "/v1/channels/" + globalID, "/v1/channels/" + globalID + "/cohort",
		"/v1/channels/" + globalID + "/instructions", "/v1/messages", "/v1/deliveries",
	} {
		response := fixture.request(http.MethodGet, path, "", handle, nil)
		if response.Code != http.StatusOK && !(response.Code == http.StatusNotFound && path == "/v1/channels/"+globalID+"/instructions") {
			t.Fatalf("room.read GET %s status=%d body=%s", path, response.Code, response.Body.String())
		}
	}
	for _, request := range []struct{ method, path, body string }{
		{http.MethodPost, "/v1/messages", `{}`},
		{http.MethodGet, "/v1/members/" + humanID + "/inbox", ""},
		{http.MethodGet, "/v1/members/" + humanID + "/inbox-cursor", ""},
		{http.MethodGet, "/v1/plugins", ""},
		{http.MethodGet, "/v1/services", ""},
		{http.MethodPost, "/v1/bridge/messages", `{}`},
	} {
		response := fixture.request(request.method, request.path, request.body, handle, nil)
		if response.Code != http.StatusUnauthorized && response.Code != http.StatusForbidden {
			t.Fatalf("room.read reached %s %s: status=%d body=%s", request.method, request.path, response.Code, response.Body.String())
		}
	}
}

func TestServiceBridgePermissionsAreIndependent(t *testing.T) {
	fixture := newAPIFixture(t, nil)
	handle, _ := installHTTPBridgeFixture(t, fixture, plugins.PermissionBridgeMessages)
	if response := fixture.request(http.MethodGet, "/v1/members", "", handle, nil); response.Code != http.StatusForbidden {
		t.Fatalf("bridge.messages implied room.read: status=%d body=%s", response.Code, response.Body.String())
	}
	if response := fixture.request(http.MethodGet, "/v1/events?after_sequence=0", "", handle,
		map[string]string{"Accept": "text/event-stream"}); response.Code != http.StatusForbidden {
		t.Fatalf("bridge.messages implied events.read: status=%d body=%s", response.Code, response.Body.String())
	}

	readOnly := newAPIFixture(t, nil)
	readHandle, _ := installHTTPBridgeFixture(t, readOnly, plugins.PermissionRoomRead)
	if response := readOnly.request(http.MethodPost, "/v1/bridge/messages", `{}`, readHandle, nil); response.Code != http.StatusForbidden {
		t.Fatalf("room.read implied bridge.messages: status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestBridgeMessageHTTPStrictAttributionAndReplay(t *testing.T) {
	fixture := newAPIFixture(t, nil)
	handle, _ := installHTTPBridgeFixture(t, fixture, plugins.PermissionBridgeMessages)
	operator, humanID := bootstrapOperator(t, fixture, true)
	channels := fixture.request(http.MethodGet, "/v1/channels", "", operator, nil)
	var channelList struct {
		Channels []channelDocument `json:"channels"`
	}
	decodeResponse(t, channels, &channelList)
	body := fmt.Sprintf(`{"channel_id":%q,"recipient_member_ids":[%q],"importance":"normal","content":{"format":"text/plain","text":"remote"},"external_actor":{"external_system":"discord","external_actor_ref":"owner-1"}}`, channelList.Channels[0].ID, humanID)
	headers := map[string]string{"Idempotency-Key": "discord-1"}
	created := fixture.request(http.MethodPost, "/v1/bridge/messages", body, handle, headers)
	if created.Code != http.StatusCreated {
		t.Fatalf("bridge create status=%d body=%s", created.Code, created.Body.String())
	}
	var response struct {
		Message  messageDocument `json:"message"`
		Replayed bool            `json:"idempotency_replayed"`
	}
	decodeResponse(t, created, &response)
	if response.Message.SenderMemberID != humanID || response.Message.Source == nil ||
		response.Message.Source.ServiceID != fixtureServiceID || response.Message.Source.ExternalActorRef != "owner-1" {
		t.Fatalf("bridge response = %#v", response)
	}
	replay := fixture.request(http.MethodPost, "/v1/bridge/messages", body, handle, headers)
	if replay.Code != http.StatusOK {
		t.Fatalf("bridge replay status=%d body=%s", replay.Code, replay.Body.String())
	}
	decodeResponse(t, replay, &response)
	if !response.Replayed {
		t.Fatalf("bridge replay response = %#v", response)
	}
	for _, malformed := range []string{
		`{}`,
		body[:len(body)-1] + `,"sender_member_id":"` + humanID + `"}`,
		body[:len(body)-1] + `,"unknown":true}`,
	} {
		failed := fixture.request(http.MethodPost, "/v1/bridge/messages", malformed, handle,
			map[string]string{"Idempotency-Key": "malformed"})
		if failed.Code != http.StatusBadRequest {
			t.Fatalf("malformed bridge body status=%d body=%s", failed.Code, failed.Body.String())
		}
	}
}

func TestServiceEventStreamDoesNotRenewOrCreateMemberPresence(t *testing.T) {
	fixture := newAPIFixture(t, nil)
	handle, auth := installHTTPBridgeFixture(t, fixture, plugins.PermissionEventsRead)
	fixture.server.sseKeepalive = 10 * time.Millisecond
	beforeSessions := queryHTTPCount(t, fixture, "SELECT count(*) FROM logical_sessions")

	httpServer := httptest.NewServer(fixture.handler)
	defer httpServer.Close()
	request, err := http.NewRequest(http.MethodGet, httpServer.URL+"/v1/events?after_sequence=0", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", session.AuthorizationScheme+" "+handle)
	request.Header.Set("Accept", "text/event-stream")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	request = request.WithContext(ctx)
	response, err := httpServer.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(response.Body)
	_ = readSSEEvent(t, reader)
	afterInitial, err := auth.manager.Lookup(mustCredential(t, handle))
	if err != nil {
		t.Fatal(err)
	}
	_ = readSSEEvent(t, reader) // durable rows or keepalive; neither may renew.
	afterBytes, err := auth.manager.Lookup(mustCredential(t, handle))
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	_ = response.Body.Close()
	if !afterBytes.LastRenewedAt.Equal(afterInitial.LastRenewedAt) || !afterBytes.ExpiresAt.Equal(afterInitial.ExpiresAt) {
		t.Fatalf("SSE renewed service: initial=%#v after=%#v", afterInitial, afterBytes)
	}
	if got := queryHTTPCount(t, fixture, "SELECT count(*) FROM logical_sessions"); got != beforeSessions {
		t.Fatalf("service SSE changed room session count from %d to %d", beforeSessions, got)
	}
}

func TestRoomEventStreamCapacityErrorIsNotMaskedByServiceFallback(t *testing.T) {
	fixture := newAPIFixture(t, nil)
	_, _ = installHTTPBridgeFixture(t, fixture, plugins.PermissionEventsRead)
	roomHandle, _ := bootstrapOperator(t, fixture, true)
	snapshotResponse := fixture.request(http.MethodGet, "/v1/snapshot", "", roomHandle, nil)
	var snapshot snapshotDocument
	decodeResponse(t, snapshotResponse, &snapshot)

	httpServer := httptest.NewServer(fixture.handler)
	defer httpServer.Close()
	open := func() *http.Response {
		request, err := http.NewRequest(http.MethodGet,
			fmt.Sprintf("%s/v1/events?after_sequence=%d", httpServer.URL, snapshot.ThroughSequence), nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", session.AuthorizationScheme+" "+roomHandle)
		request.Header.Set("Accept", "text/event-stream")
		response, err := httpServer.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		return response
	}
	var streams []*http.Response
	defer func() {
		for _, response := range streams {
			_ = response.Body.Close()
		}
	}()
	for index := 0; index < chat.DefaultMaxSessionStreams; index++ {
		response := open()
		streams = append(streams, response)
		if response.StatusCode != http.StatusOK {
			t.Fatalf("room stream %d status=%d", index, response.StatusCode)
		}
	}
	overflow := open()
	defer overflow.Body.Close()
	if overflow.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("overflow room stream status=%d, want %d", overflow.StatusCode, http.StatusTooManyRequests)
	}
}

func TestRoomReadFenceErrorIsNotMaskedByServiceFallback(t *testing.T) {
	fixture := newAPIFixture(t, AgentBootstrapPolicyFunc(func(context.Context, AgentBootstrapRequest) error { return nil }))
	_, _ = installHTTPBridgeFixture(t, fixture, plugins.PermissionRoomRead)
	agentHandle, agentID := bootstrapTestAgent(t, fixture, "room-read-fence")
	if _, err := fixture.store.DB().Exec(
		"UPDATE agent_members SET current_session_id = NULL WHERE member_id = ?", agentID,
	); err != nil {
		t.Fatal(err)
	}

	response := fixture.request(http.MethodGet, "/v1/members", "", agentHandle, nil)
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), `"code":"stale_session"`) {
		t.Fatalf("fenced room read status=%d body=%s", response.Code, response.Body.String())
	}
}

func mustCredential(t *testing.T, handle string) session.Credential {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.Header.Set("Authorization", session.AuthorizationScheme+" "+handle)
	credential, err := session.ParseAuthorizationHeader(request.Header)
	if err != nil {
		t.Fatal(err)
	}
	return credential
}

func queryHTTPCount(t *testing.T, fixture *apiFixture, query string) int {
	t.Helper()
	var count int
	if err := fixture.store.DB().QueryRow(query).Scan(&count); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	return count
}
