package opencodeadapter

import (
	"context"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/conversation"
	"os"
	"path/filepath"
)

func (a *Adapter) History(ctx context.Context, s adapter.Subject, folder string, q adapter.HistoryQuery) (adapter.HistoryPage, error) {
	home := os.Getenv("XDG_DATA_HOME")
	if home == "" {
		h, err := os.UserHomeDir()
		if err != nil {
			return adapter.HistoryPage{}, conversation.Failure("OpenCode", err)
		}
		home = filepath.Join(h, ".local", "share")
	}
	p, err := conversation.ReadOpenCode(ctx, filepath.Join(home, "opencode", "opencode.db"), s.Value, q)
	return p, conversation.Failure("OpenCode", err)
}
