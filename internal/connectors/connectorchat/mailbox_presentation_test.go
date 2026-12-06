package connectorchat

import (
	"path/filepath"
	"strings"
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

// Without a found attachment directory a read says the path is unavailable;
// it never prints a relative path that only looks like one.
func TestAttachmentLineWithoutDirectory(t *testing.T) {
	var text strings.Builder
	message := &renderMessage{Attachments: []renderAttachment{{ID: "att_00000000000000000000000000", FileName: "a.log", MediaType: "text/plain", SizeBytes: 3}}}
	writeRenderedAttachments(&text, message, "")
	if got := text.String(); got != "[attachment att_00000000000000000000000000 · a.log · text/plain · 3 bytes · path unavailable]\n" {
		t.Fatalf("line = %q", got)
	}
	text.Reset()
	writeRenderedAttachments(&text, message, "/p/.teamup/data/attachments")
	wantPath := filepath.Join("/p/.teamup/data/attachments", "att_00000000000000000000000000")
	if got := text.String(); !strings.HasSuffix(got, " · "+wantPath+"]\n") {
		t.Fatalf("line = %q", got)
	}
}

func TestMembersLineMarksAHumanWhoIsNotAvailable(t *testing.T) {
	busy := Member{ID: "mem_h", DisplayName: "Owner", Kind: "human"}
	busy.HumanStatus = &struct {
		State string `json:"state"`
	}{State: "busy"}
	available := busy
	available.HumanStatus = &struct {
		State string `json:"state"`
	}{State: "available"}
	agent := Member{ID: "mem_a", DisplayName: "Agent", Kind: "agent"}
	for _, tc := range []struct {
		members []Member
		id      string
		want    string
	}{{[]Member{busy, agent}, "mem_h", " (busy)"}, {[]Member{available}, "mem_h", ""}, {[]Member{busy, agent}, "mem_a", ""}} {
		if got := humanStatusSuffix(tc.members, tc.id); got != tc.want {
			t.Fatalf("suffix for %s = %q, want %q", tc.id, got, tc.want)
		}
	}
}
