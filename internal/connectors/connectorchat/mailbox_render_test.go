package connectorchat

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/4piu/agent-teamup/internal/chat"
)

func renderTestMessage(id string, sequence int64, channel, timestamp, body string) map[string]any {
	return map[string]any{"id": id, "accepted_sequence": json.Number(strconv.FormatInt(sequence, 10)), "sender_member_id": "mem_sender", "channel_id": channel,
		"recipient_member_ids": []string{"mem_other", "mem_self"}, "priority": "normal", "complete": len(body) <= 512, "created_at": timestamp,
		"content": map[string]any{"format": "text/plain", "text": body}, "read_state": []any{map[string]any{"member_id": "mem_other", "state": "acknowledged"}, map[string]any{"member_id": "mem_self", "state": "unread"}}}
}

func renderTestNotice(id string, sequence int64, body string) map[string]any {
	return map[string]any{"id": id, "sequence": sequence, "kind": "delivery_closed", "created_at": "2026-10-11T00:00:00Z", "state": "unread",
		"body": map[string]any{"message_id": "msg_gone", "channel_id": "chn_gone", "channel_name": "old", "recipient_member_id": "mem_other", "recipient_label": "Other", "closed_reason": "channel_deleted", "excerpt": body, "excerpt_of_bytes": len(body)}}
}

func renderTestReplyNotice(id string, sequence int64, kind string) map[string]any {
	body := map[string]any{"kind": kind, "message_id": "msg_reply", "channel_id": "chn_a", "channel_name": "alpha", "reply_by": "2026-10-25T09:00:00Z", "excerpt": "please reply", "text_bytes": 20}
	if kind == "reply_requested" {
		body["sender_member_id"] = "mem_sender"
		body["sender_label"] = "Sender snapshot"
	} else {
		return renderTestCoreReplyOverdueNotice(id, sequence, &chat.Reason{Code: "working", Summary: "Working"})
	}
	return map[string]any{"id": id, "sequence": sequence, "kind": kind, "created_at": "2026-10-25T09:00:01Z", "state": "unread", "body": body}
}

func renderTestCoreReplyOverdueNotice(id string, sequence int64, reason *chat.Reason) map[string]any {
	body := chat.ReplyOverdueNotice{Kind: "reply_overdue", MessageID: "msg_reply", ChannelID: "chn_a", ChannelName: "alpha", RecipientMemberID: "mem_other", RecipientLabel: "Other snapshot", ReplyBy: "2026-10-25T09:00:00Z", Excerpt: "please reply", TextBytes: 20, Reminded: true, ReadState: "read", Presence: "online", ActivityStatus: "idle", ActivityReason: reason}
	data, err := json.Marshal(body)
	if err != nil {
		panic(err)
	}
	var document map[string]any
	if err := json.Unmarshal(data, &document); err != nil {
		panic(err)
	}
	return map[string]any{"id": id, "sequence": sequence, "kind": "reply_overdue", "created_at": "2026-10-25T09:00:01Z", "state": "unread", "body": document}
}

func renderTestPresentation() MailboxPresentation {
	return MailboxPresentation{SelfMemberID: "mem_self", Members: []Member{{ID: "mem_self", DisplayName: "Me"}, {ID: "mem_sender", DisplayName: "Sender"}, {ID: "mem_other", DisplayName: "Other"}},
		ChannelNames: map[string]string{"chn_a": "alpha", "chn_b": "beta"}, ExcerptBytes: 512, MaxBytes: 64 << 10, EncodedSize: renderTestFrameSize}
}

// The test encoder includes both a bridge envelope and its actual newline.
// Quotes, controls and non-ASCII text are measured by encoding, never by rune
// counts or by a guessed constant subtracted from the budget.
func renderTestFrameSize(text string) (int, error) {
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	err := encoder.Encode(map[string]any{"version": 1, "kind": "response", "id": "request-id", "payload": map[string]string{"text": text}})
	return encoded.Len(), err
}

