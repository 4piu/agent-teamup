package copilotadapter

import (
	"context"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/conversation"
)

func (a *Adapter) History(ctx context.Context, s adapter.Subject, folder string, q adapter.HistoryQuery) (adapter.HistoryPage, error) {
	path, err := logPathFor(s.Value)
	if err != nil {
		return adapter.HistoryPage{}, conversation.Failure("Copilot", err)
	}
	p, err := conversation.ReadJSONL(ctx, path, "copilot", s.Value, q)
	return p, conversation.Failure("Copilot", err)
}
