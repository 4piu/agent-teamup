package projectbackup

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/storage"
)

func TestCreatePublishesValidatedManifestAndClassifiedState(t *testing.T) {
	root := t.TempDir()
	selected, err := project.Init(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	for _, directory := range []string{"data", "run", "config", filepath.Join("data", "plugins", "fixture")} {
		if err := os.MkdirAll(filepath.Join(root, ".teamup", directory), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	store, err := storage.Open(selected.Binding.ProjectID, filepath.Join(root, ".teamup", "data", "room.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".teamup", "config", "settings.json"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".teamup", "data", "plugins", "fixture", "state"), []byte("state\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "snapshot")
	created := time.Date(2026, 10, 27, 12, 0, 0, 123000000, time.UTC)
	result, err := Create(context.Background(), root, selected.Binding.ProjectID, target, created)
	if err != nil {
		t.Fatal(err)
	}
	if result.Path != target || len(result.Missing) != 0 {
		t.Fatalf("result=%+v", result)
	}
	data, err := os.ReadFile(filepath.Join(target, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest Manifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.FormatVersion != 2 || manifest.BackupKind != "explicit" || manifest.ProjectID != selected.Binding.ProjectID || manifest.CreatedAt != created.Format(time.RFC3339Nano) || len(manifest.Files) < 4 {
		t.Fatalf("manifest=%+v", manifest)
	}
	for _, rel := range []string{"data/room.sqlite3", "project.json", "config/settings.json", "data/plugins/fixture/state"} {
		if _, err := os.Stat(filepath.Join(target, filepath.FromSlash(rel))); err != nil {
			t.Fatalf("missing %s: %v", rel, err)
		}
	}
}

func backupFixture(t *testing.T) (string, string) {
	t.Helper()
	root := t.TempDir()
	selected, err := project.Init(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, ".teamup", "data", "room.sqlite3")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	store, err := storage.Open(selected.Binding.ProjectID, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	return root, selected.Binding.ProjectID
}

func TestBKHostStores(t *testing.T) {
	for _, scenario := range []string{"stores", "absent", "empty", "invalid"} {
		t.Run(scenario, func(t *testing.T) {
			root, id := backupFixture(t)
			host := filepath.Join(root, ".teamup", "data", "host")
			if scenario != "absent" {
				if err := os.MkdirAll(host, 0700); err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "stores" {
				for _, name := range []string{"svc_z.sqlite3", "svc_a.sqlite3"} {
					db, err := sql.Open("sqlite", filepath.Join(host, name))
					if err != nil {
						t.Fatal(err)
					}
					// Keep committed data in WAL while the source connection remains open.
					if _, err := db.Exec("PRAGMA journal_mode=WAL; CREATE TABLE sample(value TEXT); INSERT INTO sample VALUES ('saved')"); err != nil {
						t.Fatal(err)
					}
					defer db.Close()
				}
				if err := os.Mkdir(filepath.Join(host, "nested.sqlite3"), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(host, "notes.txt"), []byte("skip"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Join(host, "svc_a.sqlite3"), filepath.Join(host, "link.sqlite3")); err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "invalid" {
				if err := os.WriteFile(filepath.Join(host, "broken.sqlite3"), []byte("not sqlite"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			target := filepath.Join(t.TempDir(), "backup")
			_, err := Create(context.Background(), root, id, target, time.Now())
			if scenario == "invalid" {
				if err == nil {
					t.Fatal("invalid host database must fail backup")
				}
				if _, err := os.Stat(target); !os.IsNotExist(err) {
					t.Fatalf("partial backup published: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(filepath.Join(target, "manifest.json"))
			if err != nil {
				t.Fatal(err)
			}
			var manifest Manifest
			if err := json.Unmarshal(data, &manifest); err != nil {
				t.Fatal(err)
			}
			const consistency = "The room database and each worker host store are online snapshots; attachments are the files referenced by the room snapshot; configuration, project binding, and plugin data are copied afterward."
			if manifest.Consistency != consistency {
				t.Errorf("consistency = %q", manifest.Consistency)
			}
			var hosts []string
			for _, file := range manifest.Files {
				if !strings.HasPrefix(file.Path, "data/host/") {
					continue
				}
				hosts = append(hosts, file.Path)
				snapshot := filepath.Join(target, filepath.FromSlash(file.Path))
				data, err := os.ReadFile(snapshot)
				if err != nil {
					t.Fatal(err)
				}
				if file.Status != "ok" || file.SHA256 != fmt.Sprintf("%x", sha256.Sum256(data)) {
					t.Errorf("manifest entry = %+v", file)
				}
				db, err := sql.Open("sqlite", "file:"+snapshot+"?mode=ro")
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				var integrity, value string
				if err := db.QueryRow("PRAGMA integrity_check").Scan(&integrity); err != nil || integrity != "ok" {
					t.Fatalf("integrity=%q err=%v", integrity, err)
				}
				if err := db.QueryRow("SELECT value FROM sample").Scan(&value); err != nil || value != "saved" {
					t.Fatalf("value=%q err=%v", value, err)
				}
			}
			want := ""
			if scenario == "stores" {
				want = "data/host/link.sqlite3,data/host/svc_a.sqlite3,data/host/svc_z.sqlite3"
			}
			if got := strings.Join(hosts, ","); got != want {
				t.Errorf("host manifest = %q, want %q", got, want)
			}
		})
	}
}

func TestBKPluginDataIsCopied(t *testing.T) {
	root, id := backupFixture(t)
	rel := filepath.Join("data", "plugins", "teamup.session-manager", "state.sqlite3")
	src := filepath.Join(root, ".teamup", rel)
	if err := os.MkdirAll(filepath.Dir(src), 0700); err != nil {
		t.Fatal(err)
	}
	const payload = "opaque plugin bytes"
	if err := os.WriteFile(src, []byte(payload), 0600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "backup")
	if _, err := Create(context.Background(), root, id, target, time.Now()); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(target, rel))
	if err != nil || string(data) != payload {
		t.Fatalf("copy=%q err=%v", data, err)
	}
	manifest, err := os.ReadFile(filepath.Join(target, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(manifest), filepath.ToSlash(rel)) {
		t.Fatal("plugin file missing from manifest")
	}
}

func setBackupHome(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	if runtime.GOOS == "windows" {
		t.Setenv("LOCALAPPDATA", home)
		t.Setenv("USERPROFILE", home)
	}
}

func testDefaultBackupParent(projectID string) string {
	base := DefaultFolder()
	if !filepath.IsAbs(base) {
		base = filepath.Join(os.Getenv("HOME"), base)
	}
	return filepath.Join(base, projectID)
}
