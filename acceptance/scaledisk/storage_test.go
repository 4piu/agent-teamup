//go:build acceptance

package scaledisk

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	gib100x200 = int64(200) * 100 * mib // 20 GiB of apparent size
	attText20  = "Attachments use 20 GB. Nothing is removed automatically."
)

// sparseAttachments makes n sparse files of size bytes directly in
// data/attachments.
func (f *fixture) sparseAttachments(n int, size int64, first ...int) int64 {
	f.t.Helper()
	if err := os.MkdirAll(f.attachmentsDir(), 0o700); err != nil {
		f.t.Fatal(err)
	}
	var total int64
	for i := 0; i < n; i++ {
		if len(first) > 0 {
			i = first[0]
		}
		path := filepath.Join(f.attachmentsDir(), fmt.Sprintf("att_sd%04d", i))
		file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			f.t.Fatal(err)
		}
		if err := file.Truncate(size); err != nil {
			f.t.Fatal(err)
		}
		file.Close()
		total += size
	}
	return total
}

// sparse20GiB makes 200 sparse files whose sizes add up to exactly 20 GiB
// (200 x 100 MiB is 19.5 GiB and reads "19.5 GB"; the contract's "20 GB" needs 20 GiB).
func (f *fixture) sparse20GiB() int64 {
	f.t.Helper()
	const total = int64(20) << 30
	each := total / 200
	extra := total - each*200
	var sum int64
	for i := 0; i < 200; i++ {
		size := each
		if i == 199 {
			size += extra
		}
		sum += f.sparseAttachments(1, size, i)
	}
	if sum != total {
		f.t.Fatalf("fixture precondition: %d bytes, want %d", sum, total)
	}
	return sum
}

func countFiles(t *testing.T, dir string) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	return len(entries)
}

type storageJSON struct {
	Storage *struct {
		AttachmentsBytes     *int64  `json:"attachments_bytes"`
		AttachmentsWarnBytes *int64  `json:"attachments_warn_bytes"`
		Error                *string `json:"error"`
	} `json:"storage"`
}

// The CLI and room see 20 GiB of sparse attachments at the defaults.
// The browser spec checks the page text.
func TestAttachmentNoticeCLI(t *testing.T) {
	f := newFixture(t)
	f.up()
	want := f.sparse20GiB()
	before := countFiles(t, f.attachmentsDir())
	check := func(label string) {
		out := f.must("check")
		lines := strings.Split(out, "\n")
		at := -1
		for i, l := range lines {
			if strings.HasPrefix(l, "Project:") {
				at = i
			}
		}
		if at < 0 || at+1 >= len(lines) || lines[at+1] != attText20 {
			t.Errorf("%s: the line after `Project:` should be %q:\n%s", label, attText20, out)
		}
		var doc storageJSON
		if err := json.Unmarshal([]byte(f.must("check", "--json")), &doc); err != nil || doc.Storage == nil ||
			doc.Storage.AttachmentsBytes == nil || *doc.Storage.AttachmentsBytes != want ||
			doc.Storage.AttachmentsWarnBytes == nil || *doc.Storage.AttachmentsWarnBytes != 5368709120 {
			t.Errorf("%s: --json storage should be {attachments_bytes %d, attachments_warn_bytes 5368709120}: %v %+v", label, want, err, doc.Storage)
		}
	}
	check("room running")
	f.down()
	check("room stopped")
	f.up()
	wait := time.Duration(envInt("SD_MAINTENANCE_WAIT_S", 300)) * time.Second
	time.Sleep(wait)
	if after := countFiles(t, f.attachmentsDir()); after != before {
		t.Errorf("attachments folder went from %d to %d files while the notice showed", before, after)
	}
}

