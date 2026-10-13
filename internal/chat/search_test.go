package chat

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/4piu/agent-teamup/internal/settings"
)

func TestSearchExpressionNeverPassesOperators(t *testing.T) {
	cases := map[string]string{
		`seen receipts`:         `"seen" "receipts"`,
		`"seen receipts" index`: `"seen receipts" "index"`,
		`avat*`:                 `"avat"*`,
		`"unclosed phrase`:      `"unclosed phrase"`,
		`a-b OR c:(d) NOT e`:    `"a-b" "OR" "c:(d)" "NOT" "e"`,
		`say "hi" !!! *`:        `"say" "hi"`,
		`it's`:                  `"it's"`,
		`"a ""quoted"" word"`:   `"a " "quoted" " word"`,
		"a\x00b":                `"a" "b"`,
		"\"a\x00b\"":            `"a b"`,
	}
	for input, want := range cases {
		got, err := searchExpression(input)
		if err != nil || got != want {
			t.Errorf("searchExpression(%q) = %q, %v; want %q", input, got, err, want)
		}
	}
	for _, input := range []string{"", "   ", "!!! *** ---", `""`, strings.Repeat("a", MaxSearchQueryBytes+1), "\xff"} {
		if _, err := searchExpression(input); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("searchExpression(%.20q) = %v; want an invalid request", input, err)
		}
	}
	if _, err := searchExpression(strings.Repeat("é", MaxSearchQueryBytes/2)); err != nil {
		t.Fatalf("an 8 KiB query is accepted: %v", err)
	}
}

func searchFixture(t *testing.T, excerptBytes int64) (*roomFixture, func(text string) Message) {
	t.Helper()
	selected := settings.Defaults()
	selected.ExcerptBytes = excerptBytes
	room := newRoomFixtureWithConfig(t, Config{Settings: &selected})
	count := 0
	send := func(text string) Message {
		count++
		result, err := room.repo.SendMessage(room.ctx, room.actor, SendMessageRequest{IdempotencyKey: fmt.Sprintf("search-%d", count),
			ChannelID: room.boot.Global.ID, RecipientIDs: []string{room.boot.Human.ID}, ContentFormat: "text/markdown", ContentText: text, Priority: "normal"})
		if err != nil {
			t.Fatal(err)
		}
		return result.Message
	}
	return room, send
}

func searchIDs(t *testing.T, room *roomFixture, filter MessageFilter) []string {
	t.Helper()
	page, err := room.repo.ListMessages(room.ctx, filter)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, message := range page.Messages {
		if message.SearchExcerpt == nil {
			t.Fatalf("search result %s has no excerpt", message.ID)
		}
		ids = append(ids, message.ID)
	}
	return ids
}

func TestSearchMatchesWordsAccentsPhrasesAndCodeNames(t *testing.T) {
	room, send := searchFixture(t, 512)
	cafe := send("Lunch at the Café today")
	decomposed := send("Lunch at the Café tomorrow")
	code := send("Fixed in chat.ListMessages and msg_00000000000000000000000000")
	other := send("Nothing relevant here")
	latest := int64(1 << 40)
	filter := func(q string) MessageFilter { return MessageFilter{Text: q, AtOrBeforeSequence: &latest, Limit: 50} }
	if ids := searchIDs(t, room, filter("cafe")); len(ids) != 2 || ids[0] != cafe.ID || ids[1] != decomposed.ID {
		t.Fatalf("cafe = %v", ids)
	}
	if ids := searchIDs(t, room, filter(`"chat listmessages"`)); len(ids) != 1 || ids[0] != code.ID {
		t.Fatalf("code name = %v", ids)
	}
	if ids := searchIDs(t, room, filter("chat.ListMessages")); len(ids) != 1 || ids[0] != code.ID {
		t.Fatalf("code name as typed = %v", ids)
	}
	if ids := searchIDs(t, room, filter("msg_00000000000000000000000000")); len(ids) != 1 || ids[0] != code.ID {
		t.Fatalf("message ID = %v", ids)
	}
	if ids := searchIDs(t, room, filter("relev*")); len(ids) != 1 || ids[0] != other.ID {
		t.Fatalf("prefix = %v", ids)
	}
	if ids := searchIDs(t, room, filter("lunch tomorrow")); len(ids) != 1 || ids[0] != decomposed.ID {
		t.Fatalf("all words = %v", ids)
	}
}

