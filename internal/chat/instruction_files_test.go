package chat

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
)

func instructionRevision(t *testing.T, room *roomFixture) int64 {
	t.Helper()
	current, err := room.repo.RoomInstructions(room.ctx)
	if err != nil {
		t.Fatal(err)
	}
	return current.Revision
}

func TestSyncInstructionsBumpsRevisionOnlyWhenTheDigestChanges(t *testing.T) {
	room := newRoomFixture(t)
	before := instructionRevision(t, room)
	member := mustAttachAgent(t, room, "room-instruction-reader").Member
	checkpoint, err := room.repo.InstructionChangesAfter(room.ctx, member.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	events := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events WHERE event_type='room.instructions.updated'")

	// Same content again: nothing moves.
	if err := room.repo.SyncInstructions(room.ctx); err != nil {
		t.Fatal(err)
	}
	if instructionRevision(t, room) != before {
		t.Fatal("an unchanged file bumped the revision")
	}

	// A hand edit: the revision goes up by one, with one event, no mailbox entry.
	room.files.Write(RoomInstructionFile, "edited by hand\nsecond line é世")
	if err := room.repo.SyncInstructions(room.ctx); err != nil {
		t.Fatal(err)
	}
	current, err := room.repo.RoomInstructions(room.ctx)
	if err != nil || current.Revision != before+1 || current.Text != "edited by hand\nsecond line é世" {
		t.Fatalf("after edit = %+v, %v", current, err)
	}
	if got := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events WHERE event_type='room.instructions.updated'"); got != events+1 {
		t.Fatalf("events = %d, want %d", got, events+1)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM message_receipts", 0)
	changes, err := room.repo.InstructionChangesAfter(room.ctx, member.ID, checkpoint.ThroughSequence)
	want := []InstructionChange{{Source: "room", Revision: before + 1}}
	if err != nil || !slices.Equal(changes.Changed, want) {
		t.Fatalf("room file edit from cursor %d = %+v, %v, want %v", checkpoint.ThroughSequence, changes, err, want)
	}

	// Reverting to older content is a new revision, not the old one.
	room.files.Write(RoomInstructionFile, testDefaultRoomInstructions)
	if err := room.repo.SyncInstructions(room.ctx); err != nil {
		t.Fatal(err)
	}
	if instructionRevision(t, room) != before+2 {
		t.Fatal("reverted content reused an old revision")
	}

	// A deleted file means cleared: revision up, text empty.
	room.files.Write(RoomInstructionFile, "")
	if err := room.repo.SyncInstructions(room.ctx); err != nil {
		t.Fatal(err)
	}
	current, _ = room.repo.RoomInstructions(room.ctx)
	if current.Revision != before+3 || current.Text != "" {
		t.Fatalf("after delete = %+v", current)
	}
}

func TestInstructionWritesGoToTheFileAndKeepTheRevisionContract(t *testing.T) {
	room := newRoomFixture(t)
	rev := instructionRevision(t, room)
	if _, err := room.repo.UpdateRoomInstructions(room.ctx, room.actor, rev-1, "stale"); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("stale write = %v", err)
	}
	if text, _ := room.files.Text(RoomInstructionFile); text != testDefaultRoomInstructions {
		t.Fatal("a refused write changed the file")
	}
	written, err := room.repo.UpdateRoomInstructions(room.ctx, room.actor, rev, "line one\nline two \U0001F600")
	if err != nil || written.Revision != rev+1 {
		t.Fatalf("write = %+v, %v", written, err)
	}
	if text, ok := room.files.Text(RoomInstructionFile); !ok || text != "line one\nline two \U0001F600" {
		t.Fatalf("file = %q, %v", text, ok)
	}
	// The next sync sees the digest the write recorded and adds nothing.
	if err := room.repo.SyncInstructions(room.ctx); err != nil {
		t.Fatal(err)
	}
	if instructionRevision(t, room) != rev+1 {
		t.Fatal("sync double-counted a tool write")
	}
	// An empty write deletes the file and still bumps the revision.
	cleared, err := room.repo.UpdateRoomInstructions(room.ctx, room.actor, rev+1, "")
	if err != nil || cleared.Revision != rev+2 || cleared.Text != "" {
		t.Fatalf("clear = %+v, %v", cleared, err)
	}
	if _, ok := room.files.Text(RoomInstructionFile); ok {
		t.Fatal("empty write left the file")
	}
}

