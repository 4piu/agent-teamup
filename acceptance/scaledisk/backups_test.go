//go:build acceptance

package scaledisk

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
)

var removedLine = regexp.MustCompile(`(?m)^Removed (\d+) older backup\(s\) from (.+)\.$`)

// backupSeries is A-9 / A-10: rounds of backups into the default folder with
// new and removed attachments between them.
func backupSeries(t *testing.T, stopped bool) {
	att, size := envInt("SD_ATT", 2000), envInt("SD_ATT_KB", 1024)*1024
	t.Logf("SCALE attachments=%d x %d KiB; 50 new and 5 removed per round (contract: 2000 x 1024)", att, size/1024)
	f := newFixture(t)
	f.up()
	ids := f.seedAttachments(att, size, "base")
	op := f.operator()
	var kept []string
	for round := 1; round <= 10; round++ {
		if stopped {
			f.down()
		}
		out, code, path := f.backup()
		if code != 0 || path == "" {
			t.Fatalf("round %d: backup exit %d:\n%s", round, code, out)
		}
		kept = append(kept, filepath.Base(path))
		if len(kept) > 5 {
			if m := removedLine.FindStringSubmatch(out); m == nil || m[1] != "1" || m[2] != f.defaultBackups() {
				t.Errorf("round %d: want `Removed 1 older backup(s) from %s.`, output:\n%s", round, f.defaultBackups(), out)
			}
			kept = kept[len(kept)-5:]
		} else if removedLine.MatchString(out) {
			t.Errorf("round %d: nothing to remove yet but output says:\n%s", round, out)
		}
		dirs := f.backupDirs()
		if strings.Join(dirs, ",") != strings.Join(kept, ",") {
			t.Fatalf("round %d: default folder holds %v, want the newest five %v", round, dirs, kept)
		}
		m := verifyBackup(t, path)
		if m.FormatVersion != 2 || m.BackupKind != "default" {
			t.Errorf("round %d: manifest format_version %d backup_kind %q, want 2 and default", round, m.FormatVersion, m.BackupKind)
		}
		if len(dirs) > 1 {
			prev := filepath.Join(f.defaultBackups(), dirs[len(dirs)-2])
			shared := 0
			for _, e := range m.Files {
				if !strings.HasPrefix(e.Path, "data/attachments/") || e.Status != "ok" {
					continue
				}
				d1, i1 := inode(t, filepath.Join(path, filepath.FromSlash(e.Path)))
				if d2, i2 := statInode(filepath.Join(prev, filepath.FromSlash(e.Path))); d2 != 0 && d1 == d2 && i1 == i2 {
					shared++
				}
			}
			if wantMin := att - 50*round - 5*round; shared < max(wantMin, 1) {
				t.Errorf("round %d: only %d attachments share an inode with the previous backup", round, shared)
			}
		}
		if round == 10 {
			limit := int64(3 << 30)
			if att*size < 2<<30 {
				limit = int64(att) * int64(size) * 3 / 2
			}
			if used := duBytes(t, f.defaultBackups()); used > limit {
				t.Errorf("default folder uses %d bytes after backup 10, over %d (one copy of the attachments plus five databases)", used, limit)
			}
			break
		}
		if stopped {
			f.up()
			op = f.operator()
		}
		ids = append(ids, f.seedAttachments(50, size, fmt.Sprintf("r%02d", round))...)
		for _, id := range ids[:5] {
			if r := f.do(http.MethodDelete, "/v1/attachments/"+id, op, nil); r.Status >= 300 {
				t.Fatalf("fixture precondition: remove attachment %s: %d %s", id, r.Status, r.Body)
			}
		}
		ids = ids[5:]
	}
}

func statInode(path string) (uint64, uint64) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, 0
	}
	st := info.Sys().(*syscall.Stat_t)
	return uint64(st.Dev), st.Ino
}

