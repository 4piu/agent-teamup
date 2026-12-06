package codexadapter

import (
	"context"
	"encoding/json"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter/adaptertest"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	"github.com/4piu/agent-teamup/testenv"
	"github.com/gorilla/websocket"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

type envelopeNative struct {
	*limitNative
	controller *codex.Controller
}

func (n *envelopeNative) WaitNotificationAfter(ctx context.Context, seq uint64) (codex.Notification, error) {
	return n.controller.WaitNotificationAfter(ctx, seq)
}
func TestLimitedTracePreservesTheNativeEnvelope(t *testing.T) {
	root := t.TempDir()
	frames := []map[string]any{}
	for i, v := range []struct{ method, params string }{{"turn/started", startedParams()}, {"error", refusalErrorParams()}, {"turn/completed", completedParams("failed", refusedError())}} {
		var params any
		if err := json.Unmarshal([]byte(v.params), &params); err != nil {
			t.Fatal(err)
		}
		frames = append(frames, map[string]any{"method": v.method, "params": params, "emittedAtMs": int64(1793936129425 + i)})
	}
	data, err := json.Marshal(frames)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(root, "frames.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEAMUP_TEST_CODEX_ENVELOPE", "1")

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	controller, err := codex.LaunchUnix(ctx, codex.LaunchOptions{Executable: executable, Directory: root, Args: []string{"app-server"}, CloseGrace: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer controller.Close(context.Background())
	n := &envelopeNative{limitNative: &limitNative{notifyingNative: &notifyingNative{fakeNative: fake()}}, controller: controller}
	a := &Adapter{Project: adaptertest.Project(t, "/project"), Launch: func(context.Context, codex.LaunchOptions) (Native, error) { return n, nil }}
	events, err := a.Start(ctx, adapter.Launch{Subject: adapter.Subject{Namespace: "codex", Value: threadID}, Folder: root})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Stop(context.Background(), adapter.Subject{})
	for _, kind := range []adapter.EventKind{adapter.Idle, adapter.Busy, adapter.Limited} {
		select {
		case e := <-events:
			if e.Kind != kind {
				t.Fatalf("kind %v want %v", e.Kind, kind)
			}
			if kind != adapter.Limited {
				continue
			}
			if len(e.RawFrames) != len(frames) {
				t.Fatalf("frames %d want %d", len(e.RawFrames), len(frames))
			}
			for i, raw := range e.RawFrames {
				var got, want any
				if err := json.Unmarshal(raw, &got); err != nil {
					t.Fatal(err)
				}
				expected, _ := json.Marshal(frames[i])
				json.Unmarshal(expected, &want)
				if !reflect.DeepEqual(got, want) {
					t.Errorf("native frame %d changed: got %s; want %s", i, raw, expected)
				}
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
}

func TestMain(m *testing.M) {
	testenv.ScrubHostHarness()
	if os.Getenv("TEAMUP_TEST_CODEX_ENVELOPE") != "1" {
		os.Exit(m.Run())
	}
	data, err := os.ReadFile("frames.json")
	if err != nil {
		os.Exit(2)
	}
	var frames []json.RawMessage
	if err := json.Unmarshal(data, &frames); err != nil {
		os.Exit(3)
	}
	cwd, err := os.Getwd()
	if err != nil {
		os.Exit(4)
	}
	platform := runtime.GOOS
	if platform == "darwin" {
		platform = "macos"
	}
	var endpoint string
	for i, arg := range os.Args {
		if arg == "--listen" && i+1 < len(os.Args) {
			endpoint = os.Args[i+1]
			break
		}
	}
	socket, ok := strings.CutPrefix(endpoint, "unix://")
	if !ok {
		os.Exit(5)
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		os.Exit(6)
	}
	upgrader := websocket.Upgrader{}
	server := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		connection, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer connection.Close()
		for {

			var msg struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
			}
			if err := connection.ReadJSON(&msg); err != nil {
				return
			}
			switch msg.Method {
			case "initialize":
				if err := connection.WriteJSON(map[string]any{"id": msg.ID, "result": map[string]string{"userAgent": "codex/0.165.0", "platformOs": platform, "codexHome": cwd}}); err != nil {
					return
				}
			case "initialized":
				for _, frame := range frames {
					if err := connection.WriteJSON(frame); err != nil {
						return
					}
				}
			}
		}
	})}
	if err := server.Serve(listener); err != nil {
		os.Exit(7)
	}
}
