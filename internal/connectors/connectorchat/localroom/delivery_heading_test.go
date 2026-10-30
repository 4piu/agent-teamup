package localroom

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

// H-2: the serving snapshot's kind must reach the landing presentation, even
// when a private channel has a display name and a non-empty channel ID.
func TestDeliveryHeadingUsesSnapshotChannelKind(t *testing.T) {
	f := newActorFixture(t)
	if err := json.Unmarshal([]byte(`{"channels":[{"id":"private-id","name":"Teamup","kind":"private_mail"},{"id":"public-id","name":"general","kind":"public"}]}`), &f.room.contextSnapshot); err != nil {
		t.Fatal(err)
	}
	cfg := f.actor.settings()
	for _, tc := range []struct{ channel, where string }{
		{"private-id", "private"},
		{"public-id", "#general (public-id)"},
	} {
		msg := connectorchat.Message{ID: "message", ChannelID: tc.channel, SenderMemberID: "system", SenderLabel: "Teamup", CreatedAt: "2026-10-30T00:00:00Z"}
		batch := connectorchat.LandingBatch{ID: "batch", Shown: []connectorchat.ShownMessage{{ID: msg.ID}}, MessageBytes: cfg.MessageBytes, BatchBytes: cfg.BatchBytes}
		prompt, err := connectorchat.RebuildLanding(batch, []connectorchat.Message{msg}, cfg)
		if want := "— message · " + tc.where + " · Teamup · 00:00"; err != nil || !strings.Contains(prompt.Text, want) {
			t.Fatalf("snapshot channel %s: %q, error %v; want %q", tc.channel, prompt.Text, err, want)
		}
	}
}
