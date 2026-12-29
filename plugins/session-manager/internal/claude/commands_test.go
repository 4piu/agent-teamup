package claude

import (
	"context"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
)

func TestConversationClaudeCatalogBeforeFirstTurn(t *testing.T) {
	stream := newUnstartedClaude(t)
	type result struct {
		commands []adapter.AppCommand
		err      error
	}
	reply := make(chan result, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		commands, err := stream.Commands(ctx)
		reply <- result{commands, err}
	}()
	id, request := stream.next(t)
	if len(request) != 1 || request["subtype"] != "initialize" {
		t.Fatalf("initialize added request fields: %v", request)
	}
	stream.answer(t, success(id, `{"commands":[{"name":"context","description":"Context usage","argumentHint":""},{"name":"custom","description":"Custom","argumentHint":"text"}]}`))
	got := <-reply
	if got.err != nil || len(got.commands) != 2 || got.commands[0].Name != "context" ||
		got.commands[1].Hint != "text" || got.commands[1].Description != "Custom" || got.commands[1].Turn != nil {
		t.Fatalf("initialize catalog = %+v, %v", got.commands, got.err)
	}
}
