package chat

import (
	"errors"
	"github.com/4piu/agent-teamup/internal/settings"
	"strings"
	"testing"
	"time"
)

// backfillRoom has the human, the agent asker and a second agent, and old
// messages with plain @Name text.
type backfillRoom struct {
	*qaRoom
	other AgentAttachment
}

func newBackfillRoom(t *testing.T) *backfillRoom {
	t.Helper()
	room := &backfillRoom{qaRoom: newQARoom(t)}
	room.other = mustAttachAgent(t, room.roomFixture, "backfill-other")
	renameMember(t, room.qaRoom, room.boot.Human.ID, "Hooman")
	renameMember(t, room.qaRoom, room.other.Member.ID, "Codex-PM")
	return room
}

func (room *backfillRoom) say(t *testing.T, key, text string) string {
	t.Helper()
	return mentionSend(t, room.qaRoom, key, text).Message.ID
}

func (room *backfillRoom) preview(t *testing.T, request BackfillRequest) BackfillPreview {
	t.Helper()
	request.Mode = "dry_run"
	preview, err := room.repo.PreviewMentionBackfill(room.ctx, room.actor, request)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	return preview
}

func currentNames() []BackfillRule { return []BackfillRule{{ID: "current", CurrentNames: true}} }

// previewAll pages a whole dry run, carrying the cutoff and digest.
func (room *backfillRoom) previewAll(t *testing.T, mapping []BackfillRule, limit int) (BackfillPreview, []BackfillItem) {
	t.Helper()
	first := room.preview(t, BackfillRequest{Mapping: mapping, Limit: limit})
	items := append([]BackfillItem(nil), first.Items...)
	for page := first; page.NextCursor != nil; {
		through := first.ThroughSequence
		page = room.preview(t, BackfillRequest{Mapping: mapping, Limit: limit, ThroughSequence: &through, ExpectedDigest: first.Digest, Cursor: *page.NextCursor})
		if page.Digest != first.Digest || page.Totals != first.Totals {
			t.Fatalf("page digest %s / totals %+v differ from %s / %+v", page.Digest, page.Totals, first.Digest, first.Totals)
		}
		items = append(items, page.Items...)
	}
	return first, items
}

func TestMentionBackfillDryRunListsCandidatesUnmatchedAndSkipsCode(t *testing.T) {
	room := newBackfillRoom(t)
	room.say(t, "plain", "@Hooman please ask @Codex-PM, not @Nobody")
	room.say(t, "code", "`@Hooman` and\n```\n@Codex-PM\n```\nthen @Hoomanx and email@Hooman")
	authored := "@Hooman already linked"
	mentionSend(t, room.qaRoom, "authored", authored, memberSpan(t, authored, "@Hooman", room.boot.Human.ID))
	before := entryCount(t, room)
	preview, items := room.previewAll(t, currentNames(), 1)
	var got []string
	for _, item := range items {
		got = append(got, item.Kind+":"+item.Text)
	}
	if strings.Join(got, ",") != "candidate:@Hooman,candidate:@Codex-PM,unmatched:@Nobody,unmatched:@Hoomanx" {
		t.Fatalf("items = %v", got)
	}
	if preview.Totals != (BackfillTotals{Candidates: 2, Unmatched: 2}) {
		t.Fatalf("totals = %+v", preview.Totals)
	}
	if *items[0].TargetID != room.boot.Human.ID || *items[0].RuleID != "current" || items[0].Start != 0 || items[0].Length != 7 {
		t.Fatalf("first item = %+v", items[0])
	}
	// A dry run writes nothing.
	assertCount(t, room.store.DB(), "SELECT count(*) FROM message_mentions WHERE source = 'backfill'", 0)
	if entryCount(t, room) != before {
		t.Fatal("the dry run created mailbox entries")
	}
}

