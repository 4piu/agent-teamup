package antigravityadapter

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
)

func TestHistoryReadsFullTranscriptWithoutLaunching(t *testing.T) {
	r := newRig(t, nil)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	s := adapter.Subject{Namespace: SubjectNamespace, Value: sessionUUID}
	dir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", s.Value, ".system_generated", "logs")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	entry := []byte("{\"type\":\"USER_INPUT\",\"step_index\":4,\"content\":\"fixture prompt\"}\n")
	if err := os.WriteFile(filepath.Join(dir, "transcript.jsonl"), entry, 0600); err != nil {
		t.Fatal(err)
	}

	_, err := r.History(ctx(t), s, r.Project, adapter.HistoryQuery{})
	var action *adapter.UserActionError
	if !errors.As(err, &action) || action.Text != "Antigravity has no saved history for this conversation." {
		t.Fatalf("missing full transcript: %v", err)
	}

	if err := os.WriteFile(filepath.Join(dir, "transcript_full.jsonl"), entry, 0600); err != nil {
		t.Fatal(err)
	}
	page, err := r.History(ctx(t), s, r.Project, adapter.HistoryQuery{})
	if err != nil || page.Conversation != s.Value || len(page.Items) != 1 ||
		page.Items[0].ID != "s4" || page.Items[0].Text != "fixture prompt" {
		t.Fatalf("full transcript: %+v, %v", page, err)
	}
	if got := r.logged(); len(got) != 0 {
		t.Fatalf("invoked native app: %v", got)
	}
}
