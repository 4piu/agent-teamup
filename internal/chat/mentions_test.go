package chat

import (
	"encoding/json"
	"errors"
	"github.com/4piu/agent-teamup/internal/settings"
	"strings"
	"testing"
)

// spanAt is the code-point span of the occurrence-th literal token in text.
func spanAt(t *testing.T, text, token string, occurrence int) (int, int) {
	t.Helper()
	runes, want := []rune(text), []rune(token)
	for start, seen := 0, 0; start+len(want) <= len(runes); start++ {
		if string(runes[start:start+len(want)]) == token {
			if seen++; seen == occurrence {
				return start, len(want)
			}
		}
	}
	t.Fatalf("no occurrence %d of %q in %q", occurrence, token, text)
	return 0, 0
}

func memberSpan(t *testing.T, text, token, memberID string) MentionSpan {
	start, length := spanAt(t, text, token, 1)
	return MentionSpan{Start: start, Length: length, Kind: "member", TargetID: memberID}
}

func channelSpan(t *testing.T, text, token, channelID string) MentionSpan {
	start, length := spanAt(t, text, token, 1)
	return MentionSpan{Start: start, Length: length, Kind: "channel", TargetID: channelID}
}

// mentionSend sends text with mentions from the agent to the human.
func mentionSend(t *testing.T, room *qaRoom, key, text string, mentions ...MentionSpan) SendMessageResult {
	t.Helper()
	request := basicMessageRequest(room.roomFixture, key, []string{room.boot.Human.ID})
	request.ContentText, request.Mentions = text, mentions
	result, err := room.repo.SendMessage(room.ctx, room.askerActor, request)
	if err != nil {
		t.Fatalf("send %s: %v", key, err)
	}
	return result
}

