package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestChatSettingsReadsThenUpdatesAtTheReadRevision(t *testing.T) {
	for _, invalid := range [][]string{
		{"settings", "extra"},
		{"settings", "--allow-dismissed-rejoin", "yes"},
		{"settings", "--yes"},
	} {
		if _, err := parseChat(invalid); err == nil {
			t.Fatalf("invalid arguments accepted: %v", invalid)
		}
	}

	var requests []string
	client := &chatAPIClient{http: &http.Client{Transport: chatTestTransport(func(request *http.Request) (*http.Response, error) {
		body := ""
		if request.Body != nil {
			data, _ := io.ReadAll(request.Body)
			body = string(data)
		}
		requests = append(requests, request.Method+" "+request.URL.Path+" "+body)
		if request.Method == http.MethodGet {
			return chatTestResponse(`{"allow_dismissed_rejoin":false,"revision":4,"updated_at":"2026-10-09T00:00:00Z"}`), nil
		}
		return chatTestResponse(`{"allow_dismissed_rejoin":true,"revision":5,"updated_at":"2026-10-09T00:00:01Z"}`), nil
	})}}

	show, _ := parseChat([]string{"settings"})
	current, err := client.roomSettings(context.Background(), show, chatSession{Handle: "private"})
	if err != nil || len(requests) != 1 {
		t.Fatalf("show requests=%v err=%v", requests, err)
	}
	var human bytes.Buffer
	if err := writeChatOutput(&human, "settings", current, false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(human.String(), "revision 4") || !strings.Contains(human.String(), "rejoin as new members: off") {
		t.Fatalf("settings output=%s", human.String())
	}

	requests = nil
	enable, _ := parseChat([]string{"settings", "--allow-dismissed-rejoin", "on"})
	updated, err := client.roomSettings(context.Background(), enable, chatSession{Handle: "private"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"GET /v1/room/settings ", `PATCH /v1/room/settings {"allow_dismissed_rejoin":true,"expected_revision":4}`}
	if strings.Join(requests, "\n") != strings.Join(want, "\n") {
		t.Fatalf("requests=%q want %q", requests, want)
	}
	if updated["revision"] != json.Number("5") {
		t.Fatalf("updated=%#v", updated)
	}
}
