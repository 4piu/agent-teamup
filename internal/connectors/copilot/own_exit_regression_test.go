package copilot

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/project"
)

// Exercise the post-ready exit paths with real private pipes and a disposable
// project. No native app or room server is started.
func TestOwnBridgeExitPaths(t *testing.T) {
	for _, mode := range []string{"eof", "goodbye", "caller_cancel", "output_closed", "output_closed_and_eof"} {
		t.Run(mode, func(t *testing.T) {
			connectorchat.ResetExitReasonForTest()
			t.Cleanup(connectorchat.ResetExitReasonForTest)
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			selected, err := project.Init(context.Background(), root)
			if err != nil {
				t.Fatal(err)
			}
			t.Chdir(root)
			input, peerInput := io.Pipe()
			defer input.Close()
			defer peerInput.Close()
			peerOutput, output, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer peerOutput.Close()
			defer output.Close()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- RunBridge(ctx, input, output) }()
			peer := NewEncoder(peerInput)
			hello, _ := json.Marshal(Hello{ChildGeneration: 1, SessionID: testCopilotSession, ProjectRoot: root, ExtensionPID: os.Getppid(), ExpectedRoomID: selected.Binding.ProjectID})
			if err := peer.Encode(Frame{Version: BridgeProtocolVersion, Kind: "hello", Payload: hello}); err != nil {
				t.Fatal(err)
			}
			var ready Frame
			if err := NewDecoder(peerOutput).Decode(&ready); err != nil || ready.Method != "bridge.ready" {
				t.Fatalf("ready=%+v %v", ready, err)
			}
			switch mode {
			case "eof":
				peerInput.Close()
			case "goodbye":
				if err := peer.Encode(Frame{Version: BridgeProtocolVersion, Kind: "goodbye"}); err != nil {
					t.Fatal(err)
				}
			case "caller_cancel":
				cancel()
			default:
				peerOutput.Close()
				if err := peer.Encode(Frame{Version: BridgeProtocolVersion, Kind: "request", ID: "ping", Method: "bridge.ping"}); err != nil {
					t.Fatal(err)
				}
				if mode == "output_closed_and_eof" {
					peerInput.Close()
				}
			}
			select {
			case err := <-done:
				switch mode {
				case "eof", "goodbye":
					if err != nil {
						t.Fatalf("clean %s exit=%v", mode, err)
					}
				case "caller_cancel":
					if !errors.Is(err, context.Canceled) {
						t.Fatalf("caller cancel=%v", err)
					}
				default:
					if err == nil || errors.Is(err, context.Canceled) {
						t.Fatalf("failed output would be classified as clean by CLI: %v", err)
					}
				}
				if mode != "caller_cancel" && connectorchat.ExitReason() == "" {
					t.Fatalf("%s exit left no reason for the closing line", mode)
				}
			case <-time.After(3 * time.Second):
				cancel()
				input.Close()
				peerOutput.Close()
				select {
				case <-done:
				case <-time.After(time.Second):
					t.Fatal("exit fixture failed to drain")
				}
				t.Fatal("bridge did not exit within bound")
			}
		})
	}
}
