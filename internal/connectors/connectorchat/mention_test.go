package connectorchat

import (
	"encoding/json"
	"strings"
	"testing"
)

func sendWithMentions(text string, mentions ...MentionInput) SendRequest {
	return SendRequest{IdempotencyKey: "k", ChannelID: "chn_00000000000000000000000000", RecipientMemberIDs: []string{"mem_00000000000000000000000001"},
		Text: text, Mentions: mentions}
}

func encodedMentions(t *testing.T, request SendRequest) []mentionSpan {
	t.Helper()
	body, _, err := EncodeSend(request)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	var wire struct {
		Mentions []mentionSpan `json:"mentions"`
	}
	if err := json.Unmarshal(body, &wire); err != nil {
		t.Fatal(err)
	}
	return wire.Mentions
}

// Each entry selects one literal occurrence, counted from the start of the
// text; the connector computes code points and sorts the spans.
func TestEncodeSendResolvesAgentMentions(t *testing.T) {
	alice, bob := "mem_00000000000000000000000004", "mem_00000000000000000000000008"
	text := "`@Sam` in code, then ✅ @Sam and @Sam, see #core"
	got := encodedMentions(t, sendWithMentions(text,
		MentionInput{Text: "#core", ChannelID: "chn_0000000000000000000000000c"},
		MentionInput{Text: "@Sam", Occurrence: 3, MemberID: bob},
		MentionInput{Text: "@Sam", Occurrence: 2, MemberID: alice},
	))
	runes := []rune(text)
	if len(got) != 3 || string(runes[got[0].Start:got[0].Start+got[0].Length]) != "@Sam" || got[0].ID != alice ||
		got[1].ID != bob || got[1].Start <= got[0].Start || got[2].Kind != "channel" || got[2].Length != 5 {
		t.Fatalf("spans = %+v", got)
	}
	// Code points, not bytes: ✅ is three bytes and one code point.
	if want := strings.Index(text, "✅ @Sam") + len("✅ "); got[0].Start == want {
		t.Fatalf("start %d counts bytes", got[0].Start)
	}
	// Two members can share a label; the ID decides.
	same := encodedMentions(t, sendWithMentions("@Sam and @Sam",
		MentionInput{Text: "@Sam", MemberID: alice}, MentionInput{Text: "@Sam", Occurrence: 2, MemberID: bob}))
	if same[0].ID != alice || same[1].ID != bob || same[1].Start != 9 {
		t.Fatalf("shared label = %+v", same)
	}
	// A plain send carries no mentions key at all.
	body, _, err := EncodeSend(sendWithMentions("plain"))
	if err != nil || strings.Contains(string(body), "mentions") {
		t.Fatalf("plain = %s, %v", body, err)
	}
}