// (CLI): raising attachments_warn_bytes above the size removes the line.
func TestRaisedThresholdHidesNotice(t *testing.T) {
	f := newFixture(t)
	f.up()
	f.sparse20GiB()
	if !strings.Contains(f.must("check"), attText20) {
		t.Fatalf("fixture precondition: the notice is not showing at the default threshold")
	}
	f.setConfig("attachments_warn_bytes", fmt.Sprint(int64(30)<<30))
	f.waitFor(30*time.Second, func() bool { return !strings.Contains(f.must("check"), "Attachments use") }, "the attachment line gone from `teamup check`")
	f.down()
	if strings.Contains(f.must("check"), "Attachments use") {
		t.Errorf("with the room stopped the saved setting is not read")
	}
}

// GET /v1/diagnostics/storage.
func TestStorageRoute(t *testing.T) {
	notRoot(t)
	f := newFixture(t)
	f.up()
	want := f.sparseAttachments(7, 3*mib+17)
	op := f.operator()
	r := f.do(http.MethodGet, "/v1/diagnostics/storage", op, nil)
	var raw map[string]json.RawMessage
	r.decode(t, &raw)
	var typed struct {
		Bytes int64 `json:"attachments_bytes"`
		Warn  int64 `json:"attachments_warn_bytes"`
	}
	_ = json.Unmarshal(r.Body, &typed)
	if r.Status != http.StatusOK || len(raw) != 3 || raw["parts"] == nil || typed.Bytes != want || typed.Warn != 5368709120 {
		t.Errorf("operator read: %d %s; want exactly {attachments_bytes %d, attachments_warn_bytes 5368709120, parts}", r.Status, r.Body, want)
	}
	var parts map[string]struct {
		Bytes *int64 `json:"bytes"`
	}
	err := json.Unmarshal(raw["parts"], &parts)
	for _, name := range []string{"database", "attachments", "logs", "programs", "other"} {
		if _, ok := parts[name]; !ok {
			err = fmt.Errorf("missing part %q", name)
		}
	}
	if err != nil || len(parts) != 5 || parts["attachments"].Bytes == nil || *parts["attachments"].Bytes != want {
		t.Errorf("parts: %v %s; want database, attachments, logs, programs and other, with attachments %d bytes", err, raw["parts"], want)
	}
	// An agent session is refused with the shared envelope.
	f.enroll("attachment-owner-agent", "Attachment Owner")
	agent := f.connect("attachment-owner-agent", "Attachment Owner", nil)
	denied := f.do(http.MethodGet, "/v1/diagnostics/storage", agent.Handle, nil)
	var env struct {
		Error struct {
			Code    string         `json:"code"`
			Message string         `json:"message"`
			Details map[string]any `json:"details"`
		} `json:"error"`
	}
	denied.decode(t, &env)
	if denied.Status != http.StatusForbidden || env.Error.Code != "forbidden" || env.Error.Details == nil {
		t.Errorf("agent read: %d %s; want 403 forbidden with details {}", denied.Status, denied.Body)
	}
	// Unreadable folder: 500 storage_unavailable, and the CLI's own sentence.
	if err := os.Chmod(f.attachmentsDir(), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(f.attachmentsDir(), 0o700) })
	failed := f.do(http.MethodGet, "/v1/diagnostics/storage", op, nil)
	failed.decode(t, &env)
	if failed.Status != http.StatusInternalServerError || env.Error.Code != "storage_unavailable" ||
		!strings.HasPrefix(env.Error.Message, "Couldn't measure attachments: ") || !strings.HasSuffix(env.Error.Message, ".") || env.Error.Details == nil {
		t.Errorf("unreadable folder: %d %s; want 500 storage_unavailable `Couldn't measure attachments: <reason>.`", failed.Status, failed.Body)
	}
	out, errOut, code := f.run("check")
	if !strings.Contains(out, "Couldn't measure attachments: ") {
		t.Errorf("`teamup check` (exit %d) should print `Couldn't measure attachments: <reason>.`:\n%s%s", code, out, errOut)
	}
	var doc storageJSON
	jsonOut, _, _ := f.run("check", "--json")
	if err := json.Unmarshal([]byte(jsonOut), &doc); err != nil || doc.Storage == nil || doc.Storage.Error == nil || *doc.Storage.Error == "" {
		t.Errorf("--json storage should be {error: <reason>} for an unreadable folder: %v %s", err, jsonOut)
	}
}
