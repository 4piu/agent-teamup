package opencode

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func TestConversationOpenCodeUsesCommandRoutes(t *testing.T) {
	var received map[string]string
	controller := promptController(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/command":
			_, _ = io.WriteString(w, `{"data":[{"name":"explain","description":"Explain the selection"}]}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/session/"+promptSession+"/command":
			if err := json.NewDecoder(r.Body).Decode(&received); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	})

	ctx := context.Background()
	commands, err := controller.Commands(ctx)
	if err != nil || !reflect.DeepEqual(commands, []AppCommand{{Name: "explain", Description: "Explain the selection"}}) {
		t.Fatalf("commands = %+v, %v", commands, err)
	}
	if err := controller.SendCommand(ctx, promptSession, "explain", "a  b"); err != nil {
		t.Fatal(err)
	}
	if want := map[string]string{"name": "explain", "text": "a  b", "delivery": "queue"}; !reflect.DeepEqual(received, want) {
		t.Fatalf("command body = %v; want %v", received, want)
	}
}

func TestConversationOpenCodePreservesNativeCommandRefusal(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
	}{
		{"native refusal", `{"_tag":"InvalidRequestError","message":"Missing key\n  at [\"text\"]","kind":"Payload"}`, "Missing key\n  at [\"text\"]"},
		{"empty message", `{"message":"  "}`, "OpenCode API returned HTTP 400"},
		{"invalid body", `<html>Something went wrong</html>`, "OpenCode API returned HTTP 400"},
		{"oversize body", `{"message":"` + strings.Repeat("x", 1<<20) + `"}`, "OpenCode API returned HTTP 400"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			controller := promptController(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, tc.body)
			})
			if err := controller.SendCommand(t.Context(), promptSession, "explain", "a"); err == nil || err.Error() != tc.want {
				t.Fatalf("send = %v; want %q", err, tc.want)
			}
		})
	}
}