func TestEncodeSendRefusesUnresolvableMentions(t *testing.T) {
	member, channel := "mem_00000000000000000000000004", "chn_0000000000000000000000000c"
	for name, mentions := range map[string][]MentionInput{
		"unmatched text":      {{Text: "@Nobody", MemberID: member}},
		"too few occurrences": {{Text: "@Sam", Occurrence: 3, MemberID: member}},
		"no ID":               {{Text: "@Sam"}},
		"two IDs":             {{Text: "@Sam", MemberID: member, ChannelID: channel}},
		"empty text":          {{Text: "", MemberID: member}},
		"overlapping entries": {{Text: "@Sam and", MemberID: member}, {Text: "@Sam", MemberID: member}},
		"the same span twice": {{Text: "@Sam", MemberID: member}, {Text: "@Sam", Occurrence: 1, MemberID: member}},
	} {
		if _, _, err := EncodeSend(sendWithMentions("@Sam and @Sam", mentions...)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// The agent form is the only one: raw spans, explicit null and an
// occurrence below 1 are refused when decoded, on every agent path.
func TestMentionInputDecodesStrictly(t *testing.T) {
	for _, raw := range []string{
		`{"start":0,"length":4,"kind":"member","id":"mem_00000000000000000000000004"}`,
		`{"text":"@Sam","member_id":null}`,
		`{"text":null,"member_id":"mem_00000000000000000000000004"}`,
		`{"text":"@Sam","occurrence":null,"member_id":"mem_00000000000000000000000004"}`,
		`{"text":"@Sam","occurrence":0,"member_id":"mem_00000000000000000000000004"}`,
		`null`,
	} {
		send := `{"idempotency_key":"k","channel_id":"chn_00000000000000000000000000","recipient_member_ids":["mem_00000000000000000000000001"],"text":"@Sam","mentions":[` + raw + `]}`
		if err := validateOneCallInput("send", []byte(send)); err == nil {
			t.Errorf("validator accepted %s", raw)
		}
		var typed SendRequest
		if err := json.Unmarshal([]byte(send), &typed); err == nil {
			t.Errorf("typed decode accepted %s", raw)
		}
	}
	ok := `{"idempotency_key":"k","channel_id":"chn_00000000000000000000000000","recipient_member_ids":["mem_00000000000000000000000001"],"text":"@Sam","mentions":[{"text":"@Sam","member_id":"mem_00000000000000000000000004"}]}`
	if err := validateOneCallInput("send", []byte(ok)); err != nil {
		t.Fatalf("absent occurrence refused: %v", err)
	}
	// The list itself: null is refused, not read as absent; absent and []
	// stay plain sends.
	base := `{"idempotency_key":"k","channel_id":"chn_00000000000000000000000000","recipient_member_ids":["mem_00000000000000000000000001"],"text":"@Sam"`
	if err := validateOneCallInput("send", []byte(base+`,"mentions":null}`)); err == nil {
		t.Error("validator accepted a null mentions list")
	}
	var typed SendRequest
	if err := json.Unmarshal([]byte(base+`,"mentions":null}`), &typed); err == nil {
		t.Error("typed decode accepted a null mentions list")
	}
	for _, plain := range []string{base + `}`, base + `,"mentions":[]}`} {
		var request SendRequest
		if err := json.Unmarshal([]byte(plain), &request); err != nil || len(request.Mentions) != 0 {
			t.Fatalf("%s = %+v, %v", plain, request, err)
		}
		body, _, err := EncodeSend(request)
		if err != nil || strings.Contains(string(body), "mentions") {
			t.Fatalf("plain body = %s, %v", body, err)
		}
	}
}

func mentionMessage(text string, mentions ...map[string]any) map[string]any {
	message := renderTestMessage("msg_m", 7, "chn_a", "2026-10-15T09:00:00Z", text)
	message["mentions"] = mentions
	return message
}

func mention(start, length int, kind, id string, name any, state string) map[string]any {
	return map[string]any{"start": start, "length": length, "kind": kind, "id": id, "name": name, "state": state, "source": "author"}
}

// Agents see current names: from the presentation snapshot, else the
// mention's wire name; a deleted channel keeps its stored span text.
func TestRenderedMessagesShowCurrentMentionNames(t *testing.T) {
	text := "@OldOther, @Stranger: see #oldalpha and #gone"
	message := mentionMessage(text,
		mention(0, 9, "member", "mem_other", "Wire name", "active"),
		mention(11, 9, "member", "mem_absent", "Renamed stranger", "dismissed"),
		mention(26, 9, "channel", "chn_a", "wire alpha", "active"),
		mention(40, 5, "channel", "chn_deleted", nil, "deleted"),
	)
	got, err := RenderFullMessage(message, renderTestPresentation())
	want := "@Other, @Renamed stranger: see #alpha and #gone\n"
	if err != nil || !strings.Contains(got.Text, want) {
		t.Fatalf("rendered = %q, %v; want %q", got.Text, err, want)
	}
	size, _ := renderTestPresentation().EncodedSize(got.Text)
	if size != got.EncodedBytes {
		t.Fatalf("frame size %d != %d", size, got.EncodedBytes)
	}
	// An inbox excerpt cuts the rendered text, and counts its full length.
	long := "@OldOther " + strings.Repeat("x", 600)
	p := renderTestPresentation()
	page, err := RenderMailboxPage(MailboxPage{Messages: []map[string]any{mentionMessage(long, mention(0, 9, "member", "mem_other", nil, "active"))}}, MailboxRequest{}, p)
	if err != nil || !strings.Contains(page.Text, "\n@Other xxx") || !strings.Contains(page.Text, "[excerpt: true, 607 bytes in full;") {
		t.Fatalf("inbox = %q, %v", page.Text, err)
	}
}

// Search excerpts substitute names too; highlights shift after a longer
// name, grow over a renamed span they touch, and merge when they meet.
func TestSearchExcerptMapsHighlightsThroughNames(t *testing.T) {
	// The excerpt starts at code point 4 of "abc @OldOther fixes zebra stripes".
	excerpt := map[string]any{"text": "@OldOther fixes zebra stripes", "text_start": 4,
		"ranges": [][]int{{2, 5}, {16, 21}}, "cut_before": true, "cut_after": false}
	message := mentionMessage("abc @OldOther fixes zebra stripes", mention(4, 9, "member", "mem_other", nil, "active"))
	message["search_excerpt"] = excerpt
	got, err := RenderHistoryPage(HistoryPage{Messages: []map[string]any{message}}, HistoryRequest{Query: "zebra"}, renderTestPresentation())
	if err != nil || !strings.Contains(got.Text, "…⟦@Other⟧ fixes ⟦zebra⟧ stripes\n") {
		t.Fatalf("search = %q, %v", got.Text, err)
	}
	spans := [][4]int{{0, 9, 0, 6}}
	if merged := mapExcerptRanges([][2]int{{1, 3}, {8, 10}, {10, 12}}, spans); len(merged) != 1 || merged[0] != [2]int{0, 9} {
		t.Fatalf("merged = %v", merged)
	}
	if shifted := mapExcerptRanges([][2]int{{10, 15}}, spans); shifted[0] != [2]int{7, 12} {
		t.Fatalf("shifted = %v", shifted)
	}
	// A span the excerpt would split is a broken core response.
	message["search_excerpt"] = map[string]any{"text": "OldOther fixes", "text_start": 5, "ranges": [][]int{}, "cut_before": true, "cut_after": true}
	if _, err := RenderHistoryPage(HistoryPage{Messages: []map[string]any{message}}, HistoryRequest{Query: "zebra"}, renderTestPresentation()); err == nil {
		t.Fatal("a split span was rendered")
	}
}

// A refusal names the caller's own entry, not its position after sorting.
func TestMentionRefusalNamesTheCallersEntry(t *testing.T) {
	_, _, err := EncodeSend(sendWithMentions("#c @Sam",
		MentionInput{Text: "@Sam", MemberID: "mem_00000000000000000000000004"},
		MentionInput{Text: "#c", MemberID: "mem_00000000000000000000000004"}))
	if err == nil || !strings.HasPrefix(err.Error(), "mention 2:") {
		t.Fatalf("err = %v", err)
	}
	_, _, err = EncodeSend(sendWithMentions("#c @Sam",
		MentionInput{Text: "@Sam", MemberID: "mem_00000000000000000000000004"},
		MentionInput{Text: "#c", ChannelID: "chn_bad"}))
	if err == nil || !strings.HasPrefix(err.Error(), "mention 2: channel_id") {
		t.Fatalf("err = %v", err)
	}
}
