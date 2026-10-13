package localroom

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

// A room-administration write is one exchange: a lost response is never
// replayed through a reattach (a write that went through would come back as
// a false conflict) and is reported as an unknown outcome.
func TestRoomAdminIsOneExchangeAndALostResponseIsUncertain(t *testing.T) {
	calls := 0
	room := testRoom(&http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/project" {
			return responseWith(200, `{"project_id":"prj_test"}`), nil
		}
		if r.Method != http.MethodPost || r.URL.Path != "/v1/channels/chn_a:archive" || r.Header.Get("Authorization") != "TeamupSession ses_test" {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		calls++
		return nil, io.ErrUnexpectedEOF
	})})
	room.connectSession = func(context.Context, Options) (*http.Client, error) {
		t.Fatal("room administration retried through reconnect")
		return nil, nil
	}
	_, err := connectorchat.ExecuteRoomAdmin(context.Background(), room, connectorchat.ToolArchiveChannel, []byte(`{"channel_id":"chn_a","expected_revision":1}`))
	if calls != 1 || !errors.Is(err, io.ErrUnexpectedEOF) || !strings.Contains(err.Error(), "outcome unknown") {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
}

func TestRoomAdminKeepsTheCreateStatus(t *testing.T) {
	for status, want := range map[int]string{201: "created", 200: "replayed"} {
		room := testRoom(&http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.Method == http.MethodGet && r.URL.Path == "/v1/project" {
				return responseWith(200, `{"project_id":"prj_test"}`), nil
			}
			if r.Header.Get("Idempotency-Key") != "k1" {
				t.Fatalf("key = %q", r.Header.Get("Idempotency-Key"))
			}
			return responseWith(status, `{"id":"chn_new","name":"ops","revision":1}`), nil
		})})
		receipt, err := connectorchat.ExecuteRoomAdmin(context.Background(), room, connectorchat.ToolCreateChannel, []byte(`{"idempotency_key":"k1","name":"ops"}`))
		encoded, _ := json.Marshal(receipt)
		if err != nil || receipt["result"] != want {
			t.Fatalf("status %d: %s %v", status, encoded, err)
		}
	}
}