func TestRenderMailboxPreservesMixedSequenceAndChannelDateSegments(t *testing.T) {
	page := MailboxPage{Messages: []map[string]any{
		renderTestMessage("msg_a", 10, "chn_a", "2026-10-10T23:59:00Z", "first"),
		renderTestMessage("msg_b", 12, "chn_b", "2026-10-11T00:01:00Z", "third"),
		renderTestMessage("msg_c", 13, "chn_a", "2026-10-11T00:02:00Z", "fourth"),
	}, Notices: []map[string]any{renderTestNotice("ntc_a", 11, "second")}, NextAfterSequence: 13}
	page.Messages[1]["priority"] = "urgent"
	page.Messages[1]["reply_to_message_id"] = "msg_a"
	result, err := RenderMailboxPage(page, MailboxRequest{}, renderTestPresentation())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(result.PresentedIDs, []string{"msg_a", "ntc_a", "msg_b", "msg_c"}) {
		t.Fatal(result.PresentedIDs)
	}
	prior := -1
	for _, marker := range []string{"2026-10-10 UTC", "#alpha chn_a", "[msg_a] 23:59 Sender → you, Other", "2026-10-11 UTC", "# Notices", "[ntc_a]", "#beta chn_b", "[msg_b] 00:01 Sender → you, Other · PRIORITY · re msg_a", "#alpha chn_a", "[msg_c]"} {
		next := strings.Index(result.Text[prior+1:], marker)
		if next < 0 {
			t.Fatalf("missing or reordered %q:\n%s", marker, result.Text)
		}
		prior += next + 1
	}
	for _, identity := range []string{"Me = mem_self", "Sender = mem_sender", "Other = mem_other"} {
		if strings.Count(result.Text, identity) != 1 {
			t.Fatalf("legend %q: %s", identity, result.Text)
		}
	}
	if result.HasMore || result.NextAfterSequence != 13 || result.Oversized {
		t.Fatalf("result = %+v", result)
	}
}

func TestRenderMailboxCompleteAccountsForExpandedMentions(t *testing.T) {
	p := renderTestPresentation()
	p.ExcerptBytes = 8
	p.Members = append(p.Members, Member{ID: "mem_named", DisplayName: "A Very Long Current Name"})
	message := renderTestMessage("msg_expand", 1, "chn_a", "2026-10-11T00:00:00Z", "@x")
	message["mentions"] = []any{mention(0, 2, "member", "mem_named", "x", "active")}
	result, err := RenderMailboxPage(MailboxPage{Messages: []map[string]any{message}}, MailboxRequest{}, p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result.Text, "[complete: false]") || !strings.Contains(result.Text, "[excerpt: true") {
		t.Fatal(result.Text)
	}
}

func TestRenderMailboxCompleteAccountsForContractedMentions(t *testing.T) {
	p := renderTestPresentation()
	p.ExcerptBytes = 8
	p.Members = append(p.Members, Member{ID: "mem_named", DisplayName: "A"})
	body := "@" + strings.Repeat("x", 600)
	message := renderTestMessage("msg_contract", 1, "chn_a", "2026-10-11T00:00:00Z", body)
	message["mentions"] = []any{mention(0, len(body), "member", "mem_named", "A very long stored name", "active")}
	result, err := RenderMailboxPage(MailboxPage{Messages: []map[string]any{message}}, MailboxRequest{}, p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result.Text, "[complete: true]") || strings.Contains(result.Text, "[excerpt: true") {
		t.Fatal(result.Text)
	}
}

func TestRenderMailboxContinuationStopsAtLastPresentedMixedItem(t *testing.T) {
	p := renderTestPresentation()
	first := renderTestMessage("msg_first", 10, "chn_a", "2026-10-11T00:00:00Z", "first")
	notice := renderTestNotice("ntc_middle", 11, "middle")
	last := renderTestMessage("msg_last", 12, "chn_a", "2026-10-11T00:00:00Z", strings.Repeat("large", 200))
	p.ExcerptBytes = 2048
	prefix, err := RenderMailboxPage(MailboxPage{Messages: []map[string]any{first}, Notices: []map[string]any{notice}, HasMore: true}, MailboxRequest{AfterSequence: 9}, p)
	if err != nil {
		t.Fatal(err)
	}
	p.MaxBytes = prefix.EncodedBytes
	page := MailboxPage{Messages: []map[string]any{first, last}, Notices: []map[string]any{notice}, NextAfterSequence: 12}
	result, err := RenderMailboxPage(page, MailboxRequest{AfterSequence: 9}, p)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(result.PresentedIDs, []string{"msg_first", "ntc_middle"}) || result.NextAfterSequence != 11 || !result.HasMore {
		t.Fatalf("result = %+v", result)
	}
	if !strings.Contains(result.Text, "after_sequence=11") || strings.Contains(result.Text, "msg_last") {
		t.Fatal(result.Text)
	}
	if result.EncodedBytes != p.MaxBytes {
		t.Fatalf("budget = %d, result = %d", p.MaxBytes, result.EncodedBytes)
	}
	next, err := RenderMailboxPage(MailboxPage{Messages: []map[string]any{last}, NextAfterSequence: 12}, MailboxRequest{AfterSequence: result.NextAfterSequence}, p)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(next.PresentedIDs, []string{"msg_last"}) {
		t.Fatal(next.PresentedIDs)
	}
	if !strings.Contains(next.Text, "Sender = mem_sender") {
		t.Fatal("next page is not independently addressable")
	}
}