// A-9: ten backups of a growing attachment set, room running (R-11, R-15, R-16, R-18).
func TestA9TenBackupsRoomRunning(t *testing.T) { backupSeries(t, false) }

// A-10: the same ten backups with the room stopped, through the CLI's own path.
func TestA10TenBackupsRoomStopped(t *testing.T) { backupSeries(t, true) }

// A-11: six default backups, then three with --to (R-12, R-15).
func TestA11ExplicitBackupsAreNeverPruned(t *testing.T) {
	f := newFixture(t)
	f.up()
	f.seedAttachments(20, 256*1024, "a11")
	for i := 0; i < 6; i++ {
		if out, code, _ := f.backup(); code != 0 {
			t.Fatalf("default backup %d: exit %d\n%s", i, code, out)
		}
	}
	newest := filepath.Join(f.defaultBackups(), f.backupDirs()[4])
	var explicit []string
	for i := 0; i < 3; i++ {
		target := filepath.Join(f.root, "explicit", fmt.Sprint(i))
		out, code, path := f.backup("--to", target)
		if code != 0 || removedLine.MatchString(out) {
			t.Fatalf("--to backup %d: exit %d, output (must remove nothing):\n%s", i, code, out)
		}
		explicit = append(explicit, path)
	}
	if got := len(f.backupDirs()); got != 5 {
		t.Errorf("default folder holds %d backups, want 5: %v", got, f.backupDirs())
	}
	for _, p := range explicit {
		m := verifyBackup(t, p)
		if m.BackupKind != "explicit" || m.FormatVersion != 2 {
			t.Errorf("%s: backup_kind %q format_version %d, want explicit and 2", p, m.BackupKind, m.FormatVersion)
		}
		linked := 0
		for _, e := range m.Files {
			if strings.HasPrefix(e.Path, "data/attachments/") {
				d1, i1 := inode(t, filepath.Join(p, filepath.FromSlash(e.Path)))
				if d2, i2 := statInode(filepath.Join(newest, filepath.FromSlash(e.Path))); d1 == d2 && i1 == i2 {
					linked++
				}
			}
		}
		if linked == 0 {
			t.Errorf("%s shares no attachment with the newest default backup", p)
		}
	}
}

