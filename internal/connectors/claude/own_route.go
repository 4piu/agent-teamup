package claude

import (
	"context"
	"fmt"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

type ownRoute struct {
	kind       string
	diagnostic string
	handOver   func(context.Context, connectorchat.Prompt) error
}

// Selection and construction happen once at process start. A selected
// route's construction error never selects the next route.
func selectOwnRoute(lookup func(string) (string, bool)) ownRoute {
	getenv := func(key string) string { v, _ := lookup(key); return v }
	if _, set := lookup(claudeMessagingSocketEnvironment); set {
		submitter, err := NewSocketSubmitterFromEnvironment(getenv)
		if err != nil {
			return ownRoute{kind: "none", diagnostic: fmt.Sprintf("Claude Code's message socket isn't usable: %s.", err)}
		}
		return ownRoute{kind: "socket", handOver: func(ctx context.Context, prompt connectorchat.Prompt) error {
			return submitter.Submit(ctx, prompt.Text)
		}}
	}
	if pane, set := lookup("TMUX_PANE"); set {
		submitter, err := NewTmuxSubmitterFromEnvironment(getenv)
		if err != nil {
			return ownRoute{kind: "none", diagnostic: fmt.Sprintf("The tmux pane %s isn't usable: %s.", pane, err)}
		}
		return ownRoute{kind: "tmux", handOver: func(ctx context.Context, prompt connectorchat.Prompt) error {
			return submitter.Submit(ctx, prompt.Text)
		}}
	}
	return ownRoute{kind: "none", diagnostic: "Claude Code offers no way to receive mail in this session; read it with the inbox tool."}
}