func entryCount(t *testing.T, room *backfillRoom) int {
	t.Helper()
	var count int
	if err := room.store.DB().QueryRow("SELECT count(*) FROM message_receipts").Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestMentionBackfillTokenRulesHonourTimeAndCutoff(t *testing.T) {
	room := newBackfillRoom(t)
	room.say(t, "old", "@Codex said so")
	room.clock.Advance(time.Minute)
	cut := room.clock.Now().UTC()
	room.say(t, "new", "@Codex again")
	mapping := []BackfillRule{{ID: "old-codex", Token: "@Codex", Before: &cut, MemberID: room.other.Member.ID}}
	_, items := room.previewAll(t, mapping, 50)
	if len(items) != 2 || items[0].Kind != "candidate" || items[1].Kind != "unmatched" {
		t.Fatalf("items = %+v", items)
	}
	// Messages after through_sequence are not considered.
	first := room.preview(t, BackfillRequest{Mapping: mapping})
	room.say(t, "later", "@Codex once more")
	through := first.ThroughSequence
	again := room.preview(t, BackfillRequest{Mapping: mapping, ThroughSequence: &through})
	if again.Digest != first.Digest || again.Totals != first.Totals {
		t.Fatalf("a later message changed the cutoff preview: %+v vs %+v", again, first)
	}
}

func TestMentionBackfillDuplicateNamesAreAmbiguousAndNeverApplied(t *testing.T) {
	room := newBackfillRoom(t)
	renameMember(t, room.qaRoom, room.asker.Member.ID, "Hooman")
	room.say(t, "dup", "@Hooman look")
	preview, items := room.previewAll(t, currentNames(), 50)
	if len(items) != 1 || items[0].Kind != "ambiguous" || len(items[0].Competing) != 2 || items[0].TargetID != nil {
		t.Fatalf("items = %+v", items)
	}
	targets := []string{items[0].Competing[0].TargetID, items[0].Competing[1].TargetID}
	if !(strings.Contains(strings.Join(targets, ","), room.boot.Human.ID) && strings.Contains(strings.Join(targets, ","), room.asker.Member.ID)) {
		t.Fatalf("competing = %+v", items[0].Competing)
	}
	through := preview.ThroughSequence
	result, err := room.repo.ApplyMentionBackfill(room.ctx, room.actor, BackfillRequest{Mode: "apply", Mapping: currentNames(),
		ThroughSequence: &through, ExpectedDigest: preview.Digest, IdempotencyKey: "dup"})
	if err != nil || result.AppliedSpans != 0 {
		t.Fatalf("apply = %+v, %v", result, err)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM message_mentions", 0)
}

func TestMentionBackfillPreviewChangesBetweenPages(t *testing.T) {
	for _, change := range []string{"rename", "purge", "another backfill"} {
		t.Run(change, func(t *testing.T) {
			room := newBackfillRoom(t)
			channel, err := room.repo.CreateChannel(room.ctx, room.actor, "backfill-purge", "purge", "")
			if err != nil {
				t.Fatal(err)
			}
			room.say(t, "one", "@Hooman one")
			request := basicMessageRequest(room.roomFixture, "two", []string{room.boot.Human.ID})
			request.ChannelID, request.ContentText = channel.ID, "@Codex-PM two"
			if _, err := room.repo.SendMessage(room.ctx, room.askerActor, request); err != nil {
				t.Fatal(err)
			}
			first := room.preview(t, BackfillRequest{Mapping: currentNames(), Limit: 1})
			switch change {
			case "rename":
				renameMember(t, room.qaRoom, room.boot.Human.ID, "Owner")
			case "purge":
				archived, err := room.repo.ArchiveChannel(room.ctx, room.actor, channel.ID, channel.Revision)
				if err != nil {
					t.Fatal(err)
				}
				if err := room.repo.DeleteChannel(room.ctx, room.actor, channel.ID, archived.Revision, nil); err != nil {
					t.Fatal(err)
				}
				waitChannelPurge(t, room.roomFixture)
			default:
				through := first.ThroughSequence
				if _, err := room.repo.ApplyMentionBackfill(room.ctx, room.actor, BackfillRequest{Mode: "apply", Mapping: currentNames(),
					ThroughSequence: &through, ExpectedDigest: first.Digest, IdempotencyKey: "between"}); err != nil {
					t.Fatal(err)
				}
			}
			through := first.ThroughSequence
			if _, err := room.repo.PreviewMentionBackfill(room.ctx, room.actor, BackfillRequest{Mode: "dry_run", Mapping: currentNames(), Limit: 1,
				ThroughSequence: &through, ExpectedDigest: first.Digest, Cursor: *first.NextCursor}); !errors.Is(err, ErrBackfillPreviewChanged) {
				t.Fatalf("continuation after %s = %v", change, err)
			}
		})
	}
}

// A page holds fewer items when the next would exceed max_tool_result_bytes,
// and continues exactly after the last one returned.
func TestMentionBackfillPagesByEncodedSize(t *testing.T) {
	room := newBackfillRoom(t)
	for index := 0; index < 6; index++ {
		room.say(t, "size-"+string(rune('a'+index)), "@Hooman "+strings.Repeat("x", 40))
	}
	full := room.preview(t, BackfillRequest{Mapping: currentNames()})
	if len(full.Items) != 6 {
		t.Fatalf("full = %+v", full)
	}
	room.repo.settings.UpdateForTest(func(s *settings.Settings) { s.MaxToolResultBytes = 900 })
	preview, items := room.previewAll(t, currentNames(), 100)
	if len(preview.Items) == 0 || len(preview.Items) >= 6 || len(items) != 6 {
		t.Fatalf("first page %d items, all %d", len(preview.Items), len(items))
	}
	for index := range items {
		if items[index].MessageID != full.Items[index].MessageID {
			t.Fatalf("paged item %d = %s, want %s", index, items[index].MessageID, full.Items[index].MessageID)
		}
	}
	// One item larger than the budget is returned alone.
	room.repo.settings.UpdateForTest(func(s *settings.Settings) { s.MaxToolResultBytes = 10 })
	alone := room.preview(t, BackfillRequest{Mapping: currentNames()})
	if len(alone.Items) != 1 || alone.NextCursor == nil {
		t.Fatalf("alone = %+v", alone)
	}
}

func TestMentionBackfillApply(t *testing.T) {
	room := newBackfillRoom(t)
	first := room.say(t, "a", "@Hooman and @Codex-PM")
	second := room.say(t, "b", "ask @Hooman")
	room.say(t, "c", "nobody here")
	preview := room.preview(t, BackfillRequest{Mapping: currentNames()})
	through := preview.ThroughSequence
	apply := BackfillRequest{Mode: "apply", Mapping: currentNames(), ThroughSequence: &through, ExpectedDigest: preview.Digest, IdempotencyKey: "apply-1"}
	entries := entryCount(t, room)

	wrong := apply
	wrong.ExpectedDigest = strings.Repeat("0", 64)
	if _, err := room.repo.ApplyMentionBackfill(room.ctx, room.actor, wrong); !errors.Is(err, ErrBackfillDigestMismatch) {
		t.Fatalf("wrong digest = %v", err)
	}
	result, err := room.repo.ApplyMentionBackfill(room.ctx, room.actor, apply)
	if err != nil || result != (BackfillApplyResult{ThroughSequence: through, Digest: preview.Digest, AppliedSpans: 3, ChangedMessages: 2}) {
		t.Fatalf("apply = %+v, %v", result, err)
	}
	message, err := room.repo.GetMessageFor(room.ctx, EventViewer{}, first)
	if err != nil || len(message.Mentions) != 2 || message.Mentions[0].Source != "backfill" || *message.Mentions[1].Name != "Codex-PM" {
		t.Fatalf("message = %+v, %v", message.Mentions, err)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM message_mentions WHERE rule_id = 'current' AND message_id = '"+second+"'", 1)
	// One envelope-only event per changed message; no wake or entry.
	assertCount(t, room.store.DB(), "SELECT count(*) FROM durable_events WHERE event_type = 'message.mentions.updated'", 2)
	if entryCount(t, room) != entries {
		t.Fatal("the apply created mailbox entries")
	}
	// The exact key replays its recorded result, though the candidates are
	// gone; a new key, or the same key with another request, is refused.
	if replay, err := room.repo.ApplyMentionBackfill(room.ctx, room.actor, apply); err != nil || replay != result {
		t.Fatalf("replay = %+v, %v", replay, err)
	}
	again := apply
	again.IdempotencyKey = "apply-2"
	if _, err := room.repo.ApplyMentionBackfill(room.ctx, room.actor, again); !errors.Is(err, ErrBackfillDigestMismatch) {
		t.Fatalf("new key after apply = %v", err)
	}
	changed := apply
	changed.Mapping = []BackfillRule{{ID: "other", CurrentNames: true}}
	if _, err := room.repo.ApplyMentionBackfill(room.ctx, room.actor, changed); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("same key, other request = %v", err)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM mention_backfill_requests", 1)
	// Backfill rows are purged with their channel like author rows.
	var channelID string
	if err := room.store.DB().QueryRow("SELECT channel_id FROM messages WHERE message_id = ?", first).Scan(&channelID); err != nil {
		t.Fatal(err)
	}
	if channelID != room.boot.Global.ID {
		t.Fatal("fixture messages are not in the global channel")
	}
}

func TestMentionBackfillIsOperatorOnly(t *testing.T) {
	room := newBackfillRoom(t)
	room.say(t, "x", "@Hooman")
	if _, err := room.repo.PreviewMentionBackfill(room.ctx, room.askerActor, BackfillRequest{Mode: "dry_run", Mapping: currentNames()}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("agent preview = %v", err)
	}
	through := int64(0)
	if _, err := room.repo.ApplyMentionBackfill(room.ctx, room.askerActor, BackfillRequest{Mode: "apply", Mapping: currentNames(),
		ThroughSequence: &through, ExpectedDigest: "x", IdempotencyKey: "agent"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("agent apply = %v", err)
	}
	for name, mapping := range map[string][]BackfillRule{
		"empty":          nil,
		"duplicate IDs":  {{ID: "a", CurrentNames: true}, {ID: "a", CurrentNames: true}},
		"no at":          {{ID: "a", Token: "Hooman", MemberID: room.boot.Human.ID}},
		"unknown member": {{ID: "a", Token: "@H", MemberID: "mem_00000000000000000000000000"}},
		"mixed":          {{ID: "a", CurrentNames: true, Token: "@H"}},
	} {
		if _, err := room.repo.PreviewMentionBackfill(room.ctx, room.actor, BackfillRequest{Mode: "dry_run", Mapping: mapping}); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("%s mapping = %v", name, err)
		}
	}
}

// Channel delete removes backfill rows with their messages.
func TestMentionBackfillRowsArePurgedWithTheirChannel(t *testing.T) {
	room := newBackfillRoom(t)
	channel, err := room.repo.CreateChannel(room.ctx, room.actor, "backfill-rows", "rows", "")
	if err != nil {
		t.Fatal(err)
	}
	request := basicMessageRequest(room.roomFixture, "rows", []string{room.boot.Human.ID})
	request.ChannelID, request.ContentText = channel.ID, "@Hooman here"
	if _, err := room.repo.SendMessage(room.ctx, room.askerActor, request); err != nil {
		t.Fatal(err)
	}
	preview := room.preview(t, BackfillRequest{Mapping: currentNames()})
	through := preview.ThroughSequence
	if _, err := room.repo.ApplyMentionBackfill(room.ctx, room.actor, BackfillRequest{Mode: "apply", Mapping: currentNames(),
		ThroughSequence: &through, ExpectedDigest: preview.Digest, IdempotencyKey: "rows"}); err != nil {
		t.Fatal(err)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM message_mentions WHERE source = 'backfill'", 1)
	archived, err := room.repo.ArchiveChannel(room.ctx, room.actor, channel.ID, channel.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if err := room.repo.DeleteChannel(room.ctx, room.actor, channel.ID, archived.Revision, nil); err != nil {
		t.Fatal(err)
	}
	waitChannelPurge(t, room.roomFixture)
	assertCount(t, room.store.DB(), "SELECT count(*) FROM message_mentions", 0)
	assertCount(t, room.store.DB(), "SELECT count(*) FROM mention_backfill_requests", 1)
	assertCount(t, room.store.DB(), "SELECT count(*) FROM pragma_foreign_key_check", 0)
}

// Matches naming one member are one candidate at the longest span, not
// ambiguous (A5).
func TestMentionBackfillOneTargetIsACandidate(t *testing.T) {
	room := newBackfillRoom(t)
	renameMember(t, room.qaRoom, room.boot.Human.ID, "Hooman Z")
	room.say(t, "one", "@Hooman Z hi")
	mapping := []BackfillRule{{ID: "token", Token: "@Hooman", MemberID: room.boot.Human.ID}, {ID: "current", CurrentNames: true}}
	_, items := room.previewAll(t, mapping, 50)
	if len(items) != 1 || items[0].Kind != "candidate" || items[0].Text != "@Hooman Z" || *items[0].RuleID != "current" || *items[0].TargetID != room.boot.Human.ID {
		t.Fatalf("items = %+v", items)
	}
}

// A multi-line inline code span ends mid-line: a triple backtick right
// after it is inline code, not a fence that hides the rest of the message.
func TestMentionBackfillInlineCodeAcrossLinesStartsNoCodeBlock(t *testing.T) {
	room := newBackfillRoom(t)
	room.say(t, "code", "`a\nb` ```c``` then @Hooman")
	_, items := room.previewAll(t, currentNames(), 50)
	if len(items) != 1 || items[0].Kind != "candidate" || items[0].Text != "@Hooman" {
		t.Fatalf("items = %+v", items)
	}
}

// The candidate's rule is the one that matched the longest span, in either
// mapping order, in the preview and in the stored row.
func TestMentionBackfillLongestSpanKeepsItsOwnRule(t *testing.T) {
	for _, longerFirst := range []bool{false, true} {
		room := newBackfillRoom(t)
		renameMember(t, room.qaRoom, room.boot.Human.ID, "Hooman Z")
		id := room.say(t, "order", "@Hooman Z hi")
		short := BackfillRule{ID: "short", Token: "@Hooman", MemberID: room.boot.Human.ID}
		long := BackfillRule{ID: "long", Token: "@Hooman Z", MemberID: room.boot.Human.ID}
		mapping := []BackfillRule{short, long}
		if longerFirst {
			mapping = []BackfillRule{long, short}
		}
		preview, items := room.previewAll(t, mapping, 50)
		if len(items) != 1 || items[0].Kind != "candidate" || *items[0].RuleID != "long" || items[0].Length != 9 {
			t.Fatalf("longer first %t: items = %+v", longerFirst, items)
		}
		through := preview.ThroughSequence
		if _, err := room.repo.ApplyMentionBackfill(room.ctx, room.actor, BackfillRequest{Mode: "apply", Mapping: mapping,
			ThroughSequence: &through, ExpectedDigest: preview.Digest, IdempotencyKey: "order"}); err != nil {
			t.Fatal(err)
		}
		assertCount(t, room.store.DB(), "SELECT count(*) FROM message_mentions WHERE message_id = '"+id+"' AND rule_id = 'long' AND length = 9", 1)
	}
}