// A-12: --to onto another filesystem cannot link (R-17).
func TestA12CrossFilesystemCopiesAndSaysSo(t *testing.T) {
	f := newFixture(t)
	f.up()
	n := 12
	f.seedAttachments(n, 64*1024, "a12")
	if out, code, _ := f.backup(); code != 0 {
		t.Fatalf("fixture precondition: default backup: %d\n%s", code, out)
	}
	shm, err := os.MkdirTemp("/dev/shm", "sd-a12-")
	if err != nil {
		t.Skipf("no /dev/shm: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(shm) })
	d1, _ := inode(t, shm)
	d2, _ := inode(t, f.defaultBackups())
	if d1 == d2 {
		t.Skip("/dev/shm is on the same filesystem as the scratch")
	}
	out, code, path := f.backup("--to", filepath.Join(shm, "backup"))
	want := fmt.Sprintf("Copied %d attachment(s) in full because they couldn't be linked to the previous backup.", n)
	if code != 0 || !strings.Contains(out, want) {
		t.Fatalf("want exit 0 and %q, got exit %d:\n%s", want, code, out)
	}
	verifyBackup(t, path)
}

// A-13: the default folder holds things Teamup didn't make (R-10, R-14).
func TestA13ForeignEntriesUntouched(t *testing.T) {
	f := newFixture(t)
	f.up()
	f.setConfig("backup_keep", "2")
	dir := f.defaultBackups()
	foreign := filepath.Join(dir, "20200101T000000.000Z")
	if err := os.MkdirAll(foreign, 0o700); err != nil {
		t.Fatal(err)
	}
	manifest, _ := json.Marshal(map[string]any{"format_version": 2, "project_id": "prj_someoneelse", "backup_kind": "default", "files": []any{}})
	person := filepath.Join(dir, "notes-from-a-person.txt")
	leftover := filepath.Join(dir, ".teamup-backup-leftover")
	for path, data := range map[string][]byte{filepath.Join(foreign, "manifest.json"): manifest, person: []byte("keep me\n"), filepath.Join(leftover, "partial"): []byte("x")} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 4; i++ {
		if out, code, _ := f.backup(); code != 0 {
			t.Fatalf("backup %d: exit %d\n%s", i, code, out)
		}
	}
	if data, err := os.ReadFile(person); err != nil || string(data) != "keep me\n" {
		t.Errorf("the person's file was changed or removed: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(foreign, "manifest.json")); err != nil || string(data) != string(manifest) {
		t.Errorf("another project's backup folder was changed or removed: %v", err)
	}
	if _, err := os.Lstat(leftover); err == nil {
		t.Errorf("the leftover staging folder is still there")
	}
	teamupMade := 0
	for _, name := range f.backupDirs() {
		if name != filepath.Base(foreign) {
			teamupMade++
		}
	}
	if teamupMade != 2 {
		t.Errorf("%d Teamup backups kept, want backup_keep 2 (the foreign folder is not counted): %v", teamupMade, f.backupDirs())
	}
}

// A-14: an older backup that cannot be removed never fails the new one (R-13).
func TestA14UnremovableOlderBackup(t *testing.T) {
	notRoot(t)
	f := newFixture(t)
	f.up()
	f.setConfig("backup_keep", "2")
	f.seedAttachments(5, 32*1024, "a14")
	for i := 0; i < 2; i++ {
		f.backup()
	}
	oldest := filepath.Join(f.defaultBackups(), f.backupDirs()[0])
	if err := os.Chmod(oldest, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(oldest, 0o700) })
	out, code, path := f.backup()
	if path == "" || code != 1 {
		t.Fatalf("want a complete backup and exit 1, got exit %d:\n%s", code, out)
	}
	if !strings.Contains(out, "Couldn't remove older backup "+oldest+": ") {
		t.Errorf("output does not name %s as line 4:\n%s", oldest, out)
	}
	verifyBackup(t, path)
	// The same, through the room: remove_failed lists it, removed lists the rest.
	op := f.operator()
	r := f.do(http.MethodPost, "/v1/backup", op, map[string]any{})
	var answer struct {
		Removed      []string `json:"removed"`
		RemoveFailed []struct {
			Path   string `json:"path"`
			Reason string `json:"reason"`
		} `json:"remove_failed"`
	}
	r.decode(t, &answer)
	if r.Status != http.StatusCreated || len(answer.RemoveFailed) != 1 || answer.RemoveFailed[0].Path != oldest || answer.RemoveFailed[0].Reason == "" {
		t.Errorf("POST /v1/backup: %d %s; want 201 with remove_failed naming %s", r.Status, r.Body, oldest)
	}
	if err := os.Chmod(oldest, 0o700); err != nil {
		t.Fatal(err)
	}
	if out, code, _ := f.backup(); code != 0 || !removedLine.MatchString(out) {
		t.Errorf("after the fix the next backup should remove it (exit %d):\n%s", code, out)
	}
	if _, err := os.Lstat(oldest); err == nil {
		t.Errorf("%s was not removed by the next backup", oldest)
	}
}

// A-15: the POST /v1/backup answer matches BackupResult in scaledisk.yaml.
func TestA15BackupAnswerShape(t *testing.T) {
	f := newFixture(t)
	f.up()
	f.seedAttachments(3, 16*1024, "a15")
	op := f.operator()
	check := func(label string, body map[string]any, explicit bool) {
		r := f.do(http.MethodPost, "/v1/backup", op, body)
		if r.Status != http.StatusCreated {
			t.Fatalf("%s: %d %s", label, r.Status, r.Body)
		}
		var raw map[string]json.RawMessage
		r.decode(t, &raw)
		for _, k := range []string{"path", "missing", "copied_attachments", "removed", "remove_failed"} {
			if _, ok := raw[k]; !ok {
				t.Errorf("%s: answer has no %q: %s", label, k, r.Body)
			}
		}
		for k := range raw {
			switch k {
			case "path", "missing", "copied_attachments", "removed", "remove_failed":
			case "previous_error": // R-15: only when a --to backup couldn't read the default folder
				if !explicit {
					t.Errorf("%s: previous_error on a default backup: %s", label, r.Body)
				}
			default:
				t.Errorf("%s: answer has the extra field %q", label, k)
			}
		}
		var typed struct {
			Path     string   `json:"path"`
			Missing  []string `json:"missing"`
			Copied   *int     `json:"copied_attachments"`
			Removed  []string `json:"removed"`
			Failures []struct {
				Path   string `json:"path"`
				Reason string `json:"reason"`
			} `json:"remove_failed"`
		}
		if err := json.Unmarshal(r.Body, &typed); err != nil || !filepath.IsAbs(typed.Path) || typed.Copied == nil || *typed.Copied < 0 ||
			string(raw["missing"]) == "null" || string(raw["removed"]) == "null" || string(raw["remove_failed"]) == "null" {
			t.Errorf("%s: answer does not conform to BackupResult: %s (%v)", label, r.Body, err)
		}
		if explicit && len(typed.Removed) != 0 {
			t.Errorf("%s: an explicit backup lists removed backups %v", label, typed.Removed)
		}
	}
	check("omitted target", map[string]any{}, false)
	check("empty target", map[string]any{"target": ""}, false)
	check("explicit target", map[string]any{"target": filepath.Join(f.root, "explicit-15")}, true)
}

// A-23: a --to backup whose default folder cannot be read still succeeds and
// copies every attachment (R-15), with the room running and stopped.
func TestA23UnreadableDefaultFolder(t *testing.T) {
	notRoot(t)
	for _, running := range []bool{true, false} {
		name := map[bool]string{true: "room running", false: "room stopped"}[running]
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.up()
			n := 8
			f.seedAttachments(n, 32*1024, "a23")
			dir := f.defaultBackups()
			if out, code, _ := f.backup(); code != 0 {
				t.Fatalf("fixture precondition: default backup: %d\n%s", code, out)
			}
			if !running {
				f.down()
			}
			if err := os.Chmod(dir, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
			target := filepath.Join(f.root, "explicit-23")
			out, code, path := f.backup("--to", target)
			if code != 0 || path == "" {
				t.Fatalf("--to backup with an unreadable default folder: exit %d\n%s", code, out)
			}
			want := "Couldn't read " + dir + ": "
			if !strings.Contains(out, want) || !strings.Contains(out, " Every attachment was copied in full.") || strings.Contains(out, "attachment(s) in full because") {
				t.Errorf("want line 2b (%q... Every attachment was copied in full.) and not line 2:\n%s", want, out)
			}
			m := verifyBackup(t, path)
			attachments := 0
			for _, e := range m.Files {
				if strings.HasPrefix(e.Path, "data/attachments/") && e.Status == "ok" {
					attachments++
					if info, err := os.Stat(filepath.Join(path, filepath.FromSlash(e.Path))); err != nil || info.Sys().(*syscall.Stat_t).Nlink != 1 {
						t.Errorf("%s is linked, not copied", e.Path)
					}
				}
			}
			if attachments != n {
				t.Errorf("backup holds %d attachments, want %d", attachments, n)
			}
			if running {
				op := f.operator()
				r := f.do(http.MethodPost, "/v1/backup", op, map[string]any{"target": filepath.Join(f.root, "explicit-23b")})
				var answer struct {
					PreviousError *string `json:"previous_error"`
				}
				r.decode(t, &answer)
				if r.Status != http.StatusCreated || answer.PreviousError == nil || *answer.PreviousError == "" {
					t.Errorf("POST /v1/backup with --to: %d %s; want 201 with previous_error", r.Status, r.Body)
				}
			}
			// Restored, a default backup links from the earlier default backup as usual.
			if err := os.Chmod(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if !running {
				f.up()
			}
			before := f.backupDirs()
			out, code, next := f.backup()
			if code != 0 || next == "" {
				t.Fatalf("default backup after restoring the folder: exit %d\n%s", code, out)
			}
			prev := filepath.Join(dir, before[len(before)-1])
			linked := 0
			for _, e := range readManifest(t, next).Files {
				if strings.HasPrefix(e.Path, "data/attachments/") {
					d1, i1 := inode(t, filepath.Join(next, filepath.FromSlash(e.Path)))
					if d2, i2 := statInode(filepath.Join(prev, filepath.FromSlash(e.Path))); d1 == d2 && i1 == i2 {
						linked++
					}
				}
			}
			if linked != n {
				t.Errorf("only %d of %d attachments are linked from the earlier default backup", linked, n)
			}
		})
	}
}

// A-23, second arm: a newer stamp-named folder whose manifest.json cannot be
// read is not a backup Teamup made (R-10): skipped, never counted, never
// removed, never the previous backup.
func TestA23bUnreadableManifestFolderIsSkipped(t *testing.T) {
	notRoot(t)
	f := newFixture(t)
	f.up()
	f.setConfig("backup_keep", "2")
	n := 6
	f.seedAttachments(n, 32*1024, "a23b")
	dir := f.defaultBackups()
	if out, code, _ := f.backup(); code != 0 {
		t.Fatalf("fixture precondition: first default backup: %d\n%s", code, out)
	}
	odd := filepath.Join(dir, "20991231T000000.000Z")
	if err := os.MkdirAll(odd, 0o700); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(odd, "manifest.json")
	if err := os.WriteFile(manifest, []byte("{}"), 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(manifest, 0o600) })
	linkedFrom := func(label, path, prev string) {
		t.Helper()
		verifyBackup(t, path)
		linked := 0
		for _, e := range readManifest(t, path).Files {
			if strings.HasPrefix(e.Path, "data/attachments/") {
				d1, i1 := inode(t, filepath.Join(path, filepath.FromSlash(e.Path)))
				if d2, i2 := statInode(filepath.Join(prev, filepath.FromSlash(e.Path))); d1 == d2 && i1 == i2 {
					linked++
				}
			}
		}
		if linked != n {
			t.Errorf("%s: %d of %d attachments linked from the newest readable default backup %s", label, linked, n, prev)
		}
	}
	prev := filepath.Join(dir, f.backupDirsExcept("20991231T000000.000Z")[0])
	for i := 0; i < 2; i++ {
		out, code, path := f.backup()
		if code != 0 || path == "" || strings.Contains(out, "Couldn't") {
			t.Fatalf("default backup %d beside the unreadable folder: exit %d\n%s", i+1, code, out)
		}
		linkedFrom(fmt.Sprintf("default backup %d", i+1), path, prev)
		prev = path
	}
	out, code, path := f.backup("--to", filepath.Join(f.root, "explicit-23b"))
	if code != 0 || path == "" || strings.Contains(out, "Couldn't") {
		t.Fatalf("--to backup beside the unreadable folder: exit %d\n%s", code, out)
	}
	linkedFrom("--to backup", path, prev)
	if _, err := os.Lstat(manifest); err != nil {
		t.Errorf("the unreadable folder was changed or removed: %v", err)
	}
	if got := f.backupDirsExcept("20991231T000000.000Z"); len(got) != 2 {
		t.Errorf("%d Teamup backups kept, want backup_keep 2 (the unreadable folder is not counted): %v", len(got), got)
	}
}

// backupDirsExcept is backupDirs without the named folder.
func (f *fixture) backupDirsExcept(name string) []string {
	var out []string
	for _, d := range f.backupDirs() {
		if d != name {
			out = append(out, d)
		}
	}
	return out
}
