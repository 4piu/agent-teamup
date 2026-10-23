package connectorchat

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/settings"
)

type wakeContentFixture struct {
	page    MailboxPage
	policy  settings.Settings
	pending bool
	calls   int
}

func (f *wakeContentFixture) WakeMailbox(context.Context) (MailboxPage, settings.Settings, error) {
	f.calls++
	return f.page, f.policy, nil
}

func (f *wakeContentFixture) WakePresentationState() (map[string]any, bool) {
	return map[string]any{
		"members":  []Member{{ID: "mem_self", DisplayName: "Self"}, {ID: "mem_sender", DisplayName: "Sender"}},
		"channels": []map[string]any{{"id": "chn_test", "name": "test"}},
	}, f.pending
}

func completeWakeMessage() map[string]any {
	return map[string]any{
		"id": "msg_test", "accepted_sequence": int64(1), "sender_member_id": "mem_sender", "channel_id": "chn_test",
		"recipient_member_ids": []string{"mem_self"}, "priority": "normal", "complete": true,
		"created_at": time.Date(2026, 10, 23, 0, 0, 0, 0, time.UTC), "content": map[string]any{"text": "do the thing"},
		"read_state": []map[string]any{{"member_id": "mem_self", "state": "unread"}},
	}
}

func TestPrepareWakePromptUsesServingPolicyAndOrdinaryExcerptLimit(t *testing.T) {
	policy := settings.Defaults()
	policy.WakeInboxBytes = 8192
	document := completeWakeMessage()
	document["content"] = map[string]any{"text": strings.Repeat("a", 2045) + " @x"}
	document["mentions"] = []map[string]any{{"start": 2046, "length": 2, "kind": "member", "id": "mem_sender", "name": "Sender", "state": "active"}}
	fixture := &wakeContentFixture{page: MailboxPage{Messages: []map[string]any{document}}, policy: policy}
	wake := MailboxWake{MemberID: "mem_self", MailboxSummary: MailboxSummary{UnreadTotal: 1}}
	if got := PrepareWakePrompt(context.Background(), fixture, wake); got.Content != "" || fixture.calls != 1 {
		t.Fatalf("ordinary excerpt entered wake: %+v calls=%d", got, fixture.calls)
	}
	policy.ExcerptBytes = 4096
	fixture = &wakeContentFixture{page: MailboxPage{Messages: []map[string]any{document}}, policy: policy}
	if got := PrepareWakePrompt(context.Background(), fixture, wake); got.Content == "" || fixture.calls != 1 {
		t.Fatalf("serving policy not used: %+v calls=%d", got, fixture.calls)
	}
}

func TestPrepareWakePromptRequiresOneCompleteFittingPage(t *testing.T) {
	policy := settings.Defaults()
	wake := MailboxWake{MemberID: "mem_self", MailboxSummary: MailboxSummary{UnreadTotal: 1}}
	fixture := &wakeContentFixture{page: MailboxPage{Messages: []map[string]any{completeWakeMessage()}}, policy: policy}
	got := PrepareWakePrompt(context.Background(), fixture, wake)
	if fixture.calls != 1 || got.Content == "" || len(got.Content) > int(policy.WakeInboxBytes) {
		t.Fatalf("calls=%d prompt=%+v", fixture.calls, got)
	}
	for _, change := range []func(*wakeContentFixture){
		func(f *wakeContentFixture) { f.page.HasMore = true },
		func(f *wakeContentFixture) { f.page.Messages[0]["complete"] = false },
		func(f *wakeContentFixture) { f.pending = true },
		func(f *wakeContentFixture) { f.policy.WakeInboxBytes = 0 },
	} {
		fixture = &wakeContentFixture{page: MailboxPage{Messages: []map[string]any{completeWakeMessage()}}, policy: policy}
		change(fixture)
		if got := PrepareWakePrompt(context.Background(), fixture, wake); got.Content != "" || fixture.calls != 1 {
			t.Fatalf("ineligible prompt=%+v calls=%d", got, fixture.calls)
		}
	}
}
