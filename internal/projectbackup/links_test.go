package projectbackup

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/settings"
)

func seedAttachment(t *testing.T, root string) string {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(root, ".teamup/data/room.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	const member = "mem_00000000000000000000000001"
	const channel = "chn_00000000000000000000000001"
	const message = "msg_00000000000000000000000001"
	const att = "att_00000000000000000000000001"
	statements := []string{
		`INSERT INTO members(member_id,kind,display_name,status,created_at_us,updated_at_us) VALUES('` + member + `','human','Owner','active',1,1)`,
		`INSERT INTO channels(channel_id,name,is_global,status,created_at_us,updated_at_us) VALUES('` + channel + `','global',1,'active',1,1)`,
		`INSERT INTO durable_events(event_id,event_type,schema_version,committed_at_us,actor_role,affected_entity_type,affected_entity_id,payload_json) VALUES('evt_00000000000000000000000001','message.accepted',1,1,'system','message','` + message + `','{}')`,
		`INSERT INTO messages(message_id,accepted_sequence,sender_member_id,channel_id,content_format,content_text,priority,created_at_us) VALUES('` + message + `',1,'` + member + `','` + channel + `','text/plain','file','normal',1)`,
		`INSERT INTO message_attachments(attachment_id,message_id,position,file_name,media_type,size_bytes,sha256) VALUES('` + att + `','` + message + `',0,'file.txt','text/plain',4,zeroblob(32))`,
	}
	for _, s := range statements {
		if _, err := db.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(root, ".teamup/data/attachments", att)
	os.MkdirAll(filepath.Dir(path), 0700)
	if err := os.WriteFile(path, []byte("file"), 0600); err != nil {
		t.Fatal(err)
	}
	return "data/attachments/" + att
}
func TestLinksFallbackAndRetentionKeepAttachmentsWhole(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root, id := backupFixture(t)
	rel := seedAttachment(t, root)
	now := time.Now().UTC()
	ctx := context.Background()
	p := settings.Defaults()
	p.BackupKeep = 2
	create := func(target string, i int) Result {
		t.Helper()
		r, err := CreateWithSettings(ctx, root, id, target, now.Add(time.Duration(i)*time.Second), p)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	first := create("", 0)
	second := create("", 1)
	a, _ := os.Stat(filepath.Join(first.Path, rel))
	b, _ := os.Stat(filepath.Join(second.Path, rel))
	if !os.SameFile(a, b) {
		t.Fatal("identical attachments were copied")
	}
	saved := linkAttachment
	linkAttachment = func(string, string) error { return errors.New("cross-device link") }
	t.Cleanup(func() { linkAttachment = saved })
	third := create(filepath.Join(t.TempDir(), "explicit"), 2)
	if third.CopiedAttachments != 1 || len(third.Removed) != 0 {
		t.Fatal(third)
	}
	c, _ := os.Stat(filepath.Join(third.Path, rel))
	if os.SameFile(b, c) {
		t.Fatal("fallback did not copy")
	}
	linkAttachment = saved
	fourth := create("", 3)
	if len(fourth.Removed) != 1 || fourth.Removed[0] != first.Path {
		t.Fatal(fourth)
	}
	for _, r := range []Result{second, third, fourth} {
		data, err := os.ReadFile(filepath.Join(r.Path, rel))
		if err != nil || string(data) != "file" {
			t.Fatal(string(data), err)
		}
	}
}
func TestFailedBackupDoesNotPruneAndForeignEntriesStay(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root, id := backupFixture(t)
	ctx := context.Background()
	now := time.Now()
	r, err := Create(ctx, root, id, "", now)
	if err != nil {
		t.Fatal(err)
	}
	folder := filepath.Dir(r.Path)
	orphan := filepath.Join(folder, ".teamup-backup-orphan")
	os.Mkdir(orphan, 0700)
	foreign := filepath.Join(folder, "20200101T000000.000Z")
	os.Mkdir(foreign, 0700)
	os.WriteFile(filepath.Join(foreign, "manifest.json"), []byte(`{"project_id":"other"}`), 0600)
	_, err = Create(ctx, root, id, r.Path, now)
	if err == nil {
		t.Fatal("existing target accepted")
	}
	if _, err := os.Stat(r.Path); err != nil {
		t.Fatal("failure pruned backup", err)
	}
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Fatal("orphan not removed")
	}
	if _, err := os.Stat(foreign); err != nil {
		t.Fatal("foreign backup removed")
	}
}
