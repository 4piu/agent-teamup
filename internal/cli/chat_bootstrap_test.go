package cli

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectorprotocol"
)

func TestChatBootstrapRetriesOnlyDefiniteServerStopping(t *testing.T) {
	stopping := &sequenceTransport{steps: []transportStep{{
		status: http.StatusServiceUnavailable,
		body:   `{"error":{"code":"server_stopping","message":"server is not ready"}}`,
	}}}
	ready := &sequenceTransport{steps: []transportStep{{
		status: http.StatusCreated,
		body:   `{"session_handle":"new-handle","session":{"expires_at":"2030-01-01T00:00:00Z"}}`,
	}}}
	acquisitions := 0
	client, session, err := bootstrapChatClient(context.Background(), true, func(context.Context) (*chatAPIClient, error) {
		acquisitions++
		if acquisitions == 1 {
			return &chatAPIClient{http: &http.Client{Transport: stopping}}, nil
		}
		return &chatAPIClient{http: &http.Client{Transport: ready}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	client.close()
	if acquisitions != 2 || stopping.calls != 1 || ready.calls != 1 || session.Handle != "new-handle" {
		t.Fatalf("acquisitions=%d stopping=%d ready=%d session=%#v", acquisitions, stopping.calls, ready.calls, session)
	}

	// A lost response could conceal a successful bootstrap, so it is never
	// retried as though the server had definitely refused it.
	transport := &recordingTransport{}
	acquisitions = 0
	_, _, err = bootstrapChatClient(context.Background(), true, func(context.Context) (*chatAPIClient, error) {
		acquisitions++
		return &chatAPIClient{http: &http.Client{Transport: transport}}, nil
	})
	if !errors.Is(err, errLocalAPITransport) || acquisitions != 1 || transport.calls != 1 {
		t.Fatalf("ambiguous bootstrap err=%v acquisitions=%d requests=%d", err, acquisitions, transport.calls)
	}
}

type authRecordingTransport struct {
	steps []transportStep
	calls int
	rows  []string
}

func (transport *authRecordingTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	transport.rows = append(transport.rows, request.Method+" "+request.URL.Path+" "+request.Header.Get("Authorization"))
	step := transport.steps[transport.calls]
	transport.calls++
	return &http.Response{StatusCode: step.status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(step.body))}, nil
}

// A room below the client's minimum is refused locally: the session the room
// just issued is closed, the user line carries no numbers, and the bootstrap is
// not retried.
func TestChatBootstrapClosesTheSessionOfARoomThatIsTooOld(t *testing.T) {
	transport := &authRecordingTransport{steps: []transportStep{
		{status: http.StatusCreated, body: `{"session_handle":"too-old-handle","connector_protocol":0,"min_connector_protocol":1,"session":{"expires_at":"2030-01-01T00:00:00Z"}}`},
		{status: http.StatusNoContent},
	}}
	acquisitions := 0
	_, _, err := bootstrapChatClient(context.Background(), true, func(context.Context) (*chatAPIClient, error) {
		acquisitions++
		return &chatAPIClient{http: &http.Client{Transport: transport}}, nil
	})
	var tooOld *connectorprotocol.RoomTooOldError
	if !errors.As(err, &tooOld) || err.Error() != "This app needs a newer Teamup room. Update Teamup in this project to continue." {
		t.Fatalf("err = %v, want the room-too-old refusal", err)
	}
	if acquisitions != 1 || transport.calls != 2 ||
		!strings.HasPrefix(transport.rows[0], "POST /v1/sessions/operator") ||
		transport.rows[1] != "DELETE /v1/session TeamupSession too-old-handle" {
		t.Fatalf("acquisitions=%d rows=%q, want one POST then a DELETE of the issued handle", acquisitions, transport.rows)
	}
}

// A room that predates the field answers without connector_protocol, and that
// means protocol 1: nothing is refused.
func TestChatBootstrapReadsAMissingRoomProtocolAsOne(t *testing.T) {
	transport := &authRecordingTransport{steps: []transportStep{
		{status: http.StatusCreated, body: `{"session_handle":"old-room-handle","session":{"expires_at":"2030-01-01T00:00:00Z"}}`},
	}}
	client, session, err := bootstrapChatClient(context.Background(), true, func(context.Context) (*chatAPIClient, error) {
		return &chatAPIClient{http: &http.Client{Transport: transport}}, nil
	})
	if err != nil || session.Handle != "old-room-handle" || transport.calls != 1 {
		t.Fatalf("err=%v session=%#v calls=%d", err, session, transport.calls)
	}
	client.close()
}

func TestChatRuntimeErrorGivesTheRoomTooOldNumbersOnlyAsDetail(t *testing.T) {
	err := &connectorprotocol.RoomTooOldError{Room: 0, Minimum: 2}
	var text strings.Builder
	if code := chatRuntimeError(&text, false, err); code != ExitFailure {
		t.Fatalf("exit = %d", code)
	}
	lines := strings.Split(strings.TrimSpace(text.String()), "\n")
	if len(lines) != 2 || lines[0] != "teamup: "+err.Error() || strings.ContainsAny(lines[0], "0123456789") ||
		!strings.Contains(lines[1], "detail:") || !strings.Contains(lines[1], err.Diagnostic()) {
		t.Fatalf("stderr = %q, want the user line and a separate detail line", text.String())
	}
}
