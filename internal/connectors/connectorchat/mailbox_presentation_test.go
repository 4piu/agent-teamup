package connectorchat

import (
	"testing"

	"github.com/4piu/agent-teamup/internal/settings"
)

func TestMailboxPresentationUsesTheSelectedProjectSettingsAndSnapshot(t *testing.T) {
	policy := settings.Defaults()
	policy.MaxToolResultBytes, policy.ExcerptBytes, policy.MaxMessageAttachments = 32<<10, 128, 1
	snapshot := map[string]any{"members": []Member{{ID: "mem_self", DisplayName: "Self"}},
		"channels": []map[string]string{{"id": "chn_a", "name": "alpha"}}}
	p, err := MailboxPresentationFromSnapshot("mem_self", snapshot, policy, renderTestFrameSize)
	if err != nil || p.MaxBytes != 32<<10 || p.ExcerptBytes != 128 || p.ChannelNames["chn_a"] != "alpha" || len(p.Members) != 1 || p.SelfMemberID != "mem_self" {
		t.Fatalf("presentation = %+v, %v", p, err)
	}
	if _, err := p.EncodedSize("hello"); err != nil {
		t.Fatal(err)
	}
	policy.MaxToolResultBytes = 0
	if _, err := MailboxPresentationFromSnapshot("mem_self", snapshot, policy, renderTestFrameSize); err == nil {
		t.Fatal("invalid explicit setting silently became a default")
	}
}
