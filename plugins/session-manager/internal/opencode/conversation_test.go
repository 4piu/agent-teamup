package opencode

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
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
