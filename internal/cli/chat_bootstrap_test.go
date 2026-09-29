package cli

import (
	"context"
	"errors"
	"net/http"
	"testing"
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
