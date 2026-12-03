package chat

import (
	"bytes"
	"errors"
	"github.com/4piu/agent-teamup/internal/settings"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

func stage(t *testing.T, room *roomFixture, name string, data []byte) StagedAttachment {
	t.Helper()
	item, over, err := room.repo.StageAttachment(bytes.NewReader(data), name, "", room.repo.settings.Get().MaxAttachmentBytes, true)
	if err != nil || over {
		t.Fatalf("stage %s: over=%v err=%v", name, over, err)
	}
	return item
}

func attachmentFiles(t *testing.T, room *roomFixture) []string {
	t.Helper()
	entries, err := os.ReadDir(room.repo.AttachmentsDir())
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	return names
}

func reopen(t *testing.T, room *roomFixture) *Repository {
	t.Helper()
	repository, err := New(room.ctx, room.store, room.sessions, Config{Clock: room.clock})
	if err != nil {
		t.Fatal(err)
	}
	return repository
}

// An admission that fails after its files were moved into place removes
// them: nothing is left that no row owns.
func TestFailedAdmissionRemovesStoredFiles(t *testing.T) {
	room := newRoomFixture(t)
	request := basicMessageRequest(room, "too-big-receipt", []string{room.boot.Human.ID})
	request.Attachments = []StagedAttachment{stage(t, room, "a.log", []byte("abc"))}
	room.repo.settings.UpdateForTest(func(s *settings.Settings) { s.MaxToolResultBytes = 1000 })
	_, err := room.repo.SendMessage(room.ctx, room.actor, request)
	var limit *ErrMessageTooLarge
	if !errors.As(err, &limit) || limit.Setting != "max_tool_result_bytes" {
		t.Fatalf("send = %v", err)
	}
	if files := attachmentFiles(t, room); len(files) != 0 {
		t.Fatalf("files left after a failed admission: %v", files)
	}
	if count := queryCount(t, room.store.DB(), "SELECT count(*) FROM message_attachments"); count != 0 {
		t.Fatalf("rows = %d", count)
	}
	assertAttachmentTallies(t, room)
}

// The startup sweep makes the directory follow the table after any crash
// cut: incoming files, files without a row (crash between rename and
// commit) and files of removed rows (crash between removal and unlink) go;
// a current row without its file is counted.
func TestStartupSweepFollowsTheTable(t *testing.T) {
	room := newRoomFixture(t)
	request := basicMessageRequest(room, "sweep", []string{room.boot.Human.ID})
	request.Attachments = []StagedAttachment{stage(t, room, "keep.log", []byte("keep")),
		stage(t, room, "removed.log", []byte("removed")), stage(t, room, "lost.log", []byte("lost"))}
	sent := mustSend(t, room, request)
	keep, removed, lost := sent.Message.Attachments[0], sent.Message.Attachments[1], sent.Message.Attachments[2]
	// Crash after the removal committed, before its unlink: the row says
	// removed while the file is still there.
	if _, err := room.store.DB().Exec(`UPDATE message_attachments SET removed_at_us = 1, removed_by_member_id = ? WHERE attachment_id = ?`,
		room.boot.Human.ID, removed.ID); err != nil {
		t.Fatal(err)
	}
	os.Remove(room.repo.attachmentPath(lost.ID))
	dir := room.repo.AttachmentsDir()
	orphan := filepath.Join(dir, mustGenerateID(t, "att"))
	for _, path := range []string{filepath.Join(dir, ".incoming-123"), orphan} {
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	repository := reopen(t, room)
	if files := attachmentFiles(t, room); strings.Join(files, ",") != keep.ID {
		t.Fatalf("after sweep: %v", files)
	}
	if repository.MissingAttachmentFiles() != 1 {
		t.Fatalf("missing = %d", repository.MissingAttachmentFiles())
	}
	if _, _, err := repository.OpenAttachment(room.ctx, EventViewer{}, lost.ID); !errors.Is(err, ErrAttachmentFileMissing) {
		t.Fatalf("lost file = %v", err)
	}
	if _, _, err := repository.OpenAttachment(room.ctx, EventViewer{}, removed.ID); !errors.Is(err, ErrAttachmentRemoved) {
		t.Fatalf("removed file = %v", err)
	}
}

func TestBackupDefersCommittedAttachmentUnlinkUntilFinish(t *testing.T) {
	room := newRoomFixture(t)
	request := basicMessageRequest(room, "backup-unlink", []string{room.boot.Human.ID})
	request.Attachments = []StagedAttachment{stage(t, room, "keep.log", []byte("keep"))}
	sent := mustSend(t, room, request)
	id := sent.Message.Attachments[0].ID
	finish, err := room.repo.BeginBackup()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.BeginBackup(); err == nil {
		t.Fatal("overlapping backup admitted")
	}
	if _, err := room.repo.RemoveAttachment(room.ctx, room.actor, id); err != nil {
		t.Fatal(err)
	}
	path := room.repo.attachmentPath(id)
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("file unlinked during backup: %v", err)
	}
	finish()
	finish()
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("deferred unlink not released: %v", err)
	}
}

