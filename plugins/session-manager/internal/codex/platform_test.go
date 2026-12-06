package codex

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestInitializeRequiresMatchingPlatform(t *testing.T) {
	for _, osName := range []string{"linux", "macos", "windows"} {
		t.Run(osName, func(t *testing.T) {
			peer := &usageTransport{
				incoming: make(chan []byte, 16),
				sent:     make(chan map[string]json.RawMessage, 16),
				closed:   make(chan struct{}),
			}
			controller := newController(peer, "", time.Second, true)
			go controller.readLoop()
			t.Cleanup(func() { _ = controller.Close(context.Background()) })
			initialized := make(chan error, 1)
			go func() { initialized <- controller.initialize(context.Background()) }()
			identity, err := json.Marshal(map[string]string{
				"userAgent": "codex/0.165.0", "platformOs": osName, "codexHome": filepath.Join(t.TempDir(), ".codex"),
			})
			if err != nil {
				t.Fatal(err)
			}
			peer.answer(peer.next(t, "initialize"), string(identity))
			matches := runtime.GOOS == "linux" && osName == "linux" || runtime.GOOS == "darwin" && osName == "macos" || runtime.GOOS == "windows" && osName == "windows"
			if matches {
				peer.next(t, "initialized")
				if err := <-initialized; err != nil {
					t.Fatal(err)
				}
				return
			}
			var controllerError *ControllerError
			if err := <-initialized; !errors.As(err, &controllerError) || controllerError.Kind != ErrorProtocol ||
				controllerError.Message != "incompatible App Server identity" {
				t.Fatalf("mismatched platform: %v", err)
			}
		})
	}
}