func TestRenderMailboxMeasuresEscapedOutputAndEveryFooter(t *testing.T) {
	p := renderTestPresentation()
	p.ExcerptBytes = 2048
	page := MailboxPage{Messages: []map[string]any{
		renderTestMessage("msg_a", 1, "chn_a", "2026-10-11T00:00:00Z", strings.Repeat("\"\x00\\", 40)),
		renderTestMessage("msg_b", 2, "chn_a", "2026-10-11T00:00:00Z", "next"),
	}}
	first, err := RenderMailboxPage(MailboxPage{Messages: page.Messages[:1], HasMore: true}, MailboxRequest{}, p)
	if err != nil {
		t.Fatal(err)
	}
	if first.EncodedBytes <= len(first.Text) {
		t.Fatal("test did not exercise JSON expansion")
	}
	p.MaxBytes = first.EncodedBytes
	got, err := RenderMailboxPage(page, MailboxRequest{}, p)
	if err != nil {
		t.Fatal(err)
	}
	measured, _ := renderTestFrameSize(got.Text)
	if got.EncodedBytes != measured || got.EncodedBytes > p.MaxBytes || got.Oversized {
		t.Fatalf("not the actual frame size: %+v", got)
	}
	// A sufficiently long filter makes the continuation footer larger than a
	// second short message: the final prefix can fit even if the first cannot.
	page.Messages[0]["content"] = map[string]any{"text": "x"}
	query := MailboxRequest{ChannelID: "chn_" + strings.Repeat("a", 100)}
	p.MaxBytes = 64 << 10
	all, err := RenderMailboxPage(page, query, p)
	if err != nil {
		t.Fatal(err)
	}
	one, err := RenderMailboxPage(MailboxPage{Messages: page.Messages[:1], HasMore: true}, query, p)
	if err != nil {
		t.Fatal(err)
	}
	if all.EncodedBytes >= one.EncodedBytes {
		t.Fatalf("fixture footer did not shrink: %d >= %d", all.EncodedBytes, one.EncodedBytes)
	}
	p.MaxBytes = all.EncodedBytes
	got, err = RenderMailboxPage(page, query, p)
	if err != nil || got.Oversized || len(got.PresentedIDs) != 2 {
		t.Fatalf("stopped at a non-fitting earlier prefix: %+v, %v", got, err)
	}
}

func TestRenderMailboxUTF8ExcerptsAndWholeOversizedRead(t *testing.T) {
	p := renderTestPresentation()
	p.ExcerptBytes = 5
	document := renderTestMessage("msg_unicode", 1, "chn_a", "2026-10-11T03:45:00+02:00", "é🙂終\"\x00")
	document["complete"] = false
	page, err := RenderMailboxPage(MailboxPage{Messages: []map[string]any{document}}, MailboxRequest{}, p)
	if err != nil {
		t.Fatal(err)
	}
	if !utf8.ValidString(page.Text) || !strings.Contains(page.Text, "\né\n[complete: false]\n[excerpt: true, 11 bytes in full; read message msg_unicode]") || strings.Contains(page.Text, "🙂") || !strings.Contains(page.Text, "01:45") {
		t.Fatal(page.Text)
	}
	p.MaxBytes = 1 // a later-lowered setting: the whole item must still return
	whole, err := RenderFullMessage(document, p)
	if err != nil {
		t.Fatal(err)
	}
	if !whole.Oversized || !strings.Contains(whole.Text, "é🙂終\"\x00") || strings.Contains(whole.Text, "[excerpt:") || !strings.Contains(whole.Text, "oversized result") {
		t.Fatalf("whole read = %+v", whole)
	}
	measured, _ := renderTestFrameSize(whole.Text)
	if whole.EncodedBytes != measured || whole.EncodedBytes <= p.MaxBytes {
		t.Fatal("oversized capacity was not derived from the item")
	}
}

