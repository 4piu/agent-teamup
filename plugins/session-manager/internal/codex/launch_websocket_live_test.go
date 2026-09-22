//go:build linux

package codex

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// TestLiveCodexUnixWebSocketLaunch is an opt-in, model-free gate for the exact
// experimental transport. It proves the real CLI argument, initialization,
// owned process shutdown, and endpoint cleanup without creating a thread.
func TestLiveCodexUnixWebSocketLaunch(t *testing.T) {
	if os.Getenv("TEAMUP_RUN_CODEX_WEBSOCKET_LIVE") != "1" {
		t.Skip("set TEAMUP_RUN_CODEX_WEBSOCKET_LIVE=1 to run the model-free Codex Unix-WebSocket launch gate")
	}
	binaryName := os.Getenv("TEAMUP_CODEX_WEBSOCKET_BINARY")
	if binaryName == "" {
		binaryName = "codex"
	}
	expectedVersion := os.Getenv("TEAMUP_CODEX_WEBSOCKET_VERSION")
	if expectedVersion == "" {
		expectedVersion = PinnedVersion
	}
	binary, err := exec.LookPath(binaryName)
	if err != nil {
		t.Fatal(err)
	}
	binary, err = filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	gateCtx, cancelGate := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancelGate()
	controller, err := LaunchUnix(gateCtx, LaunchOptions{
		Executable: binary, Args: []string{"app-server"}, Directory: privateDir(t),
		Environment: os.Environ(), ExpectedVersion: expectedVersion,
		ConnectTimeout: 5 * time.Second, CloseGrace: 3 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	socketPath := controller.UnixSocketPath()
	if socketPath == "" {
		t.Fatal("real attachable controller omitted its private endpoint")
	}
	registry, err := NewAttachRegistry(filepath.Join(privateDir(t), "manager.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	lease, err := registry.Publish(attachTestBinding, socketPath, binary, expectedVersion, controller.cmd.Dir, controller.Done())
	if err != nil {
		t.Fatal(err)
	}
	if descriptor, loadErr := registry.Load(attachTestBinding); loadErr != nil || descriptor.SocketPath != socketPath || descriptor.CodexBinary != binary {
		t.Fatalf("live descriptor=%+v err=%v", descriptor, loadErr)
	}
	if err = controller.Close(gateCtx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-controller.Done():
	case <-gateCtx.Done():
		t.Fatal("real attachable App Server did not exit")
	}
	if _, err = os.Lstat(filepath.Dir(socketPath)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("real attachable runtime directory survived shutdown: %v", err)
	}
	if !waitForAttachCondition(time.Second, func() bool {
		_, loadErr := registry.Load(attachTestBinding)
		return loadErr != nil
	}) {
		t.Fatal("live attach descriptor survived controller shutdown")
	}
	if err = lease.Close(); err != nil {
		t.Fatal(err)
	}
}
