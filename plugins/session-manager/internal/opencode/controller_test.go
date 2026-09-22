package opencode

import (
	"context"
	"encoding/json"
	"errors"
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
		case request.Method == http.MethodGet && request.URL.Path == "/api/session":
			_, _ = writer.Write([]byte(`{"data":[{"id":"` + sessionID + `","projectID":"project","location":{"directory":"` + workspace + `"}}],"cursor":{"previous":null,"next":null}}`))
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
	reference, err := NativeConversationReference(sessionID)
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := controller.ResolveSessionReference(context.Background(), reference)
	if err != nil || resolved.ID != sessionID {
		t.Fatalf("resolved=%#v err=%v", resolved, err)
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
		if request.Method == http.MethodGet && request.URL.Path == "/api/session" {
			if request.URL.Query().Get("directory") != workspace || request.URL.Query().Get("limit") != "100" {
				t.Fatalf("catalog query = %q", request.URL.RawQuery)
			}
			continue
		}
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

func TestModelCatalogAndExactSessionSwitch(t *testing.T) {
	const sessionID = "ses_0123456789abcdefghijklmnop"
	const workspace = "/tmp/opencode-work"
	selected := ModelRef{ProviderID: "provider", ID: "old", Variant: "low"}
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		switch {
		case request.Method == http.MethodGet && request.URL.Path == "/api/model":
			if request.URL.Query().Get("location[directory]") != workspace {
				http.Error(writer, "wrong location", http.StatusBadRequest)
				return
			}
			_, _ = writer.Write([]byte(`{"location":{"directory":"` + workspace + `"},"data":[` +
				`{"id":"nested/model","modelID":"nested/model","providerID":"provider","name":"Nested","enabled":true,"variants":[{"id":"low"},{"id":"high"}],"additive":{"accepted":true}},` +
				`{"id":"plain","modelID":"plain","providerID":"provider","name":"Plain","enabled":true,"variants":[]},` +
				`{"id":"disabled","modelID":"disabled","providerID":"provider","name":"Disabled","enabled":false,"variants":[{"id":"low"}]}` +
				`]}`))
		case request.Method == http.MethodGet && request.URL.Path == "/api/session/active":
			_, _ = writer.Write([]byte(`{"data":{}}`))
		case request.Method == http.MethodPost && request.URL.Path == "/api/session/"+sessionID+"/model":
			var body struct {
				Model ModelRef `json:"model"`
			}
			if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			selected = body.Model
			writer.WriteHeader(http.StatusNoContent)
		case request.Method == http.MethodGet && request.URL.Path == "/api/session/"+sessionID:
			_ = json.NewEncoder(writer).Encode(map[string]any{"data": Session{
				ID: sessionID, ProjectID: "project", Location: Location{Directory: workspace}, Model: &selected,
			}})
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()
	parsed, err := parseStartup([]byte(`{"url":"` + server.URL + `"}`))
	if err != nil {
		t.Fatal(err)
	}
	controller := &Controller{workspace: workspace, baseURL: parsed, password: "secret", client: server.Client()}
	models, err := controller.ListModels(context.Background())
	if err != nil || len(models) != 2 || models[0].Model != "provider/nested/model" ||
		strings.Join(models[0].Variants, ",") != "low,high" || models[1].Model != "provider/plain" || len(models[1].Variants) != 0 {
		t.Fatalf("models=%#v err=%v", models, err)
	}
	active, err := controller.SessionActive(context.Background(), sessionID)
	if err != nil || active {
		t.Fatalf("active=%v err=%v", active, err)
	}
	target := ModelRef{ProviderID: "provider", ID: "nested/model", Variant: "high"}
	observed, err := controller.SwitchModel(context.Background(), sessionID, target)
	if err != nil || observed.ID != sessionID || observed.Model == nil || *observed.Model != target {
		t.Fatalf("observed=%#v err=%v", observed, err)
	}
}

func TestSwitchModelClassifiesHTTPRejectionAsDefiniteNoEffect(t *testing.T) {
	const sessionID = "ses_0123456789abcdefghijklmnop"
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		http.Error(writer, "conflict", http.StatusConflict)
	}))
	defer server.Close()
	parsed, err := parseStartup([]byte(`{"url":"` + server.URL + `"}`))
	if err != nil {
		t.Fatal(err)
	}
	controller := &Controller{workspace: "/tmp/opencode-work", baseURL: parsed, password: "secret", client: server.Client()}
	_, err = controller.SwitchModel(context.Background(), sessionID, ModelRef{ProviderID: "provider", ID: "model"})
	var failure *ModelSwitchError
	if !errors.As(err, &failure) || !failure.DefiniteNoEffect {
		t.Fatalf("error=%T %v", err, err)
	}
}

