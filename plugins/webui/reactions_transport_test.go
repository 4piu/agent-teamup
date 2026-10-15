package webui

import (
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// The browser reads, adds and removes reactions through the launcher. Remove
// is a DELETE with a JSON body, which must reach the core unchanged.
func TestLauncherPassesTheReactionRoutes(t *testing.T) {
	fixture := newCoreFixture(t)
	running := startTestLauncher(t, fixture, Options{})
	cookie, csrf := bootstrapBrowser(t, running)
	body := `{"emoji":"` + "\U0001F44D" + `"}`
	for _, call := range []struct {
		method, query, key, body string
	}{
		{http.MethodPost, "", "react-1", body},
		{http.MethodDelete, "", "react-2", body},
		{http.MethodGet, "emoji=" + url.QueryEscape("\U0001F44D") + "&limit=2", "", ""},
	} {
		target := running.baseURL + "/api/v1/messages/msg_safe/reactions"
		if call.query != "" {
			target += "?" + call.query
		}
		var reader io.Reader
		if call.body != "" {
			reader = strings.NewReader(call.body)
		}
		request := browserRequest(t, call.method, target, cookie, reader)
		request.Header.Set("Origin", running.origin)
		if call.method != http.MethodGet {
			request.Header.Set("X-Teamup-CSRF", csrf)
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Idempotency-Key", call.key)
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if response.StatusCode != http.StatusOK || string(data) != `{"reacted":true}` {
			t.Fatalf("%s = %d %s", call.method, response.StatusCode, data)
		}
	}
	fixture.intentMu.Lock()
	got := append([]string{}, fixture.reactions...)
	fixture.intentMu.Unlock()
	want := []string{
		"POST /v1/messages/msg_safe/reactions? react-1 " + body,
		"DELETE /v1/messages/msg_safe/reactions? react-2 " + body,
		"GET /v1/messages/msg_safe/reactions?emoji=" + url.QueryEscape("\U0001F44D") + "&limit=2  ",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("core saw:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
