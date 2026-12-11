package webui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func listenConfigPath(bootstrap ClientBootstrap) string {
	return filepath.Join(*bootstrap.ConfigPath, "listen.json")
}

func putListenConfig(t *testing.T, bootstrap ClientBootstrap, data string) {
	t.Helper()
	if err := os.MkdirAll(*bootstrap.ConfigPath, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(listenConfigPath(bootstrap), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readListenConfig(t *testing.T, bootstrap ClientBootstrap) []byte {
	t.Helper()
	data, err := os.ReadFile(listenConfigPath(bootstrap))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestPersistentListenFirstStartAndRestart(t *testing.T) {
	fixture := newCoreFixture(t)
	bootstrap := testBootstrap(t, fixture.socketPath)
	first := startTestLauncherFor(t, bootstrap, Options{})
	data := readListenConfig(t, bootstrap)
	var document map[string]int
	if err := json.Unmarshal(data, &document); err != nil || len(document) != 1 || strconv.Itoa(document["port"]) != first.instance.port {
		t.Fatalf("saved port = %s, listener = %s, error = %v", data, first.instance.listen, err)
	}
	if host, _, _ := net.SplitHostPort(first.instance.listen); host != "127.0.0.1" {
		t.Fatalf("default host = %s", host)
	}
	if err := first.instance.shutdown(); err != nil {
		t.Fatal(err)
	}
	if err := <-first.serveDone; err != nil {
		t.Fatal(err)
	}
	second := startTestLauncherFor(t, bootstrap, Options{})
	if second.origin != first.origin || !bytes.Equal(data, readListenConfig(t, bootstrap)) {
		t.Fatalf("origin changed: %s -> %s", first.origin, second.origin)
	}
}

func TestPersistentListenManualPortAndCollision(t *testing.T) {
	fixture := newCoreFixture(t)
	bootstrap := testBootstrap(t, fixture.socketPath)
	foreign, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = foreign.Close() })
	port := foreign.Addr().(*net.TCPAddr).Port
	// Noncanonical whitespace must remain untouched on a failed or successful start.
	want := "{ \"port\" : " + strconv.Itoa(port) + " }\n"
	putListenConfig(t, bootstrap, want)
	instance, err := newLauncher(bootstrap, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := instance.start(); err == nil || !strings.Contains(err.Error(), "listen on") {
		if err == nil {
			_ = instance.shutdown()
		}
		t.Fatalf("occupied saved port did not fail: %v", err)
	}
	if string(readListenConfig(t, bootstrap)) != want {
		t.Fatal("occupied saved port was rewritten")
	}
	// A bind refusal must leave the unrelated listener serving its own traffic.
	deadline := time.Now().Add(time.Second)
	if err := foreign.(*net.TCPListener).SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	client, err := net.DialTimeout("tcp4", foreign.Addr().String(), time.Second)
	if err != nil {
		t.Fatalf("foreign listener no longer accepts connections: %v", err)
	}
	defer client.Close()
	server, err := foreign.Accept()
	if err != nil {
		t.Fatalf("foreign listener accept after collision: %v", err)
	}
	defer server.Close()
	if err := client.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	if err := server.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	var traffic [4]byte
	if _, err := io.ReadFull(server, traffic[:]); err != nil || string(traffic[:]) != "ping" {
		t.Fatalf("foreign listener request = %q, %v", traffic, err)
	}
	if _, err := server.Write([]byte("pong")); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(client, traffic[:]); err != nil || string(traffic[:]) != "pong" {
		t.Fatalf("foreign listener response = %q, %v", traffic, err)
	}
	if err := foreign.Close(); err != nil {
		t.Fatal(err)
	}
	running := startTestLauncherFor(t, bootstrap, Options{})
	if running.instance.port != strconv.Itoa(port) || string(readListenConfig(t, bootstrap)) != want {
		t.Fatalf("manual port ignored: %s", running.instance.listen)
	}
}

func TestPersistentListenRejectsInvalidConfig(t *testing.T) {
	for _, data := range []string{"", "{", "null", "[]", "{}", `{"port":null}`, `{"port":0}`, `{"port":-1}`, `{"port":65536}`, `{"port":1.5}`, `{"port":1e3}`, `{"port":"7326"}`, `{"port":true}`, `{"port":7326,"other":1}`, `{"port":7326,"port":7327}`, `{"port":7326} {}`} {
		t.Run(data, func(t *testing.T) {
			bootstrap := testBootstrap(t, "")
			putListenConfig(t, bootstrap, data)
			instance, err := newLauncher(bootstrap, Options{})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := instance.start(); err == nil {
				_ = instance.shutdown()
				t.Fatal("invalid config accepted")
			}
			if instance.listener != nil || string(readListenConfig(t, bootstrap)) != data {
				t.Fatal("invalid config bound or was replaced")
			}
			release, err := acquireServerLock(*bootstrap.ConfigPath, bootstrap.ProjectID)
			if err != nil {
				t.Fatalf("failed start retained server lock: %v", err)
			}
			release()
		})
	}
}

func TestPersistentListenOverrideBypassesConfig(t *testing.T) {
	fixture := newCoreFixture(t)
	for _, state := range []string{"missing", "valid", "corrupt", "unreadable"} {
		t.Run(state, func(t *testing.T) {
			bootstrap := testBootstrap(t, fixture.socketPath)
			switch state {
			case "valid":
				putListenConfig(t, bootstrap, `{"port":1}`)
			case "corrupt":
				putListenConfig(t, bootstrap, "broken")
			case "unreadable":
				if err := os.MkdirAll(listenConfigPath(bootstrap), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			running := startTestLauncherFor(t, bootstrap, Options{Listen: "127.0.0.1:0"})
			if running.instance.port == "0" {
				t.Fatal("override did not bind")
			}
			switch state {
			case "missing":
				if _, err := os.Stat(listenConfigPath(bootstrap)); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("override created default: %v", err)
				}
			case "valid":
				if string(readListenConfig(t, bootstrap)) != `{"port":1}` {
					t.Fatal("override rewrote saved default")
				}
			case "corrupt":
				if string(readListenConfig(t, bootstrap)) != "broken" {
					t.Fatal("override repaired corrupt default")
				}
			case "unreadable":
				if info, err := os.Stat(listenConfigPath(bootstrap)); err != nil || !info.IsDir() {
					t.Fatal("override changed unreadable default")
				}
			}
		})
	}
}

func TestPersistentListenReadErrorFails(t *testing.T) {
	bootstrap := testBootstrap(t, "")
	if err := os.MkdirAll(listenConfigPath(bootstrap), 0o700); err != nil {
		t.Fatal(err)
	}
	instance, err := newLauncher(bootstrap, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := instance.start(); err == nil {
		_ = instance.shutdown()
		t.Fatal("unreadable config accepted")
	}
	if instance.listener != nil {
		t.Fatal("read error bound a listener")
	}
}

func TestPersistentListenReadOnlyConfigKeepsSavedPort(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires filesystem permission enforcement")
	}
	fixture := newCoreFixture(t)
	bootstrap := testBootstrap(t, fixture.socketPath)
	first := startTestLauncherFor(t, bootstrap, Options{})
	prior := readListenConfig(t, bootstrap)
	if err := first.instance.shutdown(); err != nil {
		t.Fatal(err)
	}
	<-first.serveDone
	restrictConfigWrites(t, *bootstrap.ConfigPath)
	second, err := newLauncher(bootstrap, Options{})
	if err != nil {
		t.Fatal(err)
	}
	listener, err := second.bindDefault()
	if err != nil {
		t.Fatal(err)
	}
	if actual := listener.Addr().String(); actual != first.instance.listen {
		t.Errorf("saved port ignored: %s -> %s", first.instance.listen, actual)
	}
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	// The saved listener is still usable, but a server must also publish
	// its status before it advertises the address.
	var output bytes.Buffer
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err = Run(ctx, bootstrap, Options{Output: &output})
	if err == nil || !strings.Contains(err.Error(), "write Web UI server status") || output.Len() != 0 {
		t.Fatalf("failed status write advertised the server: error %v, output %q", err, &output)
	}
	// A failed atomic replacement keeps the previous valid document intact.
	if err := writeConfigDocument(listenConfigPath(bootstrap), listenDocument{Port: 7326}); err == nil {
		t.Fatal("replacement unexpectedly succeeded in a read-only directory")
	}
	if !bytes.Equal(prior, readListenConfig(t, bootstrap)) {
		t.Fatal("failed replacement changed saved port")
	}
}

func TestPersistentListenSaveFailureClosesListenerBeforeAdvertising(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires filesystem permission enforcement")
	}
	bootstrap := testBootstrap(t, "")
	seed, err := newLauncher(bootstrap, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := seed.loadTrust(); err != nil {
		t.Fatal(err)
	}
	release, err := acquireServerLock(*bootstrap.ConfigPath, bootstrap.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	release()
	restore := restrictConfigWrites(t, *bootstrap.ConfigPath)
	var output bytes.Buffer
	var opens atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // A wrongly successful Run still exits promptly.
	err = Run(ctx, bootstrap, Options{Output: &output, OpenBrowser: func(context.Context, string) error { opens.Add(1); return nil }})
	if err == nil || !strings.Contains(err.Error(), "listen.json") || opens.Load() != 0 || output.Len() != 0 {
		t.Fatalf("failed save advertised/served: err=%v opens=%d output=%q", err, opens.Load(), output.String())
	}
	address := regexp.MustCompile(`127\.0\.0\.1:\d+`).FindString(err.Error())
	if address == "" {
		t.Fatalf("save failure did not identify bound address: %v", err)
	}
	listener, err := net.Listen("tcp4", address)
	if err != nil {
		t.Fatalf("failed save retained listener: %v", err)
	}
	_ = listener.Close()
	if _, err := os.Stat(listenConfigPath(bootstrap)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed save left default: %v", err)
	}
	entries, err := os.ReadDir(*bootstrap.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".listen.json-") {
			t.Fatalf("failed save left temporary file %s", entry.Name())
		}
	}
	restore()
	release, err = acquireServerLock(*bootstrap.ConfigPath, bootstrap.ProjectID)
	if err != nil {
		t.Fatalf("failed save retained server lock: %v", err)
	}
	release()
	recovered := startTestLauncherFor(t, bootstrap, Options{})
	var document map[string]int
	if err := json.Unmarshal(readListenConfig(t, bootstrap), &document); err != nil || strconv.Itoa(document["port"]) != recovered.instance.port {
		t.Fatalf("recovered launcher did not save its bound port: %v, %v", document, err)
	}
	client := &http.Client{Timeout: time.Second}
	response, err := client.Get(recovered.entryURL + "/entry")
	if err != nil {
		t.Fatalf("recovered launcher did not serve: %v", err)
	}
	_ = response.Body.Close()
	client.CloseIdleConnections()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("recovered launcher status = %s", response.Status)
	}
	if err := recovered.instance.shutdown(); err != nil {
		t.Fatalf("recovered launcher did not stop: %v", err)
	}
	if err := <-recovered.serveDone; err != nil {
		t.Fatalf("recovered serve exit: %v", err)
	}
}

func TestPersistentListenConcurrentStartsHaveOneWinner(t *testing.T) {
	bootstrap := testBootstrap(t, "")
	type result struct {
		instance *launcher
		err      error
	}
	results := make(chan result, 2)
	start := make(chan struct{})
	for range 2 {
		instance, err := newLauncher(bootstrap, Options{})
		if err != nil {
			t.Fatal(err)
		}
		go func() { <-start; _, err := instance.start(); results <- result{instance, err} }()
	}
	close(start)
	var winner *launcher
	failures := 0
	for range 2 {
		result := <-results
		if result.err == nil {
			t.Cleanup(func() { _ = result.instance.shutdown() })
			if winner != nil {
				t.Fatal("two startup winners")
			}
			winner = result.instance
		} else if errors.Is(result.err, errServerRunning) && result.instance.listener == nil {
			failures++
		} else {
			t.Fatalf("unexpected startup result: %v", result.err)
		}
	}
	if winner == nil || failures != 1 {
		t.Fatalf("winner=%v failures=%d", winner, failures)
	}
	var document map[string]int
	if err := json.Unmarshal(readListenConfig(t, bootstrap), &document); err != nil || strconv.Itoa(document["port"]) != winner.port {
		t.Fatalf("winner port not saved: %v %v", document, err)
	}
}
