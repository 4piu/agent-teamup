package codexadapter

import (
	"context"
	"encoding/json"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	"os"
	"path/filepath"
	"reflect"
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
	script := `#!/usr/bin/env python3
import json,sys
frames=json.load(open("frames.json"))
platform_os = "macos" if sys.platform == "darwin" else "linux"
for line in sys.stdin:
    msg=json.loads(line)
    if msg.get("method")=="initialize":
        print(json.dumps({"id":msg["id"],"result":{"userAgent":"codex/0.165.0","platformOs":platform_os,"codexHome":"/scratch"}}),flush=True)
    elif msg.get("method")=="initialized":
        for frame in frames: print(json.dumps(frame,separators=(",",":")),flush=True)
`
	executable := filepath.Join(root, "fake-codex")
	if err = os.WriteFile(executable, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	controller, err := codex.Launch(ctx, codex.LaunchOptions{Executable: executable, Directory: root, CloseGrace: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer controller.Close(context.Background())
	n := &envelopeNative{limitNative: &limitNative{notifyingNative: &notifyingNative{fakeNative: fake()}}, controller: controller}
	a := &Adapter{Project: "/project", Launch: func(context.Context, codex.LaunchOptions) (Native, error) { return n, nil }}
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
