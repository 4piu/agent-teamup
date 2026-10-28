package localroom

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
)

func agentBootstrapAnswer(protocol string) string {
	return `{"room_instructions":` + roomPolicyFixtureJSON + `,"session_handle":"ses_too_old",` + protocol +
		`"member":{"id":"mem_00000000000000000000000000","authority_epoch":1},"channel_ids":[],"instructions":[],"session":{"id":"ses_1"}}`
}

// A room below this client's minimum is refused locally. The session the room
// just issued is closed, the refusal is terminal, and nothing is retried.
func TestBootstrapRefusesARoomBelowTheClientMinimumAndClosesItsSession(t *testing.T) {
	server := &fakeServer{answer: func(r *http.Request, _ string) (*http.Response, error) {
		if r.Method == http.MethodDelete {
			return responseWith(http.StatusNoContent, ""), nil
		}
		return responseWith(http.StatusCreated, agentBootstrapAnswer(`"connector_protocol":0,"min_connector_protocol":1,`)), nil
	}}
	room := &Room{options: testOptions(), connectSession: func(context.Context, Options) (*http.Client, error) { return server.client(), nil }}
	client, _, err := room.bootstrap(context.Background())
	if client != nil || !errors.Is(err, ErrRoomNeedsUpdate) {
		t.Fatalf("client=%v err=%v, want the room-needs-update refusal", client, err)
	}
	if err.Error() != "This app needs a newer Teamup room. Update Teamup in this project to continue." {
		t.Fatalf("user line = %q", err.Error())
	}
	if server.count("POST /v1/sessions/agent") != 1 || server.count("DELETE /v1/session ses_too_old") != 1 && server.count("DELETE /v1/session") != 1 {
		t.Fatalf("requests = %v, want one bootstrap and one close of the issued session", server.seen())
	}
	if cause := terminalCause(err); cause == nil || !errors.Is(cause, ErrRoomNeedsUpdate) {
		t.Fatalf("terminalCause = %v, want a terminal cause", cause)
	}
	if reconnectable(err) {
		t.Fatal("a too-old room must not be reconnected to")
	}
}

// A room that predates the field answers without connector_protocol: that is
// protocol 1 and is accepted.
func TestBootstrapAcceptsARoomWithoutAProtocolFieldAsProtocolOne(t *testing.T) {
	server := &fakeServer{answer: func(r *http.Request, _ string) (*http.Response, error) {
		return responseWith(http.StatusCreated, agentBootstrapAnswer("")), nil
	}}
	room := &Room{options: testOptions(), connectSession: func(context.Context, Options) (*http.Client, error) { return server.client(), nil }}
	client, response, err := room.bootstrap(context.Background())
	if err != nil || client == nil || response.SessionHandle != "ses_too_old" {
		t.Fatalf("client=%v response=%+v err=%v", client, response, err)
	}
}

// The join route issues no session. The refusal comes after the room recorded
// the join, so the member stays enrolled; the client sends one request only.
func TestEnrollRefusesARoomBelowTheClientMinimumAfterTheJoin(t *testing.T) {
	server := &fakeServer{answer: func(*http.Request, string) (*http.Response, error) {
		return responseWith(http.StatusOK, `{"connector_protocol":0,"min_connector_protocol":1,"room_instructions":`+roomPolicyFixtureJSON+`,"outcome":"enrolled","replayed":false,"member":{"authority_epoch":1,"id":"mem_joined"},"enrollment_revision":1}`), nil
	}}
	useConnect(t, func(context.Context, Options) (*http.Client, error) { return server.client(), nil })
	_, err := Enroll(context.Background(), testOptions(), "join-too-old")
	if !errors.Is(err, ErrRoomNeedsUpdate) {
		t.Fatalf("Enroll err = %v, want the room-needs-update refusal", err)
	}
	if seen := server.seen(); len(seen) != 1 || !strings.HasPrefix(seen[0], "POST /v1/sessions/agent:join") {
		t.Fatalf("requests = %v, want exactly one join and no close", seen)
	}
	var body map[string]any
	if json.Unmarshal([]byte(server.bodies["POST /v1/sessions/agent:join"]), &body) != nil || body["idempotency_key"] != "join-too-old" {
		t.Fatalf("join body = %v", body)
	}
}
