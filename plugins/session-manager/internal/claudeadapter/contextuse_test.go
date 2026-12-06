package claudeadapter

import (
	"context"
	"encoding/json"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter/adaptertest"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claude"
	"testing"
)

func TestContextuseClaudeRecordedFrames(t *testing.T) {
	var options claude.LaunchOptions
	a := &Adapter{ConfigDir: t.TempDir(), Project: adaptertest.Project(t, t.TempDir()), Launch: func(_ context.Context, o claude.LaunchOptions) (Native, error) {
		options = o
		return &fakeNative{done: make(chan struct{})}, nil
	}}
	s, err := a.Create(context.Background(), a.Project, nil, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	events, err := a.Start(context.Background(), adapter.Launch{Subject: s, Folder: a.Project})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Stop(context.Background(), s)
	if options.Frame == nil {
		t.Fatal("no live frame observer")
	}
	// F-CONTEXT Claude Code 2.1.302. Child usage must not replace the root.
	options.Frame(json.RawMessage(`{"type":"assistant","parent_tool_use_id":null,"message":{"model":"claude-haiku-5-5","usage":{"input_tokens":2,"cache_creation_input_tokens":9034,"cache_read_input_tokens":10836,"output_tokens":4}}}`))
	options.Frame(json.RawMessage(`{"type":"assistant","parent_tool_use_id":"child","message":{"model":"child","usage":{"input_tokens":999,"cache_creation_input_tokens":0,"cache_read_input_tokens":0}}}`))
	select {
	case e := <-events:
		t.Fatalf("emitted before result: %+v", e)
	default:
	}
	for _, result := range []string{`{"type":"result","modelUsage":{"claude-haiku-5-5":{"contextWindow":1000000}}}`, `{"type":"result"}`} {
		options.Frame(json.RawMessage(result))
		e := <-events
		if e.Kind != adapter.Context || e.Context == nil || e.Context.UsedTokens != 19872 {
			t.Fatalf("%+v", e)
		}
		if result == `{"type":"result"}` {
			if e.Context.WindowTokens != nil {
				t.Fatal(e.Context)
			}
		} else if e.Context.WindowTokens == nil || *e.Context.WindowTokens != 1000000 {
			t.Fatal(e.Context)
		}
	}
}