func TestChannelInstructionFilesFollowTheChannel(t *testing.T) {
	room := newRoomFixture(t)
	created, err := room.repo.CreateChannel(room.ctx, room.actor, "instruction-files", "ops", "")
	if err != nil {
		t.Fatal(err)
	}
	channel := created.Channel
	member := mustAttachAgent(t, room, "channel-instruction-reader").Member
	if _, err := room.repo.SetChannelCohort(room.ctx, room.actor, channel.ID, channel.Revision, []string{member.ID}); err != nil {
		t.Fatal(err)
	}
	name := ChannelInstructionFile(channel.ID)
	if !strings.HasPrefix(name, "instructions/channels/chn_") || !strings.HasSuffix(name, ".md") {
		t.Fatalf("file name %q", name)
	}
	room.files.Write(name, "channel policy")
	if err := room.repo.SyncInstructions(room.ctx); err != nil {
		t.Fatal(err)
	}
	got, err := room.repo.GetInstruction(room.ctx, EventViewer{}, channel.ID)
	if err != nil || got.Revision != 1 || got.Text != "channel policy" {
		t.Fatalf("channel instruction = %+v, %v", got, err)
	}
	checkpoint, err := room.repo.InstructionChangesAfter(room.ctx, member.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	assertEdit := func(path string, revision, after int64) int64 {
		t.Helper()
		changes, err := room.repo.InstructionChangesAfter(room.ctx, member.ID, after)
		want := []InstructionChange{{Source: "channel", ChannelID: channel.ID, Name: channel.Name, Revision: revision}}
		if err != nil || !slices.Equal(changes.Changed, want) {
			t.Fatalf("channel %s edit from cursor %d = %+v, %v, want %v", path, after, changes, err, want)
		}
		return changes.ThroughSequence
	}
	updated, err := room.repo.UpdateInstruction(room.ctx, room.actor, channel.ID, 1, "second")
	if err != nil || updated.Revision != 2 || updated.Text != "second" {
		t.Fatalf("update = %+v, %v", updated, err)
	}
	if text, _ := room.files.Text(name); text != "second" {
		t.Fatalf("file = %q", text)
	}
	afterRoute := assertEdit("route", 2, checkpoint.ThroughSequence)
	room.files.Write(name, "edited by hand")
	if err := room.repo.SyncInstructions(room.ctx); err != nil {
		t.Fatal(err)
	}
	assertEdit("file sync", 3, afterRoute)

	current, err := room.repo.GetChannel(room.ctx, EventViewer{}, channel.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := room.repo.DeleteChannel(room.ctx, room.actor, channel.ID, current.Revision, nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := room.files.Text(name); ok {
		t.Fatal("deleting the channel left its instruction file")
	}
}

func TestAvatarSeedIsAMemberDetailEditedWithTheRevision(t *testing.T) {
	room := newRoomFixture(t)
	member := mustAttachAgent(t, room, "avatar-worker").Member
	if member.AvatarSeed != "" {
		t.Fatalf("new member has a seed: %q", member.AvatarSeed)
	}
	seed := "fox_7-A"
	updated, err := room.repo.UpdateMemberDetails(room.ctx, room.actor, member.ID, member.Revision, member.DisplayName, member.Description, &seed, nil)
	if err != nil || updated.AvatarSeed != seed || updated.Revision != member.Revision+1 {
		t.Fatalf("set = %+v, %v", updated, err)
	}
	// Metadata edits that do not mention the seed keep it.
	kept, err := room.repo.UpdateMemberMetadata(room.ctx, room.actor, member.ID, updated.Revision, "Renamed", "")
	if err != nil || kept.AvatarSeed != seed {
		t.Fatalf("seed lost on rename: %+v, %v", kept, err)
	}
	for _, bad := range []string{"has space", strings.Repeat("a", 65), "slash/", "é"} {
		bad := bad
		if _, err := room.repo.UpdateMemberDetails(room.ctx, room.actor, member.ID, kept.Revision, "Renamed", "", &bad, nil); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("seed %q accepted: %v", bad, err)
		}
	}
	empty := ""
	cleared, err := room.repo.UpdateMemberDetails(room.ctx, room.actor, member.ID, kept.Revision, "Renamed", "", &empty, nil)
	if err != nil || cleared.AvatarSeed != "" {
		t.Fatalf("clear = %+v, %v", cleared, err)
	}
	if _, err := room.repo.UpdateMemberDetails(room.ctx, room.actor, member.ID, kept.Revision, "Renamed", "", &seed, nil); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("stale revision = %v", err)
	}
}

func TestConfigChangedIsADurableEventThatWakesNobody(t *testing.T) {
	room := newRoomFixture(t)
	if err := room.repo.AppendConfigChanged(room.ctx, "0123456789ab", []string{"settings", "templates"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM durable_events WHERE event_type='config.changed'", 1)
	assertCount(t, room.store.DB(), "SELECT count(*) FROM message_receipts", 0)
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM messages WHERE sender_member_id=?", 0, teamupMemberID)
}

// A change that touches a plugin's sections also gets one event addressed to
// that plugin's service, so the service hears only about its own sections.
func TestConfigChangedIsAddressedToEachAffectedService(t *testing.T) {
	room := newRoomFixture(t)
	first, second := "svc_00000000000000000000000000", "svc_00000000000000000000000004"
	if err := room.repo.AppendConfigChanged(room.ctx, "0123456789ab", []string{"templates", "plugins/teamup.session-manager"}, []string{first, second}, nil); err != nil {
		t.Fatal(err)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM durable_events WHERE event_type='config.changed'", 3)
	assertCount(t, room.store.DB(), "SELECT count(*) FROM durable_events WHERE event_type='config.changed' AND target_service_id IS NULL", 1)
	page, err := room.repo.ListPublicEvents(room.ctx, EventViewer{}, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	targets := map[string]int{}
	for _, event := range page.Events {
		if event.EventType == "config.changed" {
			targets[event.TargetServiceID]++
		}
	}
	if targets[""] != 1 || targets[first] != 1 || targets[second] != 1 || len(targets) != 3 {
		t.Fatalf("config.changed targets = %v", targets)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM message_receipts", 0)
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM messages WHERE sender_member_id=?", 0, teamupMemberID)
}

// AT-368: the picture family is saved in the same revision as the other
// details; absent keeps it, "" clears it, and bad values are refused.
func TestAvatarFamilyIsSavedWithTheRevisionAndValidated(t *testing.T) {
	room := newRoomFixture(t)
	member := mustAttachAgent(t, room, "family-worker").Member
	if member.AvatarFamily != "" {
		t.Fatalf("new member has a family: %q", member.AvatarFamily)
	}
	family, seed := "robots", "fox"
	set, err := room.repo.UpdateMemberDetails(room.ctx, room.actor, member.ID, member.Revision, member.DisplayName, member.Description, &seed, &family)
	if err != nil || set.AvatarFamily != family || set.AvatarSeed != seed || set.Revision != member.Revision+1 {
		t.Fatalf("set = %+v, %v", set, err)
	}
	kept, err := room.repo.UpdateMemberDetails(room.ctx, room.actor, member.ID, set.Revision, "Renamed", "", nil, nil)
	if err != nil || kept.AvatarFamily != family {
		t.Fatalf("family lost when absent: %+v, %v", kept, err)
	}
	for _, bad := range []string{"Robots", "a b", strings.Repeat("a", 33), "é", "a_b"} {
		bad := bad
		_, err := room.repo.UpdateMemberDetails(room.ctx, room.actor, member.ID, kept.Revision, "Renamed", "", nil, &bad)
		if !errors.Is(err, ErrInvalidRequest) || !strings.Contains(err.Error(), "avatar_family must be 1 to 32 lowercase letters, digits or -") {
			t.Fatalf("family %q accepted or wrong text: %v", bad, err)
		}
	}
	long := strings.Repeat("a", 32)
	maxed, err := room.repo.UpdateMemberDetails(room.ctx, room.actor, member.ID, kept.Revision, "Renamed", "", nil, &long)
	if err != nil || maxed.AvatarFamily != long {
		t.Fatalf("32 characters refused: %+v, %v", maxed, err)
	}
	empty := ""
	cleared, err := room.repo.UpdateMemberDetails(room.ctx, room.actor, member.ID, maxed.Revision, "Renamed", "", nil, &empty)
	if err != nil || cleared.AvatarFamily != "" || cleared.AvatarSeed != seed {
		t.Fatalf("clear = %+v, %v", cleared, err)
	}
	raw, err := json.Marshal(cleared)
	if err != nil || !strings.Contains(string(raw), `"avatar_family":null`) {
		t.Fatalf("document = %s, %v", raw, err)
	}
	raw, _ = json.Marshal(set)
	if !strings.Contains(string(raw), `"avatar_family":"robots"`) {
		t.Fatalf("document = %s", raw)
	}
}