func TestRenderMailboxDisambiguatesNamesAndOmitsSoleSelfRecipient(t *testing.T) {
	p := renderTestPresentation()
	p.Members = []Member{{ID: "mem_aaaaaaaa_shared00", DisplayName: "Twin"}, {ID: "mem_bbbbbbbb_shared00", DisplayName: "Twin"}, {ID: "mem_self", DisplayName: "you"}}
	message := renderTestMessage("msg_twin", 1, "chn_a", "2026-10-11T00:00:00Z", "hi")
	message["sender_member_id"] = "mem_aaaaaaaa_shared00"
	message["recipient_member_ids"] = []string{"mem_bbbbbbbb_shared00", "mem_self"}
	message["read_state"] = nil
	result, err := RenderMailboxPage(MailboxPage{Messages: []map[string]any{message}}, MailboxRequest{}, p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result.Text, "Twin [a_shared00] = mem_aaaaaaaa_shared00") || !strings.Contains(result.Text, "Twin [b_shared00] = mem_bbbbbbbb_shared00") {
		t.Fatal(result.Text)
	}
	message["recipient_member_ids"] = []string{"mem_self"}
	result, err = RenderMailboxPage(MailboxPage{Messages: []map[string]any{message}}, MailboxRequest{}, p)
	if err != nil || strings.Contains(result.Text, " → ") {
		t.Fatalf("sole-self recipients: %s, %v", result.Text, err)
	}
	if !strings.Contains(result.Text, "read state: not tracked") {
		t.Fatal(result.Text)
	}
}

func TestRenderMailboxEmptyCursorAndDefiniteInvalidInput(t *testing.T) {
	p := renderTestPresentation()
	result, err := RenderMailboxPage(MailboxPage{NextAfterSequence: 99}, MailboxRequest{AfterSequence: 17}, p)
	if err != nil || result.NextAfterSequence != 17 || len(result.PresentedIDs) != 0 || result.HasMore {
		t.Fatalf("empty = %+v, %v", result, err)
	}
	message := renderTestMessage("msg_a", 1, "chn_a", "2026-10-11T00:00:00Z", "hi")
	for _, page := range []MailboxPage{{Messages: []map[string]any{message, message}}, {Messages: []map[string]any{{"id": "msg_missing"}}}} {
		if _, err := RenderMailboxPage(page, MailboxRequest{}, p); err == nil {
			t.Fatal("invalid page was silently accepted")
		}
	}
	failure := errors.New("encode actual frame failed")
	p.EncodedSize = func(string) (int, error) { return 0, failure }
	if _, err := RenderMailboxPage(MailboxPage{}, MailboxRequest{}, p); !errors.Is(err, failure) {
		t.Fatal(err)
	}
}

func TestRenderMailboxNaturalNameCannotDuplicateAGeneratedLabel(t *testing.T) {
	p := renderTestPresentation()
	p.Members = []Member{
		{ID: "mem_aaaaaaaa_shared00", DisplayName: "Twin"},
		{ID: "mem_bbbbbbbb_shared00", DisplayName: "Twin"},
		{ID: "mem_cccccccc_shared00", DisplayName: "Twin [a_shared00]"},
	}
	message := renderTestMessage("msg_names", 1, "chn_a", "2026-10-11T00:00:00Z", "hi")
	message["sender_member_id"] = p.Members[0].ID
	message["recipient_member_ids"] = []string{p.Members[1].ID, p.Members[2].ID}
	message["read_state"] = []any{}
	result, err := RenderMailboxPage(MailboxPage{Messages: []map[string]any{message}}, MailboxRequest{}, p)
	if err != nil {
		t.Fatal(err)
	}
	for _, member := range p.Members {
		label := member.DisplayName + " [" + member.ID + "]"
		if !strings.Contains(result.Text, label+" = "+member.ID) {
			t.Fatalf("ambiguous identity label for %s: %s", member.ID, result.Text)
		}
	}
}

