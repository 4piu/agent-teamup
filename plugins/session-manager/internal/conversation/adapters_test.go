package conversation_test

import (
	"context"
	"database/sql"
	"errors"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claudeadapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codexadapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/copilotadapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/opencodeadapter"
	"os"
	"path/filepath"
	"testing"
)

func TestHistoryAdaptersReadDiskWithoutStartingApps(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	id := "session"
	t.Setenv("CODEX_HOME", filepath.Join(root, "codex"))
	t.Setenv("COPILOT_HOME", filepath.Join(root, "copilot"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(root, "data"))
	files := map[string]string{
		"claude/projects/fallback/session.jsonl":       `{"type":"user","uuid":"q","message":{"content":"question"}}`,
		"codex/sessions/2026/01/rollout-session.jsonl": `{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"question"}]}}`,
		"copilot/session-state/session/events.jsonl":   `{"type":"user.message","id":"q","data":{"content":"question"}}`,
	}
	for p, body := range files {
		path := filepath.Join(root, p)
		os.MkdirAll(filepath.Dir(path), 0700)
		if e := os.WriteFile(path, []byte(body+"\n"), 0600); e != nil {
			t.Fatal(e)
		}
	}
	path := filepath.Join(root, "data", "opencode", "opencode.db")
	os.MkdirAll(filepath.Dir(path), 0700)
	db, e := sql.Open("sqlite", path)
	if e != nil {
		t.Fatal(e)
	}
	_, e = db.Exec(`CREATE TABLE session_message(id TEXT,session_id TEXT,seq INTEGER,type TEXT,data TEXT);INSERT INTO session_message VALUES('q','session',1,'user','{"text":"question"}')`)
	db.Close()
	if e != nil {
		t.Fatal(e)
	}
	apps := []adapter.Adapter{&claudeadapter.Adapter{Executable: "/must-not-start", ConfigDir: filepath.Join(root, "claude")}, &codexadapter.Adapter{Executable: "/must-not-start"}, &copilotadapter.Adapter{Executable: "/must-not-start"}, &opencodeadapter.Adapter{Executable: "/must-not-start"}}
	for _, a := range apps {
		t.Run(a.ID(), func(t *testing.T) {
			p, e := a.History(ctx, adapter.Subject{Value: id}, "/unrelated", adapter.HistoryQuery{})
			if e != nil || len(p.Items) != 1 || p.Items[0].Text != "question" {
				t.Fatalf("%+v %v", p, e)
			}
			_, e = a.History(ctx, adapter.Subject{Value: "missing"}, "/unrelated", adapter.HistoryQuery{})
			var action *adapter.UserActionError
			if !errors.As(e, &action) {
				t.Fatalf("missing error: %v", e)
			}
		})
	}
	// A known Codex path is reused, then rediscovered when native archival moves it.
	a := apps[1]
	active := filepath.Join(root, "codex/sessions/2026/01/rollout-session.jsonl")
	archived := filepath.Join(root, "codex/archived_sessions/rollout-session.jsonl")
	os.MkdirAll(filepath.Dir(archived), 0700)
	if e := os.Rename(active, archived); e != nil {
		t.Fatal(e)
	}
	if p, e := a.History(ctx, adapter.Subject{Value: id}, "", adapter.HistoryQuery{}); e != nil || len(p.Items) != 1 {
		t.Fatalf("archive move: %+v %v", p, e)
	}
}
