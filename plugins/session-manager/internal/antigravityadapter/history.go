package antigravityadapter

import (
	"context"
	"os"
	"path/filepath"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/conversation"
)

func (*Adapter) History(ctx context.Context, s adapter.Subject, _ string, q adapter.HistoryQuery) (adapter.HistoryPage, error) {
	if !filepath.IsLocal(s.Value) || filepath.Base(s.Value) != s.Value || s.Value == "." {
		return adapter.HistoryPage{}, conversation.Failure("Antigravity", os.ErrNotExist)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return adapter.HistoryPage{}, conversation.Failure("Antigravity", err)
	}
	path := filepath.Join(home, ".gemini", "antigravity-cli", "brain", s.Value, ".system_generated", "logs", "transcript_full.jsonl")
	p, err := conversation.ReadJSONL(ctx, path, "antigravity", s.Value, q)
	return p, conversation.Failure("Antigravity", err)
}
