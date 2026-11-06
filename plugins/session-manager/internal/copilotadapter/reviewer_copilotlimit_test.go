package copilotadapter

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
)

func reviewerLog(t *testing.T, lines ...string) sessionLog {
	t.Helper()
	path := filepath.Join(t.TempDir(), "events.jsonl")
	if err := os.WriteFile(path, []byte(nl(lines...)), 0600); err != nil {
		t.Fatal(err)
	}
	return sessionLog{path: path, ok: true}
}

func TestReviewerCopilotLimitAnyMatchingError(t *testing.T) {
	for _, tc := range []struct {
		name  string
		lines []string
		want  adapter.EventKind
	}{
		{"query_then_rate", []string{userLine, queryLine, rateLine}, adapter.Limited},
		{"rate_then_query", []string{userLine, rateLine, queryLine}, adapter.Limited},
		{"query_then_quota", []string{userLine, queryLine, quotaLine}, adapter.Limited},
		{"other_message_then_rate", []string{userLine, otherLine, rateLine}, adapter.Limited},
		{"query_only", []string{userLine, queryLine}, adapter.Idle},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := reviewerLog(t, tc.lines...).judge("review-request")
			if got.Kind != tc.want {
				t.Fatalf("kind=%v want=%v note=%q", got.Kind, tc.want, got.TraceNote)
			}
		})
	}
}

func TestReviewerCopilotLimitMissingAtResult(t *testing.T) {
	t.Setenv("COPILOT_HOME", t.TempDir())
	mark := markLog(ownedID)
	if !mark.ok || mark.start != 0 {
		t.Fatalf("missing baseline=%+v", mark)
	}
	got := mark.judge("review-request")
	if got.Kind != adapter.Idle || got.TraceNote != unreadableLogNote {
		t.Fatalf("missing at result: kind=%v note=%q want Idle and %q", got.Kind, got.TraceNote, unreadableLogNote)
	}
}

func TestReviewerCopilotLimitNotesKeepRequestIdentity(t *testing.T) {
	for _, tc := range []struct {
		name string
		mark sessionLog
	}{
		{"other_error", reviewerLog(t, userLine, queryLine)},
		{"unreadable_baseline", sessionLog{}},
		{"unreadable_result", sessionLog{path: filepath.Join(t.TempDir(), "absent"), start: 42, ok: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.mark.judge("review-request")
			if got.TraceNote == "" {
				t.Fatal("setup: no diagnostic")
			}
			if got.RequestID != "review-request" {
				t.Fatalf("note lost request identity: request=%q note=%q", got.RequestID, got.TraceNote)
			}
		})
	}
}