func TestRenderMailboxReadStateAndWholePrivateNotice(t *testing.T) {
	p := renderTestPresentation()
	message := renderTestMessage("msg_states", 1, "chn_a", "2026-10-11T00:00:00Z", "hi")
	message["read_state"] = []any{
		map[string]any{"member_id": "mem_other", "state": "closed", "closed_reason": "recipient_dismissed"},
		map[string]any{"member_id": "mem_self", "state": "acknowledged"},
	}
	result, err := RenderFullMessage(message, p)
	if err != nil || !strings.Contains(result.Text, "Read: Me.") || !strings.Contains(result.Text, "Closed: Other (recipient_dismissed).") {
		t.Fatalf("read state: %s, %v", result.Text, err)
	}
	notice := renderTestNotice("ntc_whole", 2, "the stored notice excerpt")
	notice["body"].(map[string]any)["excerpt_of_bytes"] = 500
	p.MaxBytes, p.ExcerptBytes = 1, 1
	result, err = RenderFullNotice(notice, p)
	if err != nil || !result.Oversized || !strings.Contains(result.Text, "the stored notice excerpt") || !strings.Contains(result.Text, "original message msg_gone") {
		t.Fatalf("whole notice: %+v, %v", result, err)
	}
	if !reflect.DeepEqual(result.PresentedIDs, []string{"ntc_whole"}) {
		t.Fatal(result.PresentedIDs)
	}
}

func TestRenderMailboxUnnamedChannelAndNoticeClosingWording(t *testing.T) {
	p := renderTestPresentation()
	message := renderTestMessage("msg_unnamed", 1, "chn_unknown", "2026-10-11T00:00:00Z", "hi")
	notice := renderTestNotice("ntc_close", 2, "excerpt")
	for _, reason := range []string{"recipient_dismissed", "channel_deleted"} {
		notice["body"].(map[string]any)["closed_reason"] = reason
		result, err := RenderMailboxPage(MailboxPage{Messages: []map[string]any{message}, Notices: []map[string]any{notice}}, MailboxRequest{}, p)
		if err != nil {
			t.Fatal(err)
		}
		want := "before the recipient was dismissed."
		if reason == "channel_deleted" {
			want = "before the channel was deleted."
		}
		if !strings.Contains(result.Text, "\n#chn_unknown\n") || !strings.Contains(result.Text, want) {
			t.Fatal(result.Text)
		}
	}
}

func TestRenderMailboxReplyNoticeBodies(t *testing.T) {
	p := renderTestPresentation()
	requested := renderTestReplyNotice("ntc_requested", 1, "reply_requested")
	overdue := renderTestReplyNotice("ntc_overdue", 2, "reply_overdue")
	result, err := RenderMailboxPage(MailboxPage{Notices: []map[string]any{requested, overdue}}, MailboxRequest{}, p)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Sender asked for a reply by 09:00.\nplease reply",
		"No reply from Other by 09:00. They read it and stopped without replying.\nplease reply",
		"[excerpt: true, 20 bytes in full; original message msg_reply]",
	} {
		if !strings.Contains(result.Text, want) {
			t.Fatalf("missing %q:\n%s", want, result.Text)
		}
	}
}

func TestRenderMailboxReplyOverdueStatePrecedence(t *testing.T) {
	p := renderTestPresentation()
	tests := []struct {
		name string
		set  map[string]any
		want string
	}{
		{"offline", map[string]any{"presence": "offline", "paused": true, "activity_status": "unavailable", "activity_reason": map[string]any{"code": "away", "summary": "away"}, "read_state": "unread"}, "They're offline"},
		{"paused", map[string]any{"presence": "online", "paused": true, "activity_status": "unavailable", "activity_reason": map[string]any{"code": "away", "summary": "away"}, "read_state": "unread"}, "They're paused"},
		{"unavailable reason", map[string]any{"activity_status": "unavailable", "activity_reason": map[string]any{"code": "away", "summary": "away"}, "read_state": "unread"}, "They're unavailable: away"},
		{"unavailable empty reason", map[string]any{"activity_status": "unavailable", "activity_reason": map[string]any{"code": "away", "summary": ""}, "read_state": "unread"}, "They're unavailable"},
		{"unread", map[string]any{"activity_status": "idle", "read_state": "unread"}, "They haven't read it"},
		{"unread before busy", map[string]any{"activity_status": "busy", "read_state": "unread"}, "They haven't read it"},
		{"busy", map[string]any{"activity_status": "busy", "read_state": "read"}, "They read it and are still working"},
		{"waiting", map[string]any{"activity_status": "waiting", "read_state": "read"}, "They read it and are still working"},
		{"idle", map[string]any{"activity_status": "idle", "read_state": "read"}, "They read it and stopped without replying"},
		{"unknown", map[string]any{"activity_status": "unknown", "read_state": "read"}, "Their state is unknown"},
	}
	for index, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			notice := renderTestReplyNotice("ntc_state_"+strconv.Itoa(index), int64(index+1), "reply_overdue")
			body := notice["body"].(map[string]any)
			for key, value := range test.set {
				body[key] = value
			}
			result, err := RenderFullNotice(notice, p)
			if err != nil || !strings.Contains(result.Text, test.want+".") {
				t.Fatalf("text=%q err=%v", result.Text, err)
			}
		})
	}
}

