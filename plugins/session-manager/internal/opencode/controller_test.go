package opencode

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLaunchOwnsStdioLifetimeAndPinsEnvironment(t *testing.T) {
	root := t.TempDir()
	observed := filepath.Join(root, "observed.json")
	executable := filepath.Join(root, "opencode")
	script := `#!/bin/sh
set -eu
[ "$1" = serve ]
[ "$2" = --stdio ]
[ "$3" = --hostname ]
[ "$4" = 127.0.0.1 ]
[ "$5" = --port ]
[ "$6" = 0 ]
password=false
legacy=false
token=false
[ -n "${OPENCODE_PASSWORD-}" ] && password=true
[ -n "${OPENCODE_SERVER_PASSWORD-}" ] && legacy=true
[ -n "${TEAMUP_OPENCODE_MANAGER_TOKEN-}" ] && token=true
printf '{"pwd":"%s","password":%s,"legacy":%s,"token":%s}\n' "$PWD" "$password" "$legacy" "$token" > "$TEAMUP_TEST_OBSERVED"
printf '%s\n' '{"url":"http://127.0.0.1:43123"}'
while IFS= read -r line; do :; done
`
	if err := os.WriteFile(executable, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	controller, err := Launch(ctx, LaunchOptions{
		Executable: executable, Directory: root, Environment: append(os.Environ(),
			"PWD=/wrong", "OPENCODE_PASSWORD=wrong", "OPENCODE_SERVER_PASSWORD=wrong", "TEAMUP_OPENCODE_MANAGER_TOKEN=wrong", "TEAMUP_TEST_OBSERVED="+observed),
		CloseGrace: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	if controller.URL() != "http://127.0.0.1:43123" {
		t.Fatalf("url = %q", controller.URL())
	}
	select {
	case <-controller.Done():
		t.Fatal("owned server exited before controller close")
	default:
	}
	data, err := os.ReadFile(observed)
	if err != nil {
		t.Fatal(err)
	}
	var values map[string]any
	if err := json.Unmarshal(data, &values); err != nil {
		t.Fatal(err)
	}
	if values["pwd"] != root || values["password"] != true || values["legacy"] != false || values["token"] != true {
		t.Fatalf("environment evidence = %#v", values)
	}
	if err := controller.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-controller.Done():
	default:
		t.Fatal("server did not exit with controller")
	}
}

func TestControllerExactSessionAndAttachmentAPI(t *testing.T) {
	const sessionID = "ses_0123456789abcdefghijklmnop"
	const workspace = "/tmp/opencode-work"
	requests := make(chan *http.Request, 8)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests <- request.Clone(request.Context())
		if user, password, ok := request.BasicAuth(); !ok || user != "opencode" || password != "secret" {
			http.Error(writer, "unauthorized", http.StatusUnauthorized)
			return
		}
		writer.Header().Set("Content-Type", "application/json")
		switch {
		case request.Method == http.MethodPost && request.URL.Path == "/api/session":
			var body map[string]any
			if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			location := body["location"].(map[string]any)
			permissions := body["permissions"].([]any)
			if location["directory"] != workspace || len(permissions) != 1 {
				t.Fatalf("create body = %#v", body)
			}
			_, _ = writer.Write([]byte(`{"data":{"id":"` + sessionID + `","projectID":"project","location":{"directory":"` + workspace + `"}}}`))
		case request.Method == http.MethodGet && request.URL.Path == "/api/session/"+sessionID:
			_, _ = writer.Write([]byte(`{"data":{"id":"` + sessionID + `","projectID":"project","location":{"directory":"` + workspace + `"}}}`))
		case request.Method == http.MethodPost && request.URL.Path == "/api/rpc/teamup/attach":
			var body struct {
				Input map[string]string `json:"input"`
			}
			if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			if body.Input["token"] != "manager" || body.Input["session_id"] != sessionID {
				t.Fatalf("attach body = %#v", body)
			}
			_, _ = writer.Write([]byte(`{"output":{"member_id":"mem_open","native_subject":"` + sessionID + `"}}`))
		case request.Method == http.MethodPost && request.URL.Path == "/api/experimental/session/"+sessionID+"/wait":
			writer.WriteHeader(http.StatusNoContent)
		case request.Method == http.MethodDelete && request.URL.Path == "/api/session/"+sessionID:
			writer.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()
	parsed, err := parseStartup([]byte(`{"url":"` + server.URL + `"}`))
	if err != nil {
		t.Fatal(err)
	}
	controller := &Controller{workspace: workspace, baseURL: parsed, password: "secret", managerToken: "manager", client: server.Client()}
	session, err := controller.CreateSession(context.Background(), CreateOptions{Title: "worker"})
	if err != nil || session.ID != sessionID {
		t.Fatalf("create session=%#v err=%v", session, err)
	}
	loaded, err := controller.GetSession(context.Background(), sessionID)
	if err != nil || loaded.ID != sessionID {
		t.Fatalf("get session=%#v err=%v", loaded, err)
	}
	attachment, err := controller.Attach(context.Background(), sessionID)
	if err != nil || attachment.MemberID != "mem_open" || attachment.NativeSubject != sessionID {
		t.Fatalf("attachment=%#v err=%v", attachment, err)
	}
	if err := controller.WaitIdle(context.Background(), sessionID); err != nil {
		t.Fatal(err)
	}
	if err := controller.DeleteSession(context.Background(), sessionID); err != nil {
		t.Fatal(err)
	}
	close(requests)
	for request := range requests {
		if request.URL.Path != "/api/session" && request.URL.Query().Get("location[directory]") != workspace {
			t.Fatalf("location query missing from %s: %q", request.URL.Path, request.URL.RawQuery)
		}
	}
}

func TestStartupAndIdentityValidation(t *testing.T) {
	for _, value := range []string{
		`{"url":"http://0.0.0.0:1234"}`,
		`{"url":"https://127.0.0.1:1234"}`,
		`{"url":"http://127.0.0.1:0"}`,
		`{"url":"http://127.0.0.1:1234/path"}`,
		`{"url":"http://127.0.0.1:1234","extra":true}`,
	} {
		if _, err := parseStartup([]byte(value)); err == nil {
			t.Fatalf("invalid startup accepted: %s", value)
		}
	}
	controller := &Controller{workspace: "/work"}
	for name, session := range map[string]Session{
		"invalid id":     {ID: "bad", ProjectID: "project", Location: Location{Directory: "/work"}},
		"child":          {ID: "ses_0123456789abcdefghijklmnop", ParentID: "ses_parent0123456789", ProjectID: "project", Location: Location{Directory: "/work"}},
		"wrong location": {ID: "ses_0123456789abcdefghijklmnop", ProjectID: "project", Location: Location{Directory: "/other"}},
	} {
		if err := controller.validateSession(session, ""); err == nil {
			t.Fatalf("%s accepted: %#v", name, session)
		}
	}
	if _, err := controller.GetSession(context.Background(), "bad"); err == nil || !strings.Contains(err.Error(), "exact") {
		t.Fatalf("invalid ID error = %v", err)
	}
}
