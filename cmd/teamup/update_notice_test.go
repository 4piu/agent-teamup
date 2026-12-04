package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/packageacquire"
	"github.com/4piu/agent-teamup/internal/project"
)

// releaseSource serves one release list with the given versions (core and
// webui assets) and counts the requests.
func releaseSource(t *testing.T, requests *atomic.Int32, fail *atomic.Bool, versions map[string]string) string {
	t.Helper()
	platform := packageacquire.Platform()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if fail.Load() {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		assets := []map[string]string{{"name": "SHA256SUMS", "browser_download_url": "http://x/sums"}}
		for pkg, version := range versions {
			prefix := "teamup-" + pkg
			if pkg == "teamup" {
				prefix = "teamup"
			}
			assets = append(assets, map[string]string{"name": prefix + "_" + version + "_" + platform + ".tar.gz", "browser_download_url": "http://x/" + pkg})
		}
		_ = json.NewEncoder(w).Encode([]any{map[string]any{"tag_name": "v1.2.0", "assets": assets}})
	}))
	t.Cleanup(server.Close)
	trustServer(t, server)
	return server.URL
}

// trustServer makes the release client accept the fake source's certificate.
func trustServer(t *testing.T, server *httptest.Server) {
	t.Helper()
	old := http.DefaultTransport
	http.DefaultTransport = server.Client().Transport
	t.Cleanup(func() { http.DefaultTransport = old })
}

func noticeParts() []updatePart {
	return []updatePart{{"teamup", "teamup", "1.0.0"}, {"core", "core", "1.1.0"}, {"teamup.webui", "webui", "1.2.0"}, {"teamup.session-manager", "session-manager", "1.0.0"}}
}

// A-1: older parts are listed in order; current parts and parts without a
// release for this computer are not.
func TestUpdateNoticeLine(t *testing.T) {
	var requests atomic.Int32
	var fail atomic.Bool
	t.Setenv("TEAMUP_RELEASE_API_BASE", releaseSource(t, &requests, &fail, map[string]string{"teamup": "1.2.0", "core": "1.2.0", "webui": "1.2.0"}))
	root := t.TempDir()
	updates, ok := updatesFor(testCtx(t), root, "stable", noticeParts())
	if !ok || len(updates) != 2 || updates[0] != (updateNotice{"teamup", "1.0.0", "1.2.0"}) || updates[1] != (updateNotice{"core", "1.1.0", "1.2.0"}) {
		t.Fatalf("updates %v ok=%v", updates, ok)
	}
	want := "Update available: teamup 1.0.0 → 1.2.0, core 1.1.0 → 1.2.0. Run: teamup update"
	if got := updateLine(updates); got != want {
		t.Fatalf("line %q", got)
	}
	got := string(withUpdatesField([]byte("{\"state\":\"running\"}\n"), updates, true))
	var decoded struct {
		State   string         `json:"state"`
		Updates []updateNotice `json:"updates"`
	}
	if err := json.Unmarshal([]byte(got), &decoded); err != nil || decoded.State != "running" || len(decoded.Updates) != 2 || decoded.Updates[1].Part != "core" {
		t.Fatalf("json %q: %v", got, err)
	}
	// All current: no line, an empty array.
	current := []updatePart{{"teamup", "teamup", "1.2.0"}, {"core", "core", "1.2.0"}}
	updates, ok = updatesFor(testCtx(t), t.TempDir(), "stable", current)
	if !ok || updateLine(updates) != "" || !strings.Contains(string(withUpdatesField([]byte("{}"), updates, ok)), `"updates":[]`) {
		t.Fatalf("current: %v %v", updates, ok)
	}
	// No answer: the field is left out.
	if out := string(withUpdatesField([]byte("{\"a\":1}\n"), nil, false)); out != "{\"a\":1}\n" {
		t.Fatalf("unanswered json %q", out)
	}
}