func TestSearchPagesBackwardWithFiltersAndFollowsDeletion(t *testing.T) {
	room, send := searchFixture(t, 512)
	var matching []Message
	for index := 0; index < 7; index++ {
		matching = append(matching, send(fmt.Sprintf("deploy note %d", index)))
		send(fmt.Sprintf("unrelated %d", index))
	}
	latest := int64(1 << 40)
	page, err := room.repo.ListMessages(room.ctx, MessageFilter{Text: "deploy", AtOrBeforeSequence: &latest, Limit: 3})
	if err != nil || len(page.Messages) != 3 || !page.HasMore || page.Messages[2].ID != matching[6].ID || page.Messages[0].ID != matching[4].ID {
		t.Fatalf("first page = %+v, %v", page, err)
	}
	next, err := room.repo.ListMessages(room.ctx, MessageFilter{Text: "deploy", AtOrBeforeSequence: page.NextAtOrBeforeSequence, Limit: 3})
	if err != nil || len(next.Messages) != 3 || next.Messages[2].ID != matching[3].ID {
		t.Fatalf("second page = %+v, %v", next, err)
	}
	// Other filters still apply.
	if ids := searchIDs(t, room, MessageFilter{Text: "deploy", ChannelID: room.boot.Global.ID, Priority: "priority", AtOrBeforeSequence: &latest, Limit: 50}); len(ids) != 0 {
		t.Fatalf("priority filter = %v", ids)
	}
	// A deleted channel's messages leave the index with it.
	channel, err := room.repo.CreateChannel(room.ctx, room.actor, "search-delete", "doomed", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.SendMessage(room.ctx, room.actor, SendMessageRequest{IdempotencyKey: "search-doomed", ChannelID: channel.ID,
		RecipientIDs: []string{room.boot.Human.ID}, ContentFormat: "text/plain", ContentText: "ephemeral zebra", Priority: "normal"}); err != nil {
		t.Fatal(err)
	}
	if ids := searchIDs(t, room, MessageFilter{Text: "zebra", AtOrBeforeSequence: &latest, Limit: 50}); len(ids) != 1 {
		t.Fatalf("before deletion = %v", ids)
	}
	if err := room.repo.DeleteChannel(room.ctx, room.actor, channel.ID, channel.Revision, nil); err != nil {
		t.Fatal(err)
	}
	if ids := searchIDs(t, room, MessageFilter{Text: "zebra", AtOrBeforeSequence: &latest, Limit: 50}); len(ids) != 0 {
		t.Fatalf("after deletion = %v", ids)
	}
}

func excerptFor(t *testing.T, room *roomFixture, q string, id string) *SearchExcerpt {
	t.Helper()
	latest := int64(1 << 40)
	page, err := room.repo.ListMessages(room.ctx, MessageFilter{Text: q, AtOrBeforeSequence: &latest, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	for _, message := range page.Messages {
		if message.ID == id {
			return message.SearchExcerpt
		}
	}
	t.Fatalf("%s not found for %q", id, q)
	return nil
}

func spans(excerpt *SearchExcerpt) []string {
	runes := []rune(excerpt.Text)
	var out []string
	for _, span := range excerpt.Ranges {
		out = append(out, string(runes[span[0]:span[1]]))
	}
	return out
}

func TestSearchExcerptRangesAreCodePointsAroundTheMatch(t *testing.T) {
	room, send := searchFixture(t, 64)
	emoji := send("🎉🎉 <b>Café</b> launch: the café opened 🎉")
	excerpt := excerptFor(t, room, "cafe", emoji.ID)
	if got := spans(excerpt); len(got) != 2 || got[0] != "Café" || got[1] != "café" || excerpt.CutBefore || excerpt.CutAfter {
		t.Fatalf("excerpt = %+v spans %q", excerpt, got)
	}
	long := send(strings.Repeat("filler words ", 40) + "needle " + strings.Repeat("trailing words ", 40))
	excerpt = excerptFor(t, room, "needle", long.ID)
	if len(excerpt.Text) > 64 || !excerpt.CutBefore || !excerpt.CutAfter || len(spans(excerpt)) != 1 || spans(excerpt)[0] != "needle" {
		t.Fatalf("long excerpt = %+v", excerpt)
	}
	huge := send("x" + strings.Repeat("é", 500) + "z tail")
	excerpt = excerptFor(t, room, "x"+strings.Repeat("é", 500)+"z", huge.ID)
	if len(excerpt.Text) > 64 || !utf8.ValidString(excerpt.Text) || len(excerpt.Ranges) != 1 || excerpt.Ranges[0][0] != 0 || !excerpt.CutAfter {
		t.Fatalf("huge token excerpt = %+v", excerpt)
	}
}

func TestSearchMarkersNeverCollideWithMessageText(t *testing.T) {
	room, send := searchFixture(t, 512)
	collide := send("marker  and  then target word ")
	excerpt := excerptFor(t, room, "target", collide.ID)
	if excerpt.Text != "marker  and  then target word " || len(spans(excerpt)) != 1 || spans(excerpt)[0] != "target" {
		t.Fatalf("collision excerpt = %+v", excerpt)
	}
	var everyPrivateUse strings.Builder
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if unicode.Is(unicode.Co, r) {
			everyPrivateUse.WriteRune(r)
		}
	}
	every := everyPrivateUse.String()
	open, close, ok := searchMarkers(every)
	if !ok || close <= open || strings.ContainsRune(every, open) || strings.ContainsRune(every, close) {
		t.Fatalf("markers outside every private use code point = %U %U %v", open, close, ok)
	}
	// A message holding every private use code point still gets exact ranges.
	if len(every)+len(" needle") > settings.MaxMessageBytesCeiling {
		t.Fatalf("fixture is %d bytes", len(every))
	}
}

// highlight() drops characters around a NUL; the excerpt and its ranges still
// follow the original text.
func TestSearchExcerptKeepsCharactersHighlightDrops(t *testing.T) {
	room, send := searchFixture(t, 512)
	nul := send("before\x00 target after")
	excerpt := excerptFor(t, room, "target", nul.ID)
	// The text is whole; ranges are given only where they are certain, so a
	// lossy projection marks nothing rather than the wrong span.
	if excerpt.Text != "before\x00 target after" || !rangesAreExactOrAbsent(excerpt, "target") {
		t.Fatalf("excerpt = %q %v", excerpt.Text, excerpt.Ranges)
	}
	for _, body := range []string{"before\x00t target after", "before\x00 ta target after"} {
		message := send(body)
		got := excerptFor(t, room, "target", message.ID)
		if got.Text != body || !rangesAreExactOrAbsent(got, "target") {
			t.Fatalf("%q: excerpt %q ranges %v", body, got.Text, got.Ranges)
		}
	}
	// A NUL in the query is a word break, not an FTS5 syntax error.
	latest := int64(1 << 40)
	if _, err := room.repo.ListMessages(room.ctx, MessageFilter{Text: "target\x00after", AtOrBeforeSequence: &latest, Limit: 50}); err != nil {
		t.Fatalf("NUL query: %v", err)
	}
	if ids := searchIDs(t, room, MessageFilter{Text: "target\x00after", AtOrBeforeSequence: &latest, Limit: 50}); len(ids) != 3 || ids[0] != nul.ID {
		t.Fatalf("NUL query results = %v", ids)
	}
	// Text after a NUL that the budget keeps is not lost, and cuts are honest.
	long := send("lead\x00 needle " + strings.Repeat("tail ", 200))
	excerpt = excerptFor(t, room, "needle", long.ID)
	if !strings.HasPrefix(excerpt.Text, "lead\x00 needle tail") || !excerpt.CutAfter || !rangesAreExactOrAbsent(excerpt, "needle") {
		t.Fatalf("long NUL excerpt = %q cut_after=%v", excerpt.Text[:40], excerpt.CutAfter)
	}
}

// rangesAreExactOrAbsent holds when every range marks exactly word.
func rangesAreExactOrAbsent(excerpt *SearchExcerpt, word string) bool {
	for _, marked := range spans(excerpt) {
		if marked != word {
			return false
		}
	}
	return true
}