// Deleting a channel deletes its messages' attachment rows and files.
func TestChannelDeleteRemovesAttachments(t *testing.T) {
	room := newRoomFixture(t)
	channel, err := room.repo.CreateChannel(room.ctx, room.actor, "attachments-channel", "files", "")
	if err != nil {
		t.Fatal(err)
	}
	request := basicMessageRequest(room, "in-channel", []string{room.boot.Human.ID})
	request.ChannelID = channel.Channel.ID
	request.Attachments = []StagedAttachment{
		stage(t, room, "a.log", []byte("a")),
		stage(t, room, "removed.log", []byte("removed")),
	}
	sent := mustSend(t, room, request)
	assertAttachmentTallies(t, room)
	removed := sent.Message.Attachments[1].ID
	for range 2 {
		if _, err := room.repo.RemoveAttachment(room.ctx, room.actor, removed); err != nil {
			t.Fatal(err)
		}
		assertAttachmentTallies(t, room)
	}
	other := basicMessageRequest(room, "elsewhere", []string{room.boot.Human.ID})
	other.Attachments = []StagedAttachment{stage(t, room, "b.log", []byte("keep"))}
	kept := mustSend(t, room, other)
	assertAttachmentTallies(t, room)
	current, err := room.repo.GetChannel(room.ctx, EventViewer{}, channel.Channel.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := room.repo.DeleteChannel(room.ctx, room.actor, channel.Channel.ID, current.Revision, nil); err != nil {
		t.Fatal(err)
	}
	waitChannelPurge(t, room)
	if files := attachmentFiles(t, room); strings.Join(files, ",") != kept.Message.Attachments[0].ID {
		t.Fatalf("after channel delete: %v", files)
	}
	if count := queryCount(t, room.store.DB(), "SELECT count(*) FROM message_attachments"); count != 1 {
		t.Fatalf("rows = %d", count)
	}
	assertAttachmentTallies(t, room)
	if count := queryCount(t, room.store.DB(), "SELECT count(*) FROM channel_attachment_totals"); count != 1 {
		t.Fatalf("tally rows after purge = %d, want 1", count)
	}
}

func assertAttachmentTallies(t *testing.T, room *roomFixture) {
	t.Helper()
	const query = `SELECT count(*)
FROM channels c LEFT JOIN channel_attachment_totals t ON t.channel_id=c.channel_id
LEFT JOIN (
    SELECT m.channel_id, count(*) AS n, sum(a.size_bytes) AS bytes
    FROM message_attachments a JOIN messages m USING (message_id)
    WHERE a.removed_at_us IS NULL GROUP BY m.channel_id
) a ON a.channel_id=c.channel_id
WHERE coalesce(t.current_count, 0) <> coalesce(a.n, 0)
   OR coalesce(t.current_bytes, 0) <> coalesce(a.bytes, 0)`
	if mismatches := queryCount(t, room.store.DB(), query); mismatches != 0 {
		t.Fatalf("tallies differ from the current attachments in %d channels", mismatches)
	}
}

// Metadata never changes and removal is final, at the schema level too.
func TestAttachmentRowsAreImmutable(t *testing.T) {
	room := newRoomFixture(t)
	request := basicMessageRequest(room, "immutable", []string{room.boot.Human.ID})
	request.Attachments = []StagedAttachment{stage(t, room, "a.log", []byte("a"))}
	id := mustSend(t, room, request).Message.Attachments[0].ID
	if _, err := room.store.DB().Exec(`UPDATE message_attachments SET file_name = 'b.log' WHERE attachment_id = ?`, id); err == nil {
		t.Fatal("file name changed")
	}
	if _, err := room.repo.RemoveAttachment(room.ctx, room.actor, id); err != nil {
		t.Fatal(err)
	}
	if _, err := room.store.DB().Exec(`UPDATE message_attachments SET removed_at_us = NULL, removed_by_member_id = NULL WHERE attachment_id = ?`, id); err == nil {
		t.Fatal("removal was undone")
	}
}
