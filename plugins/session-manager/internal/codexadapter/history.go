package codexadapter

import (
	"context"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/conversation"
)

func (a *Adapter) History(ctx context.Context, s adapter.Subject, folder string, q adapter.HistoryQuery) (adapter.HistoryPage, error) {
	home, err := conversation.Home("CODEX_HOME", ".codex")
	if err != nil {
		return adapter.HistoryPage{}, conversation.Failure("Codex", err)
	}
	cache := a.HistoryPaths
	if cache == nil {
		cache = &a.historyPaths
	}
	path, err := cache.Codex(ctx, home, s.Value)
	if err != nil {
		return adapter.HistoryPage{}, conversation.Failure("Codex", err)
	}
	p, err := conversation.ReadJSONL(ctx, path, "codex", s.Value, q)
	return p, conversation.Failure("Codex", err)
}
