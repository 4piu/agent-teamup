package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

const promptSession = "ses_eb3d81956ffejockKCkO9LElzH"
const promptID = "msg_00000000000000000000000004"

func promptController(t *testing.T, handler http.HandlerFunc) *Controller {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	base, _ := url.Parse(server.URL)
	return &Controller{baseURL: base, password: "secret", client: &http.Client{Timeout: time.Second}}
}

// The manager chooses the message ID; the request is a queued, waking user
// message, and the server's item must be that message.
func TestPromptQueuesWithoutSupplyingANativeID(t *testing.T) {
	var body map[string]any
	var path string
	controller := promptController(t, func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		if user, password, ok := r.BasicAuth(); !ok || user != "opencode" || password != "secret" || r.Method != http.MethodPost {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, _ = w.Write([]byte(`{"data":{"id":"` + promptID + `","sessionID":"` + promptSession + `","time":{"created":1},"type":"user","payload":{"text":"hi"},"delivery":"queue"}}`))
	})
	if err := controller.Prompt(context.Background(), promptSession, "hello"); err != nil {
		t.Fatal(err)
	}
	if path != "/api/session/"+promptSession+"/prompt" || body["id"] != nil || body["text"] != "hello" || body["delivery"] != "queue" || body["resume"] != true || len(body) != 3 {
		t.Fatalf("path=%q body=%v", path, body)
	}
}

func TestPromptClassifiesRefusalsAndUncertainFailures(t *testing.T) {
	for name, tc := range map[string]struct {
		handler  http.HandlerFunc
		definite bool
	}{
		"4xx is a definite refusal": {func(w http.ResponseWriter, r *http.Request) { http.Error(w, "bad", http.StatusBadRequest) }, true},
		"5xx is uncertain":          {func(w http.ResponseWriter, r *http.Request) { http.Error(w, "boom", http.StatusInternalServerError) }, false},
		"another session": {func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"data":{"id":"msg_99999999999999999999999999","sessionID":"` + `ses_99999999999999999999999999"}}`))
		}, false},
		"not a message": {func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`[]`)) }, false},
	} {
		t.Run(name, func(t *testing.T) {
			var failure *PromptError
			err := promptController(t, tc.handler).Prompt(context.Background(), promptSession, "hello")
			if !errors.As(err, &failure) || failure.DefiniteNoEffect != tc.definite {
				t.Fatalf("err = %v", err)
			}
		})
	}
	// A server that is gone is uncertain, not a refusal.
	dead := promptController(t, func(http.ResponseWriter, *http.Request) {})
	dead.baseURL.Host = "127.0.0.1:1"
	var failure *PromptError
	if err := dead.Prompt(context.Background(), promptSession, "x"); !errors.As(err, &failure) || failure.DefiniteNoEffect {
		t.Fatalf("unreachable server = %v", err)
	}
	// Invalid input never reaches the server.
	for _, bad := range [][3]string{{"bad", promptID, "x"}, {promptSession, promptID, ""}, {promptSession, promptID, "a\x00b"}} {
		if err := (&Controller{}).Prompt(context.Background(), bad[0], bad[2]); !errors.As(err, &failure) || !failure.DefiniteNoEffect {
			t.Fatalf("%v: %v", bad, err)
		}
	}
}

func TestPromptMessageReturnsTheServersMessageID(t *testing.T) {
	controller := promptController(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":{"id":"` + promptID + `","sessionID":"` + promptSession + `","type":"user"}}`))
	})
	id, err := controller.PromptMessage(context.Background(), promptSession, "hello")
	if err != nil || id != promptID {
		t.Fatalf("id=%q err=%v", id, err)
	}
	if id, err = controller.PromptMessage(context.Background(), promptSession, ""); err == nil || id != "" {
		t.Fatalf("an empty prompt returned %q, %v", id, err)
	}
}
