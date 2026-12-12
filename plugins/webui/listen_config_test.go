package webui

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/4piu/agent-teamup/internal/plugins/webserver"
)

type listenRoom struct {
	mu       sync.Mutex
	settings map[string]any
	file     string
	revision int
	read     int
	attempts []string
	saved    []int
	stale    int
	refuse   bool
}

func newListenRoom(t *testing.T, room *listenRoom) ClientBootstrap {
	t.Helper()
	listener, err := listenTestCore(testCoreSocketPath(t))
	if err != nil {
		t.Fatal(err)
	}
	bootstrap := testBootstrap(t, listener.Addr().String())
	room.file = filepath.Join(bootstrap.ProjectRoot, ".teamup", "config", "plugin.webui.json")
	data, err := json.Marshal(room.settings)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(room.file, data, 0o600); err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(room.serve)}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	return bootstrap
}

func (room *listenRoom) serve(w http.ResponseWriter, r *http.Request) {
	room.mu.Lock()
	defer room.mu.Unlock()
	const handle = "settings-session"
	if r.Method == http.MethodPost && r.URL.Path == "/v1/sessions/operator" {
		var bootstrap map[string]any
		if json.NewDecoder(r.Body).Decode(&bootstrap) != nil || bootstrap["attach_human"] != false || bootstrap["client"] != nil || bootstrap["tab"] != nil {
			http.Error(w, "expected a detached operator session", http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"session_handle":%q}`, handle)
		return
	}
	if r.Header.Get("Authorization") != "TeamupSession "+handle {
		http.Error(w, "wrong settings session", http.StatusUnauthorized)
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/v1/config":
		room.read++
		plugins := map[string]any{}
		if len(room.settings) > 0 {
			plugins[webUIPluginID] = room.settings
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"revision": strconv.Itoa(room.revision),
			"plugins":  plugins,
		})
	case r.Method == http.MethodPut && r.URL.Path == webUIConfigRoute:
		var body struct {
			Revision string         `json:"expected_revision"`
			Values   map[string]int `json:"values"`
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil || len(body.Values) != 1 || body.Values["port"] < 1 {
			http.Error(w, "expected a port write", http.StatusBadRequest)
			return
		}
		room.attempts = append(room.attempts, body.Revision)
		if room.stale > 0 {
			room.stale--
			room.revision++
		}
		if body.Revision != strconv.Itoa(room.revision) {
			w.WriteHeader(http.StatusConflict)
			io.WriteString(w, `{"error":{"code":"config_stale","message":"The configuration changed."}}`)
			return
		}
		if room.refuse {
			w.WriteHeader(http.StatusInternalServerError)
			io.WriteString(w, `{"error":{"message":"Test write refused."}}`)
			return
		}
		port := body.Values["port"]
		room.settings["port"] = port
		data, err := json.Marshal(room.settings)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if err := os.WriteFile(room.file, data, 0o600); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		room.saved = append(room.saved, port)
		room.revision++
		io.WriteString(w, `{}`)
	case r.Method == http.MethodDelete && r.URL.Path == "/v1/session":
		w.WriteHeader(http.StatusNoContent)
	default:
		http.NotFound(w, r)
	}
}

func startConfiguredForTest(t *testing.T, bootstrap ClientBootstrap, options Options) (*launcher, <-chan error) {
	t.Helper()
	instance, err := newLauncher(bootstrap, options)
	if err != nil {
		t.Fatal(err)
	}
	done, err := instance.start(func() (net.Listener, error) { return instance.bindConfigured(context.Background()) })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = instance.shutdown() })
	return instance, done
}

func TestSavedListenSettingsMustBeReadableAndValidBeforeBind(t *testing.T) {
	for _, test := range []struct {
		name, document, reason string
	}{
		{name: "missing", reason: "file is missing"},
		{name: "directory", reason: "is not a regular file"},
		{name: "empty", reason: "is not valid JSON"},
		{name: "invalid port", document: `{"port":65536}`, reason: "/port: "},
	} {
		t.Run(test.name, func(t *testing.T) {
			room := &listenRoom{settings: map[string]any{}}
			bootstrap := newListenRoom(t, room)
			const file = ".teamup/config/plugin.webui.json"
			path := filepath.Join(bootstrap.ProjectRoot, file)
			switch test.name {
			case "missing":
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			case "directory":
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(path, 0o700); err != nil {
					t.Fatal(err)
				}
			default:
				if err := os.WriteFile(path, []byte(test.document), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			instance, err := newLauncher(bootstrap, Options{})
			if err != nil {
				t.Fatal(err)
			}
			listener, err := instance.bindConfigured(t.Context())
			if listener != nil {
				_ = listener.Close()
				t.Fatalf("bound %s with an unusable settings file", listener.Addr())
			}
			if err == nil || !strings.HasPrefix(err.Error(), "Couldn't read the web page settings: "+file+": ") || !strings.Contains(err.Error(), test.reason) {
				t.Fatalf("settings error = %v", err)
			}
		})
	}
}

func TestListenSettingsUseTheInstalledBundleDeclaration(t *testing.T) {
	// Hold the port until the fixture is ready to observe a successful bind on the old launcher.
	probe, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Close()
	port := probe.Addr().(*net.TCPAddr).Port
	if port <= 1024 {
		t.Fatalf("need an unprivileged port, got %d", port)
	}
	bootstrap := newListenRoom(t, &listenRoom{settings: map[string]any{"port": port}})
	bootstrap.settingsSchemaPath = filepath.Join(t.TempDir(), "site-settings.schema.json")
	schema := []byte(`{"type":"object","properties":{"port":{"type":"integer","maximum":1024}}}`)
	if err := os.WriteFile(bootstrap.settingsSchemaPath, schema, 0o600); err != nil {
		t.Fatal(err)
	}
	instance, err := newLauncher(bootstrap, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := probe.Close(); err != nil {
		t.Fatal(err)
	}
	listener, err := instance.bindConfigured(t.Context())
	if listener != nil {
		_ = listener.Close()
		t.Fatalf("bound %s despite the installed schema's port maximum", listener.Addr())
	}
	if err == nil || !strings.Contains(err.Error(), "Couldn't read the web page settings: .teamup/config/plugin.webui.json: /port: maximum:") {
		t.Fatalf("settings error = %v", err)
	}
}

func TestRoomSettingsSaveTheChosenPortAndReuseIt(t *testing.T) {
	room := &listenRoom{settings: map[string]any{"listen_host": "localhost", "port": json.Number("0.0")}, stale: 1}
	bootstrap := newListenRoom(t, room)
	legacy := filepath.Join(*bootstrap.ConfigPath, "listen.json")
	if err := os.MkdirAll(*bootstrap.ConfigPath, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacy, []byte("obsolete"), 0o600); err != nil {
		t.Fatal(err)
	}
	first, done := startConfiguredForTest(t, bootstrap, Options{})
	if !strings.HasPrefix(first.listen, "127.0.0.1:") || !first.acceptsHost("localhost:"+first.port) {
		t.Fatalf("localhost listener = %s", first.listen)
	}
	if err := first.shutdown(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	second, _ := startConfiguredForTest(t, bootstrap, Options{})
	port, _ := strconv.Atoi(first.port)
	room.mu.Lock()
	defer room.mu.Unlock()
	if second.listen != first.listen || room.read != 2 || fmt.Sprint(room.attempts) != "[0 1]" || fmt.Sprint(room.saved) != fmt.Sprint([]int{port}) {
		t.Fatalf("expected one saved port after a stale retry: %s -> %s, reads=%d, attempts=%v, saved=%v", first.listen, second.listen, room.read, room.attempts, room.saved)
	}
	if data, err := os.ReadFile(legacy); err != nil || string(data) != "obsolete" {
		t.Fatalf("legacy file changed: %q, %v", data, err)
	}
}

func TestListenOverrideRequiresValidSettingsWithoutAPublicURLOverride(t *testing.T) {
	room := &listenRoom{settings: map[string]any{"listen_host": true, "port": "unused"}}
	bootstrap := newListenRoom(t, room)
	options := Options{Listen: "127.0.0.1:0"}
	instance, err := newLauncher(bootstrap, options)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := instance.bindConfigured(t.Context())
	if listener != nil {
		_ = listener.Close()
		t.Fatal("bound a listener with invalid saved settings")
	}
	if err == nil || !strings.Contains(err.Error(), "Couldn't read the web page settings: .teamup/config/plugin.webui.json: /listen_host: ") {
		t.Fatalf("settings error = %v", err)
	}
	options.PublicURL = "https://example.com/room/"
	explicit, _ := startConfiguredForTest(t, bootstrap, options)
	if !strings.HasPrefix(explicit.listen, "127.0.0.1:") || explicit.publicAddress != options.PublicURL {
		t.Fatalf("explicit settings bound %s, public address %s", explicit.listen, explicit.publicAddress)
	}
	room.mu.Lock()
	defer room.mu.Unlock()
	if room.read != 0 || len(room.attempts) != 0 {
		t.Fatalf("reads %d, writes %v", room.read, room.attempts)
	}
}

func TestListenOverrideUsesSavedPublicURLWithoutSavingPort(t *testing.T) {
	room := &listenRoom{settings: map[string]any{"port": 0, "public_url": "https://example.com/room/"}}
	instance, _ := startConfiguredForTest(t, newListenRoom(t, room), Options{Listen: "127.0.0.1:0"})
	if !strings.HasPrefix(instance.listen, "127.0.0.1:") || instance.publicAddress != "https://example.com/room/" {
		t.Fatalf("override bound %s, public address %s", instance.listen, instance.publicAddress)
	}
	room.mu.Lock()
	defer room.mu.Unlock()
	if room.read != 0 || len(room.attempts) != 0 {
		t.Fatalf("reads %d, writes %v", room.read, room.attempts)
	}
}

func TestRoomSettingsKeepServingIfThePortWriteFails(t *testing.T) {
	room := &listenRoom{settings: map[string]any{"listen_host": "0.0.0.0", "port": 0}, refuse: true}
	bootstrap := newListenRoom(t, room)
	previous := launcherLog
	var log safeBuffer
	launcherLog = &log
	t.Cleanup(func() { launcherLog = previous })
	instance, _ := startConfiguredForTest(t, bootstrap, Options{})
	if !strings.HasPrefix(instance.listen, "0.0.0.0:") || !instance.anyHost {
		t.Fatalf("wildcard listener = %s", instance.listen)
	}
	if expected := "Couldn't save port " + instance.port + " in plugin.webui.json: Test write refused. The next start picks a free port again."; !strings.Contains(log.String(), expected) {
		t.Fatalf("diagnostic = %q", log.String())
	}
	response, err := http.Get(instance.publicAddress)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("server returned %s", response.Status)
	}
	room.mu.Lock()
	defer room.mu.Unlock()
	if room.settings["port"] != 0 || len(room.attempts) != 1 {
		t.Fatalf("refused write changed settings or retried: %+v", room.settings)
	}
}

func TestRoomSettingsRefuseAnOccupiedPort(t *testing.T) {
	busy, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	room := &listenRoom{settings: map[string]any{"port": busy.Addr().(*net.TCPAddr).Port}}
	instance, err := newLauncher(newListenRoom(t, room), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := instance.start(func() (net.Listener, error) { return instance.bindConfigured(context.Background()) }); err == nil || !strings.Contains(err.Error(), "listen on "+busy.Addr().String()) {
		t.Fatalf("occupied port returned %v", err)
	}
}

func TestRoomSettingsStopRetryingAfterASecondStaleResponse(t *testing.T) {
	room := &listenRoom{settings: map[string]any{"port": json.Number("0e2")}, stale: 2}
	previous := launcherLog
	var log safeBuffer
	launcherLog = &log
	t.Cleanup(func() { launcherLog = previous })
	instance, _ := startConfiguredForTest(t, newListenRoom(t, room), Options{})

	room.mu.Lock()
	defer room.mu.Unlock()
	if fmt.Sprint(room.attempts) != "[0 1]" || len(room.saved) != 0 {
		t.Fatalf("attempts = %v, saved = %v", room.attempts, room.saved)
	}
	if want := "Couldn't save port " + instance.port + " in plugin.webui.json: The configuration changed. The next start picks a free port again."; !strings.Contains(log.String(), want) {
		t.Fatalf("diagnostic = %q", log.String())
	}
}

func TestBackgroundAccessLinesUseTheSettingsFromStartup(t *testing.T) {
	room := &listenRoom{settings: map[string]any{"port": 0}}
	bootstrap := newListenRoom(t, room)
	instance, done := startConfiguredForTest(t, bootstrap, Options{Background: true})
	// The address in the edited file is identical to the direct listener.
	// The room has not reloaded the edit.
	edited := fmt.Sprintf(`{"port":%s,"public_url":%q}`, instance.port, instance.publicAddress)
	if err := os.WriteFile(room.file, []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}
	status := webserver.Document{Listen: instance.listen, Address: instance.publicAddress, PID: os.Getpid(), StartedAt: instance.startedAt}
	lines := webserver.StartupAccessLines(bootstrap.DataPath, status)
	if len(lines) != 1 || !strings.Contains(lines[0], "forward port") {
		t.Fatalf("access notices = %v", lines)
	}
	status.PID++
	if lines := webserver.StartupAccessLines(bootstrap.DataPath, status); len(lines) != 0 {
		t.Fatalf("another launcher received %v", lines)
	}
	status.PID--
	if err := instance.shutdown(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if lines := webserver.StartupAccessLines(bootstrap.DataPath, status); len(lines) != 0 {
		t.Fatalf("the stopped launcher left its access notices: %v", lines)
	}
	proxied, _ := startConfiguredForTest(t, bootstrap, Options{Background: true})
	status = webserver.Document{Listen: proxied.listen, Address: proxied.publicAddress, PID: os.Getpid(), StartedAt: proxied.startedAt}
	lines = webserver.StartupAccessLines(bootstrap.DataPath, status)
	if proxied.publicAddress != instance.publicAddress || len(lines) != 1 || !strings.Contains(lines[0], "the public address uses plain HTTP") {
		t.Fatalf("public address = %s, notices = %v", proxied.publicAddress, lines)
	}
}
