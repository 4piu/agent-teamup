package projectbackup

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/settings"
)

func TestScaleDiskDefaultRetention(t *testing.T) {
	setBackupHome(t)
	root, id := backupFixture(t)
	base := testDefaultBackupParent(id)
	for i := 0; i < 6; i++ {
		stamp := time.Date(2026, 11, 4, 0, 0, i, 0, time.UTC)
		if _, err := Create(context.Background(), root, id, "", stamp); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := os.ReadDir(base)
	if err != nil || len(entries) != 5 {
		t.Fatalf("kept %d, %v; want 5", len(entries), err)
	}
	if _, err := os.Stat(filepath.Join(base, "20261104T000000.000Z")); !os.IsNotExist(err) {
		t.Fatal(fmt.Sprint("oldest retained: ", err))
	}
}

// An explicit backup must stay protected during the NEXT default backup. A --to
// path can have exactly the same stamp/manifest shape as an owned default.
func TestExplicitStampBackupSurvivesLaterDefaultRetention(t *testing.T) {
	setBackupHome(t)
	root, id := backupFixture(t)
	now := time.Date(2026, 11, 4, 1, 0, 0, 0, time.UTC)
	if _, err := Create(context.Background(), root, id, "", now); err != nil {
		t.Fatal(err)
	}
	base := DefaultFolder()
	if !filepath.IsAbs(base) {
		base = filepath.Join(os.Getenv("HOME"), base)
	}
	folder := filepath.Join(base, id)
	explicit := filepath.Join(folder, now.Add(time.Second).Format("20060102T150405.000Z"))
	if _, err := Create(context.Background(), root, id, explicit, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	p := settings.Defaults()
	p.BackupKeep = 1
	if _, err := CreateWithSettings(context.Background(), root, id, "", now.Add(2*time.Second), p); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(explicit); err != nil {
		t.Fatalf("R-12 explicit backup was pruned: %v", err)
	}
}

// Only current-format default manifests participate in retention or linking.
func TestOwnedBackupsExcludeExplicitAndOtherFormats(t *testing.T) {
	folder := t.TempDir()
	for i, tc := range []struct {
		version       int
		kind, project string
		want          bool
	}{
		{2, "default", "room", true}, {2, "explicit", "room", false},
		{1, "default", "room", false}, {2, "", "room", false},
		{2, "default", "other", false},
	} {
		name := time.Date(2026, 11, 4, 0, 0, i, 0, time.UTC).Format("20060102T150405.000Z")
		path := filepath.Join(folder, name)
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
		data, _ := json.Marshal(map[string]any{"format_version": tc.version, "backup_kind": tc.kind, "project_id": tc.project})
		if err := os.WriteFile(filepath.Join(path, "manifest.json"), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := ownedBackups(folder, "room")
	if err != nil || len(got) != 1 || filepath.Base(got[0]) != "20261104T000000.000Z" {
		t.Fatalf("owned=%v err=%v", got, err)
	}
}

func TestExplicitBackupIsNotPreviousLinkSource(t *testing.T) {
	setBackupHome(t)
	root, id := backupFixture(t)
	rel := seedAttachment(t, root)
	ctx := context.Background()
	now := time.Date(2026, 11, 4, 2, 0, 0, 0, time.UTC)
	first, err := Create(ctx, root, id, "", now)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".teamup", rel), []byte("next"), 0600); err != nil {
		t.Fatal(err)
	}
	explicit, err := Create(ctx, root, id, filepath.Join(filepath.Dir(first.Path), now.Add(time.Second).Format("20060102T150405.000Z")), now.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	next, err := Create(ctx, root, id, "", now.Add(2*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	a, err := os.Stat(filepath.Join(explicit.Path, rel))
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.Stat(filepath.Join(next.Path, rel))
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(a, b) {
		t.Fatal("explicit backup used as previous link source")
	}
}

func TestRetentionRemovalFailureIsReportedAndRetried(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixture uses Unix directory write modes to force a removal failure")
	}
	setBackupHome(t)
	root, id := backupFixture(t)
	now := time.Date(2026, 11, 4, 3, 0, 0, 0, time.UTC)
	ctx := context.Background()
	p := settings.Defaults()
	p.BackupKeep = 1
	first, err := CreateWithSettings(ctx, root, id, "", now, p)
	if err != nil {
		t.Fatal(err)
	}
	protected := filepath.Join(first.Path, "data")
	if err := os.Chmod(protected, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(protected, 0700) })
	second, err := CreateWithSettings(ctx, root, id, "", now.Add(time.Second), p)
	if err != nil || len(second.RemoveFailed) != 1 || second.RemoveFailed[0].Path != first.Path {
		t.Fatalf("result=%+v error=%v", second, err)
	}
	if _, err := os.Stat(filepath.Join(second.Path, "manifest.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(protected, 0700); err != nil {
		t.Fatal(err)
	}
	third, err := CreateWithSettings(ctx, root, id, "", now.Add(2*time.Second), p)
	if err != nil || len(third.RemoveFailed) != 0 {
		t.Fatalf("result=%+v error=%v", third, err)
	}
	if _, err := os.Stat(first.Path); !os.IsNotExist(err) {
		t.Fatalf("old backup not retried: %v", err)
	}
}

func TestOwnedBackupsExcludeForeignSymlink(t *testing.T) {
	folder, target := t.TempDir(), t.TempDir()
	data, err := json.Marshal(Manifest{FormatVersion: 2, BackupKind: "default", ProjectID: "room-id"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "manifest.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "personal.txt"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(folder, "20261104T010000.000Z")); err != nil {
		t.Fatal(err)
	}
	paths, err := ownedBackups(folder, "room-id")
	if err != nil || len(paths) != 0 {
		t.Fatalf("foreign symlink classified for pruning: %v %v", paths, err)
	}
	if data, err := os.ReadFile(filepath.Join(target, "personal.txt")); err != nil || string(data) != "keep" {
		t.Fatal("foreign target changed")
	}
}

func TestExplicitBackupCopiesWhenDefaultFolderCannotBeRead(t *testing.T) {
	setBackupHome(t)
	root, id := backupFixture(t)
	rel := seedAttachment(t, root)
	base := DefaultFolder()
	if !filepath.IsAbs(base) {
		base = filepath.Join(os.Getenv("HOME"), base)
	}
	folder := filepath.Join(base, id)
	if err := makeBackupParent(folder, true); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(folder); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(folder, []byte("not a directory"), 0600); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 4, 2, 0, 0, 0, time.UTC)
	target := filepath.Join(t.TempDir(), "explicit")
	result, err := Create(context.Background(), root, id, target, now)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(result.PreviousError, "Couldn't read "+folder+": ") || !strings.HasSuffix(result.PreviousError, ". Every attachment was copied in full.") {
		t.Fatalf("line 2b: %q", result.PreviousError)
	}
	if result.CopiedAttachments != 0 || len(result.Removed) != 0 {
		t.Fatal(result)
	}
	data, err := os.ReadFile(filepath.Join(target, rel))
	if err != nil || string(data) != "file" {
		t.Fatalf("copy: %q %v", data, err)
	}
	if _, err := Create(context.Background(), root, id, "", now.Add(time.Second)); err == nil {
		t.Fatal("default backup must refuse unreadable folder")
	}
}

func TestUnreadableManifestIsSkippedForOwnershipAndPreviousBackup(t *testing.T) {
	setBackupHome(t)
	root, id := backupFixture(t)
	rel := seedAttachment(t, root)
	now := time.Date(2026, 11, 4, 3, 0, 0, 0, time.UTC)
	first, err := Create(context.Background(), root, id, "", now)
	if err != nil {
		t.Fatal(err)
	}
	original, err := os.Stat(filepath.Join(first.Path, rel))
	if err != nil {
		t.Fatal(err)
	}
	// Load the file identity before retention removes the original name.
	if !os.SameFile(original, original) {
		t.Fatal("cannot read the first attachment's file identity")
	}
	foreign := filepath.Join(filepath.Dir(first.Path), now.Add(time.Second).Format("20060102T150405.000Z"))
	if err := os.Mkdir(foreign, 0700); err != nil {
		t.Fatal(err)
	}
	payload, err := os.ReadFile(filepath.Join(first.Path, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(foreign, "manifest.json")
	if err := os.WriteFile(manifest, payload, 0000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(manifest, 0600) })
	// Root can read mode-0000 files. A directory is an unreadable manifest
	// regardless of privilege and exercises the same failed-read boundary.
	if _, err := os.ReadFile(manifest); err == nil {
		if err := os.Remove(manifest); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(manifest, 0000); err != nil {
			t.Fatal(err)
		}
	}
	policy := settings.Defaults()
	policy.BackupKeep = 1
	for i, target := range []string{"", "", filepath.Join(t.TempDir(), "explicit")} {
		result, err := CreateWithSettings(context.Background(), root, id, target, now.Add(time.Duration(i+2)*time.Second), policy)
		if err != nil {
			t.Fatalf("backup %d: %v", i, err)
		}
		info, err := os.Stat(filepath.Join(result.Path, rel))
		if err != nil || !os.SameFile(original, info) {
			t.Fatalf("backup %d did not link newest readable previous: %v", i, err)
		}
		if result.PreviousError != "" || result.CopiedAttachments != 0 {
			t.Fatalf("backup %d: %+v", i, result)
		}
		for _, removed := range result.Removed {
			if removed == foreign {
				t.Fatal("unreadable manifest folder pruned")
			}
		}
		info, err = os.Stat(manifest)
		if err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0) {
			t.Fatalf("foreign manifest changed: %v %v", info, err)
		}
	}
	if err := os.Chmod(manifest, 0600); err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(manifest)
	if info.IsDir() {
		return
	}
	kept, err := os.ReadFile(manifest)
	if err != nil || string(kept) != string(payload) {
		t.Fatal("foreign bytes changed", err)
	}
}