// A-2: cache reuse, staleness, channel, failure and clearing.
func TestUpdateNoticeCache(t *testing.T) {
	var requests atomic.Int32
	var fail atomic.Bool
	t.Setenv("TEAMUP_RELEASE_API_BASE", releaseSource(t, &requests, &fail, map[string]string{"core": "1.2.0"}))
	root := t.TempDir()
	parts := noticeParts()
	if _, ok := updatesFor(testCtx(t), root, "stable", parts); !ok || requests.Load() != 1 {
		t.Fatalf("first read: requests %d", requests.Load())
	}
	info, err := os.Stat(updateCheckPath(root))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("cache file %v %v", info, err)
	}
	if updates, ok := updatesFor(testCtx(t), root, "stable", parts); !ok || len(updates) != 1 || requests.Load() != 1 {
		t.Fatalf("second status read again: requests %d", requests.Load())
	}
	// Another channel reads again.
	updatesFor(testCtx(t), root, "nightly", parts)
	if requests.Load() != 2 {
		t.Fatalf("channel change: requests %d", requests.Load())
	}
	// A stale cache reads again; an unreachable source gives no answer and
	// keeps the old file.
	stale, _ := json.Marshal(updateCheckFile{CheckedAt: time.Now().Add(-25 * time.Hour), Channel: "stable", Newest: map[string]string{"core": "1.1.5"}})
	if err := os.WriteFile(updateCheckPath(root), stale, 0o600); err != nil {
		t.Fatal(err)
	}
	fail.Store(true)
	before := requests.Load()
	if updates, ok := updatesFor(testCtx(t), root, "stable", parts); ok || updates != nil || requests.Load() != before+1 {
		t.Fatalf("unreachable: %v %v", updates, ok)
	}
	if kept, _ := os.ReadFile(updateCheckPath(root)); string(kept) != string(stale) {
		t.Fatalf("old cache changed: %s", kept)
	}
	// A cache that can't be read strictly counts as absent.
	if err := os.WriteFile(updateCheckPath(root), []byte(`{"checked_at":"`+time.Now().Format(time.RFC3339)+`","channel":"stable","newest":{},"extra":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	before = requests.Load()
	updatesFor(testCtx(t), root, "stable", parts)
	if requests.Load() != before+1 {
		t.Fatal("a malformed cache was used")
	}
	clearUpdateCheck(root)
	if _, err := os.Stat(updateCheckPath(root)); !os.IsNotExist(err) {
		t.Fatalf("cache not cleared: %v", err)
	}
	if !strings.HasSuffix(updateCheckPath(root), filepath.Join(".teamup", "run", "update-check.json")) {
		t.Fatal(updateCheckPath(root))
	}
}

// A-2: a source that never answers yields no result within the 5 s bound.
func TestUpdateNoticeTimeout(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-release }))
	t.Cleanup(func() { close(release); server.Close() })
	trustServer(t, server)
	t.Setenv("TEAMUP_RELEASE_API_BASE", server.URL)
	start := time.Now()
	if _, ok := updatesFor(testCtx(t), t.TempDir(), "stable", noticeParts()); ok {
		t.Fatal("expected no answer")
	}
	if took := time.Since(start); took > updateCheckTimeout+2*time.Second {
		t.Fatal(fmt.Sprint("took ", took))
	}
}

func testCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), updateCheckTimeout)
	t.Cleanup(cancel)
	return ctx
}

// The installed-version read runs inside the check's deadline: a hung
// teamup command gives "none", so its part is left out, and returns on time.
func TestInstalledManagerVersionHonoursDeadline(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	bin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "teamup"), []byte("#!/bin/sh\nexec sleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	start := time.Now()
	if got := installedManagerVersionCtx(ctx); got != "none" || time.Since(start) > 3*time.Second {
		t.Fatalf("got %q after %v", got, time.Since(start))
	}
}

// A-2: `teamup update` and `teamup install` remove the cache, whether or not
// they succeed.
func TestUpdateAndInstallClearTheCache(t *testing.T) {
	var requests atomic.Int32
	var fail atomic.Bool
	fail.Store(true)
	t.Setenv("TEAMUP_RELEASE_API_BASE", releaseSource(t, &requests, &fail, nil))
	t.Setenv("HOME", t.TempDir())
	selected, err := project.Init(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(selected.Root)
	seed := func() {
		t.Helper()
		writeUpdateCache(selected.Root, updateCheckFile{CheckedAt: time.Now().UTC(), Channel: "stable", Newest: map[string]string{"core": "9.9.9"}})
		if _, err := os.Stat(updateCheckPath(selected.Root)); err != nil {
			t.Fatal(err)
		}
	}
	gone := func(what string) {
		t.Helper()
		if _, err := os.Stat(updateCheckPath(selected.Root)); !os.IsNotExist(err) {
			t.Fatalf("%s left the cache: %v", what, err)
		}
	}
	seed()
	_ = runUpdate(nil)
	gone("update")
	seed()
	_ = runInstall([]string{"core@0.0.1"})
	gone("install")
	seed()
	_ = runInstall([]string{"--from", filepath.Join(t.TempDir(), "missing")})
	gone("install --from")
}
