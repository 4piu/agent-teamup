package cli

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
	"github.com/4piu/agent-teamup/internal/storage"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

func inProject(t *testing.T) (root, projectID string) {
	t.Helper()
	root = t.TempDir()
	selected, err := runtimecore.Init(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	previous, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(previous) })
	return root, selected.Binding.ProjectID
}

// A-6 (install.md §10 rule 7): a backup that finds a referenced attachment
// file already missing still completes, says so, and exits 1; exit 2 is for
// usage errors only.
func TestBackupWithAMissingAttachmentExitsOne(t *testing.T) {
	root, projectID := inProject(t)
	state := filepath.Join(root, ".teamup")
	for _, dir := range []string{"data", "run", "config"} {
		if err := os.MkdirAll(filepath.Join(state, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	databasePath := filepath.Join(state, "data", "room.sqlite3")
	store, err := storage.Open(projectID, databasePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+databasePath)
	if err != nil {
		t.Fatal(err)
	}
	member, channel, message := "mem_"+strings.Repeat("0", 26), "chn_"+strings.Repeat("0", 26), "msg_"+strings.Repeat("0", 26)
	attachment := "att_" + strings.Repeat("a", 26)
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO members(member_id, kind, display_name, status, created_at_us, updated_at_us) VALUES(?, 'agent', 'fixture', 'active', 1, 1)`, []any{member}},
		{`INSERT INTO agent_members(member_id, connector_namespace, connector_subject_value) VALUES(?, 'fixture', 'fixture')`, []any{member}},
		{`INSERT INTO channels(channel_id, name, is_global, status, created_at_us, updated_at_us) VALUES(?, 'global', 1, 'active', 1, 1)`, []any{channel}},
		{`INSERT INTO durable_events(event_id, event_type, schema_version, committed_at_us, actor_role, affected_entity_type, affected_entity_id, payload_json) VALUES('evt_00000000000000000000000000', 'message.accepted', 1, 1, 'system', 'message', ?, '{}')`, []any{message}},
		{`INSERT INTO messages(message_id, accepted_sequence, sender_member_id, channel_id, content_format, content_text, priority, created_at_us) VALUES(?, 1, ?, ?, 'text/plain', 'with a file', 'normal', 1)`, []any{message, member, channel}},
		{`INSERT INTO message_attachments(attachment_id, message_id, position, file_name, media_type, size_bytes, sha256) VALUES (?, ?, 0, 'a.txt', 'text/plain', 1, zeroblob(32))`, []any{attachment, message}},
	} {
		if _, err := db.Exec(statement.sql, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	var out, diagnostic bytes.Buffer
	target := filepath.Join(t.TempDir(), "backup")
	code := Run([]string{"backup", "--to", target}, os.Getenv, &out, &diagnostic)
	if code != ExitFailure {
		t.Fatalf("exit %d, want 1; stdout=%q stderr=%q", code, out.String(), diagnostic.String())
	}
	want := "Backed up to " + target + ", but 1 attachment(s) were already missing from the room: " + attachment + ".\n"
	if out.String() != want {
		t.Fatalf("stdout = %q, want %q; stderr=%q", out.String(), want, diagnostic.String())
	}
	if _, err := os.Stat(filepath.Join(target, "manifest.json")); err != nil {
		t.Fatalf("the backup was not published: %v", err)
	}
}

// A-8 (install.md §9 rule 1): run directly with no TEAMUP_MANAGER_EXECUTABLE,
// the core resolves teamup on PATH and prints its absolute path, or the stated
// PATH text when there is none.
func TestConnectorInstallPrintsTheAbsoluteLauncherPathOrThePATHText(t *testing.T) {
	inProject(t)
	t.Setenv("TEAMUP_MANAGER_EXECUTABLE", "")
	bin := t.TempDir()
	launcher := filepath.Join(bin, toolchain.ProgramName("teamup"))
	if err := os.WriteFile(launcher, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	run := func() string {
		var out, diagnostic bytes.Buffer
		if code := Run([]string{"connector", "opencode", "install"}, os.Getenv, &out, &diagnostic); code != ExitOK {
			t.Fatalf("exit %d: %s", code, diagnostic.String())
		}
		lines := strings.Split(strings.TrimSpace(out.String()), "\n")
		return lines[len(lines)-1]
	}
	t.Setenv("PATH", bin)
	if got, want := run(), "Setup files point to "+launcher+"."; got != want {
		t.Fatalf("with teamup on PATH: %q, want %q", got, want)
	}
	t.Setenv("PATH", t.TempDir())
	if got, want := run(), "Setup files point to teamup on PATH."; got != want {
		t.Fatalf("without teamup on PATH: %q, want %q", got, want)
	}
}
