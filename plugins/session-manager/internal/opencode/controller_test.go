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
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	// The race runtime sleeps for one second at exit by default. Disable
	// that delay only in the fake server so Close still enforces its grace.
	raceOptions := strings.TrimSpace(os.Getenv("GORACE") + " atexit_sleep_ms=0")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	controller, err := Launch(ctx, LaunchOptions{
		Executable: executable, Directory: root, Environment: append(os.Environ(),
			"PWD=/wrong", "OPENCODE_PASSWORD=wrong", "OPENCODE_SERVER_PASSWORD=wrong", "TEAMUP_TEST_OBSERVED="+observed,
			"GORACE="+raceOptions),
		CloseGrace: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	if controller.URL() != "http://127.0.0.1:43123" {
		t.Fatalf("url = %q", controller.URL())
	}
	defer controller.Close(context.Background())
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
	if pid := controller.ProcessID(); pid <= 0 || values["pid"] != float64(pid) {
		t.Fatalf("native process identity=%d, want %v", pid, values["pid"])
	}
	if values["pwd"] != root || values["password"] != true || values["legacy"] != false {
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
	moved := filepath.Join(t.TempDir(), "moved")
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
			permissions, _ := json.Marshal(body["permissions"])
			if location["directory"] != workspace || string(permissions) != `[{"action":"*","effect":"allow","resource":"*"},{"action":"question","effect":"deny","resource":"*"}]` {
				t.Fatalf("create body = %#v", body)
			}
			_, _ = writer.Write([]byte(`{"data":{"id":"` + sessionID + `","projectID":"project","location":{"directory":"` + workspace + `"}}}`))
		case request.Method == http.MethodGet && request.URL.Path == "/api/session/"+sessionID:
			_, _ = writer.Write([]byte(`{"data":{"id":"` + sessionID + `","projectID":"project","location":{"directory":"` + workspace + `"}}}`))
		case request.Method == http.MethodPost && request.URL.Path == "/api/session/"+sessionID+"/move":
			var body map[string]string
			if err := json.NewDecoder(request.Body).Decode(&body); err != nil || body["directory"] != moved {
				t.Fatalf("move body=%#v err=%v", body, err)
			}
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
	controller := &Controller{workspace: workspace, baseURL: parsed, password: "secret", client: server.Client()}
	session, err := controller.CreateSession(context.Background(), CreateOptions{Title: "worker"})
	if err != nil || session.ID != sessionID {
		t.Fatalf("create session=%#v err=%v", session, err)
	}
	loaded, err := controller.GetSession(context.Background(), sessionID)
	if err != nil || loaded.ID != sessionID {
		t.Fatalf("get session=%#v err=%v", loaded, err)
	}
	if err := controller.MoveSession(context.Background(), sessionID, moved); err != nil {
		t.Fatalf("move session: %v", err)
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
		if request.URL.Path == "/api/session/"+sessionID+"/move" {
			if request.URL.RawQuery != "" {
				t.Fatalf("move carries stale location query: %q", request.URL.RawQuery)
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
	if err := controller.MoveSession(context.Background(), "bad", "/work"); err == nil {
		t.Fatal("invalid move session ID accepted")
	}
	if err := controller.MoveSession(context.Background(), "ses_0123456789abcdefghijklmnop", "relative/work"); err == nil {
		t.Fatal("relative move destination accepted")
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

// OpenCode 2.0.32 persists an omitted variant as its native "default"
// sentinel. The exact provider and model still have to match; only those two
// representations of the no-variant selection are equivalent.
func TestSwitchModelAcceptsNativeDefaultForAnOmittedVariant(t *testing.T) {
	const sessionID = "ses_0123456789abcdefghijklmnop"
	const workspace = "/tmp/opencode-work"
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		switch request.Method {
		case http.MethodPost:
			writer.WriteHeader(http.StatusNoContent)
		case http.MethodGet:
			_ = json.NewEncoder(writer).Encode(map[string]any{"data": Session{
				ID: sessionID, ProjectID: "project", Location: Location{Directory: workspace},
				Model: &ModelRef{ProviderID: "provider", ID: "plain", Variant: "default"},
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
	observed, err := controller.SwitchModel(context.Background(), sessionID, ModelRef{ProviderID: "provider", ID: "plain"})
	if err != nil || observed.Model == nil || observed.Model.Variant != "default" {
		t.Fatalf("native Default was not verified: observed=%#v err=%v", observed, err)
	}
}

func TestSwitchModelRejectsDifferentPersistedSelection(t *testing.T) {
	for name, observed := range map[string]ModelRef{
		"provider mismatch":                     {ProviderID: "other", ID: "plain"},
		"arbitrary variant for omitted variant": {ProviderID: "provider", ID: "plain", Variant: "fast"},
	} {
		t.Run(name, func(t *testing.T) {
			const sessionID = "ses_0123456789abcdefghijklmnop"
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				writer.Header().Set("Content-Type", "application/json")
				switch request.Method {
				case http.MethodPost:
					writer.WriteHeader(http.StatusNoContent)
				case http.MethodGet:
					_ = json.NewEncoder(writer).Encode(map[string]any{"data": Session{
						ID: sessionID, ProjectID: "project", Location: Location{Directory: "/tmp/opencode-work"}, Model: &observed,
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
			controller := &Controller{workspace: "/tmp/opencode-work", baseURL: parsed, password: "secret", client: server.Client()}
			_, err = controller.SwitchModel(context.Background(), sessionID, ModelRef{ProviderID: "provider", ID: "plain"})
			var failure *ModelSwitchError
			if !errors.As(err, &failure) || failure.DefiniteNoEffect {
				t.Fatalf("different persisted selection was accepted: observed=%+v err=%T %v", observed, err, err)
			}
		})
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

// The first non-empty read is not final, so one more read settles it.
func TestListModelsWaitsForTheCatalogToLoad(t *testing.T) {
	workspace := filepath.Clean(t.TempDir())
	reads, loadAfter := 0, 2
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodGet || request.URL.Path != "/api/model" {
			http.NotFound(writer, request)
			return
		}
		reads++
		data := []any{}
		if loadAfter > 0 && reads > loadAfter {
			data = append(data, map[string]any{"id": "big-pickle", "providerID": "opencode", "name": "Big Pickle", "enabled": true})
		}
		_ = json.NewEncoder(writer).Encode(map[string]any{"location": Location{Directory: workspace}, "data": data})
	}))
	defer server.Close()
	parsed, err := parseStartup([]byte(`{"url":"` + server.URL + `"}`))
	if err != nil {
		t.Fatal(err)
	}
	controller := &Controller{workspace: workspace, baseURL: parsed, password: "secret", client: server.Client()}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	models, err := controller.ListModels(ctx)
	if err != nil || len(models) != 1 || models[0].Model != "opencode/big-pickle" || reads != 4 {
		t.Fatalf("models=%#v reads=%d err=%v", models, reads, err)
	}
	// A catalog that stays empty answers empty at the deadline.
	reads, loadAfter = 0, 0
	short, stop := context.WithTimeout(context.Background(), 2600*time.Millisecond)
	defer stop()
	if models, err := controller.ListModels(short); err != nil || len(models) != 0 || reads < 2 {
		t.Fatalf("empty models=%#v reads=%d err=%v", models, reads, err)
	}
	// Without a deadline an empty catalog polls to the settle bound, then answers empty.
	defer shortenCatalogBounds(300*time.Millisecond, 2*time.Second)()
	reads = 0
	if models, err := controller.ListModels(context.Background()); err != nil || len(models) != 0 || reads < 2 {
		t.Fatalf("unbounded models=%#v reads=%d err=%v", models, reads, err)
	}
}

// The plugin reports a definite attach failure as a typed reply; OpenCode turns anything it throws into an opaque 500.

func TestDeleteSessionAcceptsOnlyAlreadyAbsentRefusal(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
	}{
		{"already absent", http.StatusNotFound},
		{"forbidden", http.StatusForbidden},
		{"in use", http.StatusConflict},
		{"server failed", http.StatusInternalServerError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const id = "ses_0123456789abcdefghijklmnop"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodDelete || r.URL.Path != "/api/session/"+id {
					t.Errorf("request = %s %s", r.Method, r.URL.Path)
				}
				w.WriteHeader(tc.status)
			}))
			defer server.Close()
			base, err := parseStartup([]byte(`{"url":"` + server.URL + `"}`))
			if err != nil {
				t.Fatal(err)
			}
			controller := &Controller{workspace: t.TempDir(), baseURL: base, client: server.Client()}
			err = controller.DeleteSession(context.Background(), id)
			if tc.status == http.StatusNotFound {
				if err != nil {
					t.Fatalf("already absent: %v", err)
				}
				return
			}
			var status *httpStatusError
			if !errors.As(err, &status) || status.status != tc.status {
				t.Fatalf("delete error = %v, want HTTP %d", err, tc.status)
			}
		})
	}
}