func TestSwitchModelTreatsServerFailureAsUncertain(t *testing.T) {
	const sessionID = "ses_0123456789abcdefghijklmnop"
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		http.Error(writer, "failed", http.StatusInternalServerError)
	}))
	defer server.Close()
	parsed, err := parseStartup([]byte(`{"url":"` + server.URL + `"}`))
	if err != nil {
		t.Fatal(err)
	}
	controller := &Controller{workspace: "/tmp/opencode-work", baseURL: parsed, password: "secret", client: server.Client()}
	_, err = controller.SwitchModel(context.Background(), sessionID, ModelRef{ProviderID: "provider", ID: "model"})
	var failure *ModelSwitchError
	if !errors.As(err, &failure) || failure.DefiniteNoEffect {
		t.Fatalf("error=%T %v", err, err)
	}
}

func TestResolveSessionReferenceScansCompleteCatalogAndRequiresUniqueMatch(t *testing.T) {
	const workspace = "/tmp/opencode-work"
	const targetID = "ses_0123456789abcdefghijklmnop"
	const otherID = "ses_abcdefghijklmnopqrstuvwxyz012345"
	targetReference, err := NativeConversationReference(targetID)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name       string
		first      []Session
		second     []Session
		failure    string
		resolvedID string
	}{
		{name: "match on second page", first: []Session{{ID: otherID, ProjectID: "project", Location: Location{Directory: workspace}}}, second: []Session{{ID: targetID, ProjectID: "project", Location: Location{Directory: workspace}}}, resolvedID: targetID},
		{name: "duplicate match", first: []Session{{ID: targetID, ProjectID: "project", Location: Location{Directory: workspace}}}, second: []Session{{ID: targetID, ProjectID: "project", Location: Location{Directory: workspace}}}, failure: "ambiguous"},
		{name: "absent match", first: []Session{{ID: otherID, ProjectID: "project", Location: Location{Directory: workspace}}}, failure: "not_found"},
	} {
		t.Run(test.name, func(t *testing.T) {
			requests := 0
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				requests++
				if request.URL.Path != "/api/session" || request.URL.Query().Get("directory") != workspace {
					http.Error(writer, "bad request", http.StatusBadRequest)
					return
				}
				writer.Header().Set("Content-Type", "application/json")
				if request.URL.Query().Get("cursor") == "page-2" {
					_ = json.NewEncoder(writer).Encode(map[string]any{"data": test.second, "cursor": map[string]any{"previous": "page-1", "next": nil}})
					return
				}
				var next any
				if test.second != nil {
					next = "page-2"
				}
				_ = json.NewEncoder(writer).Encode(map[string]any{"data": test.first, "cursor": map[string]any{"previous": nil, "next": next}})
			}))
			defer server.Close()
			parsed, parseErr := parseStartup([]byte(`{"url":"` + server.URL + `"}`))
			if parseErr != nil {
				t.Fatal(parseErr)
			}
			controller := &Controller{workspace: workspace, baseURL: parsed, password: "secret", client: server.Client()}
			resolved, resolveErr := controller.ResolveSessionReference(context.Background(), targetReference)
			if test.failure == "" {
				if resolveErr != nil || resolved.ID != test.resolvedID || requests != 2 {
					t.Fatalf("resolved=%#v err=%v requests=%d", resolved, resolveErr, requests)
				}
				return
			}
			var resolution *SessionResolutionError
			if !errors.As(resolveErr, &resolution) || resolution.Code != test.failure {
				t.Fatalf("error=%T %v", resolveErr, resolveErr)
			}
		})
	}
}