func TestRenderMailboxReplyOverdueStructuredActivityReason(t *testing.T) {
	notice := renderTestCoreReplyOverdueNotice("ntc_reason", 1, &chat.Reason{Code: "away", Summary: "Back after lunch"})
	notice["body"].(map[string]any)["activity_status"] = "unavailable"
	result, err := RenderFullNotice(notice, renderTestPresentation())
	if err != nil || !strings.Contains(result.Text, "They're unavailable: Back after lunch.") {
		t.Fatalf("text=%q err=%v", result.Text, err)
	}
	notice = renderTestCoreReplyOverdueNotice("ntc_empty_reason", 2, &chat.Reason{Code: "away"})
	notice["body"].(map[string]any)["activity_status"] = "unavailable"
	result, err = RenderFullNotice(notice, renderTestPresentation())
	if err != nil || !strings.Contains(result.Text, "They're unavailable.") {
		t.Fatalf("text=%q err=%v", result.Text, err)
	}
}

func TestRenderMailboxReplyNoticeDifferentDayAndRequiredFields(t *testing.T) {
	p := renderTestPresentation()
	notice := renderTestReplyNotice("ntc_date", 1, "reply_requested")
	notice["body"].(map[string]any)["reply_by"] = "2026-10-26T09:00:00Z"
	result, err := RenderFullNotice(notice, p)
	if err != nil || !strings.Contains(result.Text, "asked for a reply by Oct 26, 09:00.") {
		t.Fatalf("text=%q err=%v", result.Text, err)
	}
	for _, remove := range []string{"sender_member_id", "reply_by", "text_bytes"} {
		broken := renderTestReplyNotice("ntc_broken", 2, "reply_requested")
		delete(broken["body"].(map[string]any), remove)
		if _, err := RenderFullNotice(broken, p); err == nil {
			t.Fatalf("missing %s was accepted", remove)
		}
	}
}

func TestRenderMailboxReplyOverdueRejectsMalformedFields(t *testing.T) {
	p := renderTestPresentation()
	for _, tc := range []struct {
		name   string
		remove string
		set    map[string]any
	}{
		{name: "kind", remove: "kind"},
		{name: "kind mismatch", set: map[string]any{"kind": "reply_requested"}},
		{name: "recipient label", remove: "recipient_label"},
		{name: "reply by", remove: "reply_by"},
		{name: "reminded", remove: "reminded"},
		{name: "paused", remove: "paused"},
		{name: "read state missing", remove: "read_state"},
		{name: "read state", set: map[string]any{"read_state": "seen"}},
		{name: "presence missing", remove: "presence"},
		{name: "presence", set: map[string]any{"presence": "unknown"}},
		{name: "activity status missing", remove: "activity_status"},
		{name: "activity status", set: map[string]any{"activity_status": "done"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			notice := renderTestReplyNotice("ntc_malformed", 1, "reply_overdue")
			body := notice["body"].(map[string]any)
			delete(body, tc.remove)
			for key, value := range tc.set {
				body[key] = value
			}
			if _, err := RenderFullNotice(notice, p); err == nil {
				t.Fatal("malformed reply_overdue was accepted")
			}
		})
	}
	unknown := renderTestReplyNotice("ntc_unknown", 2, "reply_overdue")
	unknown["kind"] = "mystery"
	unknown["body"].(map[string]any)["kind"] = "mystery"
	if _, err := RenderFullNotice(unknown, p); err == nil {
		t.Fatal("unknown notice kind was accepted")
	}
}