func renameMember(t *testing.T, room *qaRoom, memberID, name string) {
	t.Helper()
	member, err := room.repo.GetMember(room.ctx, memberID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.UpdateMemberMetadata(room.ctx, room.actor, memberID, member.Revision, name, ""); err != nil {
		t.Fatal(err)
	}
}

func TestMentionAdmissionValidation(t *testing.T) {
	room := newQARoom(t)
	human, global := room.boot.Human.ID, room.boot.Global.ID
	text := "Hi @Owner and #global, ✅ @Owner"
	first := memberSpan(t, text, "@Owner", human)
	cases := map[string][]MentionSpan{
		"unknown kind":         {{Start: first.Start, Length: first.Length, Kind: "role", TargetID: human}},
		"bad member ID":        {{Start: first.Start, Length: first.Length, Kind: "member", TargetID: "mem_x"}},
		"channel ID as member": {{Start: first.Start, Length: first.Length, Kind: "member", TargetID: global}},
		"one code point":       {{Start: first.Start, Length: 1, Kind: "member", TargetID: human}},
		"negative start":       {{Start: -1, Length: 3, Kind: "member", TargetID: human}},
		"past the end":         {{Start: len([]rune(text)) - 1, Length: 2, Kind: "member", TargetID: human}},
		"wrong sigil":          {{Start: first.Start + 1, Length: 5, Kind: "member", TargetID: human}},
		"hash for a member":    {channelSpan(t, text, "#global", human)},
		"overlap":              {first, {Start: first.Start + 1, Length: 3, Kind: "member", TargetID: human}},
		"unsorted":             {channelSpan(t, text, "#global", global), first},
		"unknown member":       {{Start: first.Start, Length: first.Length, Kind: "member", TargetID: "mem_00000000000000000000000000"}},
		"unknown channel":      {{Start: first.Start + 11, Length: 7, Kind: "channel", TargetID: "chn_00000000000000000000000000"}},
	}
	for name, mentions := range cases {
		t.Run(name, func(t *testing.T) {
			request := basicMessageRequest(room.roomFixture, "bad-"+strings.ReplaceAll(name, " ", "-"), []string{human})
			request.ContentText, request.Mentions = text, mentions
			if _, err := room.repo.SendMessage(room.ctx, room.askerActor, request); !errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("send = %v", err)
			}
		})
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM message_mentions", 0)
	// The existence refusal names the span itself, not only its position.
	unknown := basicMessageRequest(room.roomFixture, "unknown-named", []string{human})
	unknown.ContentText, unknown.Mentions = text, []MentionSpan{{Start: first.Start, Length: first.Length, Kind: "member", TargetID: "mem_00000000000000000000000000"}}
	if _, err := room.repo.SendMessage(room.ctx, room.askerActor, unknown); err == nil || !strings.Contains(err.Error(), `("@Owner" at code point 3) names no existing member`) {
		t.Fatalf("unknown target = %v", err)
	}
	// Code points, not bytes: the second @Owner follows a multi-byte ✅.
	second := MentionSpan{Kind: "member", TargetID: human}
	second.Start, second.Length = spanAt(t, text, "@Owner", 2)
	sent := mentionSend(t, room, "valid", text, first, channelSpan(t, text, "#global", global), second)
	if got := sent.Message.Mentions; len(got) != 3 || got[2].Start != second.Start || got[1].Kind != "channel" || got[0].Source != "author" {
		t.Fatalf("mentions = %+v", got)
	}
}

// A dismissed member and an archived channel can still be mentioned.
func TestMentionTargetsInAnyState(t *testing.T) {
	room := newQARoom(t)
	other := mustAttachAgent(t, room.roomFixture, "mention-dismissed")
	if _, err := dismissMember(room.roomFixture, room.actor, other.Member.ID); err != nil {
		t.Fatal(err)
	}
	channel, err := room.repo.CreateChannel(room.ctx, room.actor, "mention-archived", "old", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.ArchiveChannel(room.ctx, room.actor, channel.ID, channel.Revision); err != nil {
		t.Fatal(err)
	}
	text := "@gone and #old"
	sent := mentionSend(t, room, "states", text, memberSpan(t, text, "@gone", other.Member.ID), channelSpan(t, text, "#old", channel.ID))
	mentions := sent.Message.Mentions
	if mentions[0].State != "dismissed" || mentions[0].Name == nil || *mentions[0].Name != other.Member.DisplayName ||
		mentions[1].State != "archived" || mentions[1].Name == nil || *mentions[1].Name != "old" {
		t.Fatalf("mentions = %+v", mentions)
	}
}

func TestMentionDigestReplayAndRename(t *testing.T) {
	room := newQARoom(t)
	human := room.boot.Human.ID
	text := "Ask @Owner"
	request := basicMessageRequest(room.roomFixture, "digest", []string{human})
	request.ContentText, request.Mentions = text, []MentionSpan{memberSpan(t, text, "@Owner", human)}
	sent, err := room.repo.SendMessage(room.ctx, room.askerActor, request)
	if err != nil {
		t.Fatal(err)
	}
	// After a rename the exact send still replays: the stored text, and the
	// mention with the current name (A4: the receipt echoes the document).
	renameMember(t, room, human, "Renamed")
	replay, err := room.repo.SendMessage(room.ctx, room.askerActor, request)
	if err != nil || !replay.Replayed || replay.Message.ID != sent.Message.ID || replay.Message.ContentText != text ||
		*replay.Message.Mentions[0].Name != "Renamed" {
		t.Fatalf("replay = %+v, %v", replay, err)
	}
	// The same key without the mention, or with another, is a different request.
	for _, mentions := range [][]MentionSpan{nil, {{Start: 4, Length: 3, Kind: "member", TargetID: human}}} {
		changed := request
		changed.Mentions = mentions
		if _, err := room.repo.SendMessage(room.ctx, room.askerActor, changed); !errors.Is(err, ErrIdempotencyConflict) {
			t.Fatalf("changed mentions = %v", err)
		}
	}
	// A send without mentions digests exactly as before: no mentions key.
	plain, err := prepareMessageRequest(basicMessageRequest(room.roomFixture, "plain", []string{human}))
	if err != nil {
		t.Fatal(err)
	}
	empty := basicMessageRequest(room.roomFixture, "plain", []string{human})
	empty.Mentions = []MentionSpan{}
	emptied, err := prepareMessageRequest(empty)
	if err != nil || emptied.digest != plain.digest || plain.mentions != nil || plain.contentBytes() != int64(len("message plain")) {
		t.Fatalf("plain = %+v, empty = %+v, %v", plain, emptied, err)
	}
}

func TestMentionsShareTheContentBudget(t *testing.T) {
	room := newQARoom(t)
	human := room.boot.Human.ID
	text := "Questions for @Owner"
	mentions := []MentionSpan{memberSpan(t, text, "@Owner", human)}
	batch := sampleBatch(human)
	canonicalBatch, _ := canonicalQuestionBatch(batch)
	canonicalMention, _ := canonicalMentions(text, mentions)
	request := basicMessageRequest(room.roomFixture, "budget", []string{human})
	request.ContentText, request.QuestionBatch, request.Mentions = text, batch, mentions
	room.repo.settings.UpdateForTest(func(s *settings.Settings) {
		s.MaxMessageBytes = int64(len(text) + len(canonicalBatch) + len(canonicalMention))
	})
	sent, err := room.repo.SendMessage(room.ctx, room.askerActor, request)
	if err != nil {
		t.Fatalf("send at the limit = %v", err)
	}
	over := request
	over.IdempotencyKey, over.ContentText = "budget-over", text+"!"
	var limit *ErrMessageTooLarge
	if _, err := room.repo.SendMessage(room.ctx, room.askerActor, over); !errors.As(err, &limit) || limit.Setting != "max_message_bytes" {
		t.Fatalf("one byte over = %v", err)
	}
	room.repo.settings.UpdateForTest(func(s *settings.Settings) { s.MaxMessageBytes = 16 })
	if replay, err := room.repo.SendMessage(room.ctx, room.askerActor, request); err != nil || replay.Message.ID != sent.Message.ID {
		t.Fatalf("replay after lowering = %+v, %v", replay, err)
	}
}

func TestMentionsReadCurrentNamesAndDeletedChannels(t *testing.T) {
	room := newQARoom(t)
	human := room.boot.Human.ID
	channel, err := room.repo.CreateChannel(room.ctx, room.actor, "mention-target", "target", "")
	if err != nil {
		t.Fatal(err)
	}
	text := "@Owner see #target"
	sent := mentionSend(t, room, "read", text, memberSpan(t, text, "@Owner", human), channelSpan(t, text, "#target", channel.ID))
	renameMember(t, room, human, "Hooman")
	archived, err := room.repo.ArchiveChannel(room.ctx, room.actor, channel.ID, channel.Revision)
	if err != nil {
		t.Fatal(err)
	}
	read, err := room.repo.GetMessageFor(room.ctx, EventViewer{}, sent.Message.ID)
	if err != nil || *read.Mentions[0].Name != "Hooman" || read.Mentions[0].State != "active" || read.Mentions[1].State != "archived" {
		t.Fatalf("read = %+v, %v", read.Mentions, err)
	}
	// Deleting the mentioned channel keeps the annotation of a message in
	// another channel; it reads as deleted, with no name, and never fails.
	if err := room.repo.DeleteChannel(room.ctx, room.actor, channel.ID, archived.Revision, nil); err != nil {
		t.Fatal(err)
	}
	read, err = room.repo.GetMessageFor(room.ctx, EventViewer{}, sent.Message.ID)
	if err != nil || read.Mentions[1].State != "deleted" || read.Mentions[1].Name != nil || read.ContentText != text {
		t.Fatalf("after delete = %+v, %v", read.Mentions, err)
	}
	document, _ := json.Marshal(read.Document())
	if !strings.Contains(string(document), `"name":null,"state":"deleted"`) {
		t.Fatalf("document = %s", document)
	}
	page, err := room.repo.ListMessages(room.ctx, MessageFilter{Limit: 100})
	if err != nil || len(page.Messages) == 0 || page.Messages[len(page.Messages)-1].Mentions == nil {
		t.Fatalf("history = %+v, %v", page, err)
	}
	for _, message := range page.Messages {
		if message.Mentions == nil {
			t.Fatalf("history message %s has nil mentions", message.ID)
		}
	}
}

func TestMentionsAreImmutableAndPurgedWithTheirChannel(t *testing.T) {
	room := newQARoom(t)
	human := room.boot.Human.ID
	text := "@Owner"
	mentionSend(t, room, "immutable", text, memberSpan(t, text, "@Owner", human))
	if _, err := room.store.DB().Exec("UPDATE message_mentions SET start = 0, length = 3"); err == nil {
		t.Fatal("a mention was updated")
	}
	channel, err := room.repo.CreateChannel(room.ctx, room.actor, "mention-purge", "purge", "")
	if err != nil {
		t.Fatal(err)
	}
	request := basicMessageRequest(room.roomFixture, "purged", []string{human})
	request.ChannelID, request.ContentText, request.Mentions = channel.ID, text, []MentionSpan{memberSpan(t, text, "@Owner", human)}
	if _, err := room.repo.SendMessage(room.ctx, room.askerActor, request); err != nil {
		t.Fatal(err)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM message_mentions", 2)
	archived, err := room.repo.ArchiveChannel(room.ctx, room.actor, channel.ID, channel.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if err := room.repo.DeleteChannel(room.ctx, room.actor, channel.ID, archived.Revision, nil); err != nil {
		t.Fatal(err)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM message_mentions", 1)
	assertCount(t, room.store.DB(), "SELECT count(*) FROM pragma_foreign_key_check", 0)
}

func TestMentionsMemberFilterDedupesAndPages(t *testing.T) {
	room := newQARoom(t)
	human, agent := room.boot.Human.ID, room.asker.Member.ID
	twice := "@Owner and again @Owner"
	second := MentionSpan{Kind: "member", TargetID: human}
	second.Start, second.Length = spanAt(t, twice, "@Owner", 2)
	var want []string
	want = append(want, mentionSend(t, room, "twice", twice, memberSpan(t, twice, "@Owner", human), second).Message.ID)
	mentionSend(t, room, "other", "@agent", memberSpan(t, "@agent", "@agent", agent))
	mentionSend(t, room, "none", "no mention")
	want = append(want, mentionSend(t, room, "once", "hey @Owner", memberSpan(t, "hey @Owner", "@Owner", human)).Message.ID)
	var got []string
	filter := MessageFilter{MentionsMemberID: human, Limit: 1}
	for {
		page, err := room.repo.ListMessages(room.ctx, filter)
		if err != nil {
			t.Fatal(err)
		}
		for _, message := range page.Messages {
			got = append(got, message.ID)
		}
		if !page.HasMore {
			break
		}
		filter.AfterSequence = page.NextAfterSequence
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("mentions of the human = %v, want %v", got, want)
	}
	// It combines with the other filters.
	page, err := room.repo.ListMessages(room.ctx, MessageFilter{MentionsMemberID: human, SenderMemberID: human, Limit: 10})
	if err != nil || len(page.Messages) != 0 {
		t.Fatalf("combined = %+v, %v", page, err)
	}
	if _, err := room.repo.ListMessages(room.ctx, MessageFilter{MentionsMemberID: "nobody"}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("invalid filter = %v", err)
	}
}

// A3: an excerpt never splits a mention span. Each end shrinks to exclude
// a span it would cut, and widens only when the first match is inside it.
func TestSearchExcerptKeepsMentionSpansWhole(t *testing.T) {
	// No space between each span and its neighbour, so the word-start rule
	// cannot move a cut out of a span by itself.
	plain := []rune("intro words @LongNameHere/match word here and@Another-more text after")
	span := func(token string) [2]int {
		start := len([]rune(string(plain)[:strings.Index(string(plain), token)]))
		return [2]int{start, start + len([]rune(token))}
	}
	long, another, match := span("@LongNameHere"), span("@Another"), span("match")
	spans := [][2]int{long, another}
	splits := func(excerpt *SearchExcerpt, span [2]int) (left, right bool) {
		end := excerpt.TextStart + len([]rune(excerpt.Text))
		return span[0] < excerpt.TextStart && excerpt.TextStart < span[1], span[0] < end && end < span[1]
	}
	// Each case needs a budget whose plain cut really splits the span.
	for _, side := range []string{"left", "right"} {
		t.Run("the "+side+" end shrinks past a split span", func(t *testing.T) {
			target := long
			if side == "right" {
				target = another
			}
			found := false
			for limit := 4; limit <= 80 && !found; limit++ {
				plainCut := cutExcerpt(plain, [][2]int{match}, nil, limit)
				left, right := splits(plainCut, target)
				if (side == "left" && !left) || (side == "right" && !right) {
					continue
				}
				found = true
				excerpt := cutExcerpt(plain, [][2]int{match}, spans, limit)
				checkExcerpt(t, plain, excerpt, spans, match, limit)
				if len([]rune(excerpt.Text)) >= len([]rune(plainCut.Text)) {
					t.Fatalf("limit %d: %+v did not shrink from %+v", limit, excerpt, plainCut)
				}
			}
			if !found {
				t.Fatal("no budget splits the span; the case tests nothing")
			}
		})
	}
	t.Run("it widens only when the first match is inside the span", func(t *testing.T) {
		inside := [2]int{long[0] + 1, long[0] + 5}
		limit := 6
		excerpt := cutExcerpt(plain, [][2]int{inside}, spans, limit)
		if excerpt.TextStart != long[0] || excerpt.TextStart+len([]rune(excerpt.Text)) != long[1] {
			t.Fatalf("excerpt %+v is not exactly the matched span %v", excerpt, long)
		}
		if over := len(excerpt.Text) - limit; over <= 0 || over > long[1]-long[0] {
			t.Fatalf("widened by %d bytes", over)
		}
		if len(excerpt.Ranges) != 1 || excerpt.Ranges[0] != [2]int{1, 5} {
			t.Fatalf("ranges = %v", excerpt.Ranges)
		}
	})
	t.Run("no spans keeps the old cut", func(t *testing.T) {
		before := cutExcerpt(plain, [][2]int{match}, nil, 30)
		if before.TextStart == 0 || !before.CutBefore || len(before.Text) > 30 {
			t.Fatalf("excerpt = %+v", before)
		}
	})
}

// checkExcerpt asserts the A3 invariants: within the limit, no split span,
// the first match shown, and text_start and ranges on the final cut.
func checkExcerpt(t *testing.T, plain []rune, excerpt *SearchExcerpt, spans [][2]int, match [2]int, limit int) {
	t.Helper()
	end := excerpt.TextStart + len([]rune(excerpt.Text))
	if len(excerpt.Text) > limit || excerpt.Text == "" || string(plain[excerpt.TextStart:end]) != excerpt.Text {
		t.Fatalf("excerpt %+v is not a piece of the text within %d bytes", excerpt, limit)
	}
	for _, span := range spans {
		if (span[0] < excerpt.TextStart && excerpt.TextStart < span[1]) || (span[0] < end && end < span[1]) {
			t.Fatalf("excerpt %+v splits span %v", excerpt, span)
		}
	}
	if len(excerpt.Ranges) == 0 || excerpt.Ranges[0][0] != match[0]-excerpt.TextStart {
		t.Fatalf("excerpt %+v lost the first match %v", excerpt, match)
	}
	if excerpt.CutBefore != (excerpt.TextStart > 0) || excerpt.CutAfter != (end < len(plain)) {
		t.Fatalf("cut flags = %+v", excerpt)
	}
}

// Search returns text_start with the excerpt and never splits a mention.
func TestSearchExcerptCarriesTextStart(t *testing.T) {
	room := newQARoom(t)
	room.repo.settings.UpdateForTest(func(s *settings.Settings) { s.ExcerptBytes = 24 })
	human := room.boot.Human.ID
	text := strings.Repeat("filler ", 6) + "@Owner please review the zebra change"
	mentionSend(t, room, "search", text, memberSpan(t, text, "@Owner", human))
	page, err := room.repo.ListMessages(room.ctx, MessageFilter{Text: "zebra", Limit: 10})
	if err != nil || len(page.Messages) != 1 || page.Messages[0].SearchExcerpt == nil {
		t.Fatalf("search = %+v, %v", page, err)
	}
	excerpt := page.Messages[0].SearchExcerpt
	start, _ := spanAt(t, text, "@Owner", 1)
	if excerpt.TextStart <= 0 || string([]rune(text)[excerpt.TextStart:excerpt.TextStart+len([]rune(excerpt.Text))]) != excerpt.Text {
		t.Fatalf("excerpt = %+v", excerpt)
	}
	if excerpt.TextStart > start && excerpt.TextStart < start+6 {
		t.Fatalf("excerpt splits the mention: %+v", excerpt)
	}
	document, _ := json.Marshal(page.Messages[0].Document().SearchExcerpt)
	if !strings.Contains(string(document), `"text_start":`) {
		t.Fatalf("document = %s", document)
	}
}

// A4: a delivery-closed notice keeps the text as it was at closure.
func TestDeliveryClosedNoticeKeepsClosureText(t *testing.T) {
	room := newQARoom(t)
	human := room.boot.Human.ID
	recipient := mustAttachAgent(t, room.roomFixture, "mention-notice")
	text := "For @Owner"
	request := basicMessageRequest(room.roomFixture, "notice", []string{recipient.Member.ID})
	request.ContentText, request.Mentions = text, []MentionSpan{memberSpan(t, text, "@Owner", human)}
	if _, err := room.repo.SendMessage(room.ctx, room.askerActor, request); err != nil {
		t.Fatal(err)
	}
	if _, err := dismissMember(room.roomFixture, room.actor, recipient.Member.ID); err != nil {
		t.Fatal(err)
	}
	renameMember(t, room, human, "Renamed")
	var body string
	if err := room.store.DB().QueryRow("SELECT body_json FROM mailbox_notices WHERE owner_member_id = ?", room.asker.Member.ID).Scan(&body); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, `"excerpt":"For @Owner"`) {
		t.Fatalf("notice = %s", body)
	}
}
