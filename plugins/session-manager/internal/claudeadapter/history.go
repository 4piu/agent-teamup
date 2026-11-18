package claudeadapter

import (
	"context"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/conversation"
	"os"
	"path/filepath"
)

func (a *Adapter) History(ctx context.Context, s adapter.Subject, folder string, q adapter.HistoryQuery) (adapter.HistoryPage, error) {
	path := a.transcriptPath(s.Value, folder)
	if _, err := os.Stat(path); os.IsNotExist(err) {
		paths, e := filepath.Glob(filepath.Join(a.ConfigDir, "projects", "*", s.Value+".jsonl"))
		if e == nil && len(paths) > 0 {
			path = paths[0]
		}
	}
	p, err := conversation.ReadJSONL(ctx, path, "claude", s.Value, q)
	return p, conversation.Failure("Claude Code", err)
}
