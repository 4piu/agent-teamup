package copilotadapter

import (
	"context"
	"encoding/json"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/acp"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"os"
	"path/filepath"
	"testing"
)

func TestContextuseCopilotRecordedUpdates(t *testing.T) {
	project := t.TempDir()
	bin := filepath.Join(project, ".teamup/programs/core/teamup-core")
	if err := os.MkdirAll(filepath.Dir(bin), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, []byte("#!/bin/sh\ntrap 'exit 0' TERM\nprintf '%s\\n' '{\"url\":\"http://127.0.0.1:12345/mcp\"}'\nwhile :; do sleep 0.1; done\n"), 0755); err != nil {
		t.Fatal(err)
	}
	var options acp.LaunchOptions
	helper := helperLauncher(t, false, filepath.Join(project, "log"))
	a := &Adapter{Project: project, Executable: "/fake", Launch: func(ctx context.Context, o acp.LaunchOptions) (Native, error) { options = o; return helper(ctx, o) }}
	subject := adapter.Subject{Namespace: "copilot", Value: ownedID}
	events, err := a.Start(context.Background(), adapter.Launch{Subject: subject, Folder: project})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Stop(context.Background(), subject)
	takeEvent(t, events, adapter.Idle)
	if options.Update == nil {
		t.Fatal("no live update observer")
	}
	for _, used := range []int64{12318, 61543} {
		raw, _ := json.Marshal(map[string]any{"sessionId": ownedID, "update": map[string]any{"sessionUpdate": "usage_update", "used": used, "size": 200000}})
		options.Update(raw)
		e := <-events
		if e.Kind != adapter.Context || e.Context == nil || e.Context.UsedTokens != used || e.Context.WindowTokens == nil || *e.Context.WindowTokens != 200000 {
			t.Fatalf("event=%+v context=%+v", e, e.Context)
		}
	}
	options.Update(json.RawMessage(`{"sessionId":"someone-else","update":{"sessionUpdate":"usage_update","used":1,"size":2}}`))
	select {
	case e := <-events:
		t.Fatalf("foreign context: %+v", e)
	default:
	}
}
