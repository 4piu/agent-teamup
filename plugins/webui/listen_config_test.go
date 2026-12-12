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
	server := &http.Server{Handler: http.HandlerFunc(room.serve)}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	return testBootstrap(t, listener.Addr().String())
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
		_ = json.NewEncoder(w).Encode(map[string]any{
			"revision": strconv.Itoa(room.revision),
			"plugins":  map[string]any{webUIPluginID: room.settings},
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
	if second.listen != first.listen || room.read != 3 || fmt.Sprint(room.attempts) != "[0 1]" || fmt.Sprint(room.saved) != fmt.Sprint([]int{port}) {
		t.Fatalf("expected one saved port after a stale retry: %s -> %s, reads=%d, attempts=%v, saved=%v", first.listen, second.listen, room.read, room.attempts, room.saved)
	}
	if data, err := os.ReadFile(legacy); err != nil || string(data) != "obsolete" {
		t.Fatalf("legacy file changed: %q, %v", data, err)
	}
}

func TestRoomSettingsOverrideDoesNotReadOrSaveTheListenerFields(t *testing.T) {
	room := &listenRoom{settings: map[string]any{"listen_host": true, "port": "unused", "public_url": "https://example.com/room/"}}
	instance, _ := startConfiguredForTest(t, newListenRoom(t, room), Options{Listen: "127.0.0.1:0"})
	if !strings.HasPrefix(instance.listen, "127.0.0.1:") || instance.publicAddress != "https://example.com/room/" {
		t.Fatalf("override bound %s, public address %s", instance.listen, instance.publicAddress)
	}
	room.mu.Lock()
	defer room.mu.Unlock()
	if room.read != 1 || len(room.attempts) != 0 {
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

func TestBackgroundAccessLinesUseTheRoomSettingsFromStartup(t *testing.T) {
	room := &listenRoom{settings: map[string]any{"port": 0}}
	bootstrap := newListenRoom(t, room)
	instance, done := startConfiguredForTest(t, bootstrap, Options{Background: true})
	// The address in the edited file is identical to the direct listener.
	// The room has not reloaded the edit.
	folder := filepath.Join(bootstrap.ProjectRoot, ".teamup", "config")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "plugin.webui.json"), []byte(fmt.Sprintf(`{"public_url":%q}`, instance.publicAddress)), 0o600); err != nil {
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
	room.mu.Lock()
	room.settings["public_url"] = instance.publicAddress
	room.mu.Unlock()
	proxied, _ := startConfiguredForTest(t, bootstrap, Options{Background: true})
	status = webserver.Document{Listen: proxied.listen, Address: proxied.publicAddress, PID: os.Getpid(), StartedAt: proxied.startedAt}
	lines = webserver.StartupAccessLines(bootstrap.DataPath, status)
	if proxied.publicAddress != instance.publicAddress || len(lines) != 1 || !strings.Contains(lines[0], "the public address uses plain HTTP") {
		t.Fatalf("public address = %s, notices = %v", proxied.publicAddress, lines)
	}
}
