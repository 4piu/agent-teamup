//go:build linux || darwin

package codex

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
	"github.com/gorilla/websocket"
)

const unixLaunchHelperEnvironment = "TEAMUP_TEST_CODEX_UNIX_LAUNCH_HELPER"

func TestLaunchUnixOwnsProcessSocketAndCleanup(t *testing.T) {
	workspace := privateDir(t)
	home := privateDir(t)
	controller, err := LaunchUnix(testContext(t), LaunchOptions{
		Executable: os.Args[0],
		Args: []string{
			"-test.run=^TestUnixLaunchHelperProcess$", "--", "app-server",
		},
		Directory: workspace,
		Environment: append(os.Environ(),
			unixLaunchHelperEnvironment+"=1",
			"TEAMUP_TEST_CODEX_UNIX_HOME="+home,
		),
		ExpectedVersion: PinnedVersion,
		ConnectTimeout:  time.Second,
		CloseGrace:      time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	socketPath := controller.UnixSocketPath()
	if socketPath == "" || filepath.Base(socketPath) != "app.sock" {
		t.Fatalf("socket path=%q", socketPath)
	}
	parent := filepath.Dir(socketPath)
	parentInfo, err := os.Stat(parent)
	if err != nil {
		t.Fatalf("stat runtime directory: %v", err)
	}
	if parentInfo.Mode().Perm() != 0o700 {
		t.Fatalf("runtime directory mode=%v", parentInfo.Mode())
	}
	socketInfo, err := os.Lstat(socketPath)
	if err != nil {
		t.Fatalf("stat App Server socket: %v", err)
	}
	if socketInfo.Mode()&os.ModeSocket == 0 || socketInfo.Mode().Perm() != 0o600 {
		t.Fatalf("socket mode=%v", socketInfo.Mode())
	}
	if err = controller.Close(testContext(t)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-controller.Done():
	case <-time.After(time.Second):
		t.Fatal("owned App Server exit was not observable")
	}
	if _, err = os.Lstat(parent); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("runtime directory survived controller close: %v", err)
	}
}

func TestLaunchUnixRejectsInvalidOptionsBeforeStartingProcess(t *testing.T) {
	for _, options := range []LaunchOptions{
		{},
		{Executable: os.Args[0], Directory: "relative"},
		{Executable: os.Args[0], ExpectedVersion: "latest"},
		{Executable: os.Args[0], ConnectTimeout: 31 * time.Second},
		{Executable: os.Args[0], CloseGrace: 31 * time.Second},
	} {
		if _, err := LaunchUnix(context.Background(), options); err == nil {
			t.Fatalf("invalid options accepted: %+v", options)
		}
	}
}

// TestUnixLaunchHelperProcess is re-executed as the owned fake App Server. It
// is inert in the ordinary test process.
func TestUnixLaunchHelperProcess(t *testing.T) {
	if os.Getenv(unixLaunchHelperEnvironment) != "1" {
		return
	}
	endpoint := ""
	for index, argument := range os.Args {
		if argument == "--listen" && index+1 < len(os.Args) {
			endpoint = os.Args[index+1]
			break
		}
	}
	if !strings.HasPrefix(endpoint, "unix://") {
		os.Exit(21)
	}
	socketPath := strings.TrimPrefix(endpoint, "unix://")
	listener, err := net.Listen("unix", socketPath)
	if err != nil {
		os.Exit(22)
	}
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	done := make(chan struct{})
	var doneOnce sync.Once
	server := &http.Server{Handler: http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		connection, upgradeErr := upgrader.Upgrade(response, request, nil)
		if upgradeErr != nil {
			doneOnce.Do(func() { close(done) })
			return
		}
		defer connection.Close()
		defer doneOnce.Do(func() { close(done) })
		for {
			messageType, message, readErr := connection.ReadMessage()
			if readErr != nil {
				return
			}
			var requestEnvelope struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
			}
			if messageType != websocket.TextMessage || json.Unmarshal(message, &requestEnvelope) != nil {
				os.Exit(23)
			}
			switch requestEnvelope.Method {
			case "initialize":
				writeErr := connection.WriteJSON(map[string]any{
					"id": json.RawMessage(requestEnvelope.ID),
					"result": map[string]any{
						"userAgent": "codex-cli/" + PinnedVersion, "platformFamily": "unix",
						"platformOs": hostPlatformOS(), "codexHome": os.Getenv("TEAMUP_TEST_CODEX_UNIX_HOME"),
					},
				})
				if writeErr != nil {
					return
				}
			case "initialized":
			default:
				os.Exit(24)
			}
		}
	})}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGTERM)
	defer signal.Stop(signals)
	go func() {
		select {
		case <-done:
		case <-signals:
		}
		_ = server.Close()
	}()
	serveErr := server.Serve(listener)
	_ = listener.Close()
	if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
		os.Exit(25)
	}
	os.Exit(0)
}

// The launch the adapter uses carries the usage hooks to the controller.
func TestLaunchUnixCarriesTheUsageHooks(t *testing.T) {
	workspace := privateDir(t)
	home := privateDir(t)
	controller, err := LaunchUnix(testContext(t), LaunchOptions{
		Executable:        os.Args[0],
		Args:              []string{"-test.run=^TestUnixLaunchHelperProcess$", "--", "app-server"},
		Directory:         workspace,
		Environment:       append(os.Environ(), unixLaunchHelperEnvironment+"=1", "TEAMUP_TEST_CODEX_UNIX_HOME="+home),
		ExpectedVersion:   PinnedVersion,
		ConnectTimeout:    time.Second,
		CloseGrace:        time.Second,
		Usage:             func([]RuntimeLimitWindow) {},
		UsageUnauthorized: func(error) {},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer controller.Close(testContext(t))
	if controller.usage == nil || controller.usageUnauthorized == nil {
		t.Fatal("the launch dropped a usage hook")
	}
}

func TestLaunchStartupDeadlineStillReapsProcess(t *testing.T) {
	dir := t.TempDir()
	executable := filepath.Join(dir, "never-ready")
	const script = `#!/bin/sh
trap '' TERM
printf "%s" "${2#unix://}" > endpoint
while :; do :; done
`
	if err := os.WriteFile(executable, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	const startupLimit = 500 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), startupLimit)
	defer cancel()
	deadline, _ := ctx.Deadline()
	_, err := LaunchUnix(ctx, LaunchOptions{
		Executable: executable,
		Directory:  dir,
		CloseGrace: time.Second,
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("launch = %v, want deadline exceeded", err)
	}
	if overrun := time.Since(deadline); overrun > 250*time.Millisecond {
		t.Errorf("launch waited %v after its startup deadline", overrun)
	}
	identity, ok := nativeprocess.FailedLaunchIdentity(err)
	if !ok {
		t.Fatal("launch failure lost the started process identity")
	}
	socket, err := os.ReadFile(filepath.Join(dir, "endpoint"))
	if err != nil {
		t.Fatal(err)
	}
	runtimeDir := filepath.Dir(string(socket))
	cleanupDeadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(cleanupDeadline) {
		absent, err := nativeprocess.LocalObserver().Absent(identity)
		if err != nil {
			t.Fatal(err)
		}
		_, statErr := os.Stat(runtimeDir)
		if absent && errors.Is(statErr, os.ErrNotExist) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("Codex failed launch left native resources behind")
}
