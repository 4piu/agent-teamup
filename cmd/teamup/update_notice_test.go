package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/buildinfo"
	"github.com/4piu/agent-teamup/internal/management"
	"github.com/4piu/agent-teamup/internal/packageacquire"
	"github.com/4piu/agent-teamup/internal/plugininstall"
	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

// releaseSource serves one release list with the given versions (core and
// webui assets) and counts the requests.
func releaseSource(t *testing.T, requests *atomic.Int32, fail *atomic.Bool, version string, packages ...string) string {
	t.Helper()
	platform := packageacquire.Platform()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if fail.Load() {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		assets := []map[string]string{{"name": "SHA256SUMS", "browser_download_url": "http://x/sums"}}
		for _, pkg := range packages {
			prefix := "teamup-" + pkg
			if pkg == "teamup" {
				prefix = "teamup"
			}
			archive := prefix + "_" + version + "_" + platform + ".tar.gz"
			assets = append(assets, map[string]string{"name": archive, "browser_download_url": "http://x/" + pkg})
			if pkg != "teamup" && pkg != "core" {
				assets = append(assets, map[string]string{"name": archive + ".sha256", "browser_download_url": "http://x/" + pkg + ".sha256"})
			}
		}
		_ = json.NewEncoder(w).Encode([]any{map[string]any{"tag_name": "v" + version, "assets": assets}})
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

// Older parts are listed in order; current parts and parts without a
// release for this computer are not.
func TestUpdateNoticeLine(t *testing.T) {
	var requests atomic.Int32
	var fail atomic.Bool
	t.Setenv("TEAMUP_RELEASE_API_BASE", releaseSource(t, &requests, &fail, "1.2.0", "teamup", "core", "webui"))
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

func TestUpdateNoticeOnlyChecksLauncherForTheSelectedChannel(t *testing.T) {
	var requests atomic.Int32
	var fail atomic.Bool
	const latest = "2.0.0"
	t.Setenv("TEAMUP_RELEASE_API_BASE", releaseSource(t, &requests, &fail, latest, "teamup", "core", "webui", "session-manager"))
	home := t.TempDir()
	localAppData := setInstallFixtureHome(t, home)
	launcher := installedLauncherFixturePath(home, localAppData)
	copyTestCommand(t, launcher, commandFixture{Default: `{"manager":{"version":"dev"}}`})
	root := t.TempDir()
	updates, ok := checkForUpdates(root, "stable")
	if !ok || len(updates) != 0 {
		t.Fatalf("source build produced an update notice: %v, answered=%v", updates, ok)
	}
	replacement := filepath.Join(filepath.Dir(launcher), programName("replacement"))
	copyTestCommand(t, replacement, commandFixture{Default: `{"manager":{"version":"1.0.0"}}`})
	if err := os.Remove(launcher); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, launcher); err != nil {
		t.Fatal(err)
	}
	for i, channel := range []string{"stable", "stable", "dev"} {
		updates, ok := checkForUpdates(root, channel)
		want := updateNotice{"teamup", "1.0.0", latest}
		if !ok || len(updates) != 1 || updates[0] != want {
			t.Fatalf("launcher update notice = %v, answered=%v, want [%v]", updates, ok, want)
		}
		cache, fresh := readUpdateCache(root, channel, time.Now())
		if !fresh || len(cache) != 1 || cache["teamup"] != latest {
			t.Fatalf("unexpected %s cache: %v, fresh=%v", channel, cache, fresh)
		}
		if got, want := requests.Load(), []int32{1, 1, 2}[i]; got != want {
			t.Errorf("%s release reads=%d, want %d", channel, got, want)
		}
	}
}

// Cache reuse, staleness, channel, failure and clearing.
func TestUpdateNoticeCache(t *testing.T) {
	var requests atomic.Int32
	var fail atomic.Bool
	t.Setenv("TEAMUP_RELEASE_API_BASE", releaseSource(t, &requests, &fail, "1.2.0", "core"))
	root := t.TempDir()
	parts := noticeParts()
	if _, ok := updatesFor(testCtx(t), root, "stable", parts); !ok || requests.Load() != 1 {
		t.Fatalf("first read: requests %d", requests.Load())
	}
	info, err := os.Stat(updateCheckPath(root))
	if err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o600) {
		t.Fatalf("cache file %v %v", info, err)
	}
	if updates, ok := updatesFor(testCtx(t), root, "stable", parts); !ok || len(updates) != 1 || requests.Load() != 1 {
		t.Fatalf("second status read again: requests %d", requests.Load())
	}
	// Another channel reads again.
	updatesFor(testCtx(t), root, "dev", parts)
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

// A source that never answers yields no result within the 5 s bound.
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
	localAppData := setInstallFixtureHome(t, home)
	copyTestCommand(t, installedLauncherFixturePath(home, localAppData), commandFixture{Sleep: true})
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	start := time.Now()
	if got := installedManagerVersionCtx(ctx); got != "none" || time.Since(start) > 3*time.Second {
		t.Fatalf("got %q after %v", got, time.Since(start))
	}
}

// `teamup update` and `teamup install` remove the cache, whether or not
// they succeed.
func TestUpdateAndInstallClearTheCache(t *testing.T) {
	var requests atomic.Int32
	var fail atomic.Bool
	fail.Store(true)
	t.Setenv("TEAMUP_RELEASE_API_BASE", releaseSource(t, &requests, &fail, "1.2.0"))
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

func TestInstallPreservesTheUpdateCacheWhenPluginSettingsFilesCollide(t *testing.T) {
	selected := webTestProject(t)
	root := selected.Root
	identity := buildinfo.Current()
	probe, err := json.Marshal(management.CurrentCore(plugins.PluginProtocolVersion))
	if err != nil {
		t.Fatal(err)
	}
	core := corePath(root)
	version, err := json.Marshal(identity)
	if err != nil {
		t.Fatal(err)
	}
	copyTestCommand(t, core, commandFixture{Default: string(probe), Cases: []commandFixtureCase{
		{Contains: "version --json", Output: string(version)},
	}})
	digest, err := toolchain.SHA256File(core)
	if err != nil {
		t.Fatal(err)
	}
	const installedID = "teamup.notes"
	if err := toolchain.Create(root, toolchain.Document{
		FormatVersion: toolchain.FormatVersion, Platform: toolchain.Platform,
		Core: toolchain.Core{Source: "dir", SourceRef: root, Version: identity.Version, Commit: identity.Commit, BuildTime: identity.BuildTime, ExecutableSHA256: digest},
		Plugins: map[string]toolchain.Plugin{installedID: {
			Source: "local", SourceRef: root, Version: "1.0.0", Revision: 1,
			Manifest:       ".teamup/programs/plugins/teamup.notes/1.0.0/" + digest + "/manifest.json",
			ManifestSHA256: digest, ExecutableSHA256: digest, BundleSHA256: digest,
		}},
		PluginRevisions: map[string]int64{installedID: 1},
	}); err != nil {
		t.Fatal(err)
	}
	bundle := t.TempDir()
	executable := toolchain.ProgramName("notes")
	if err := os.WriteFile(filepath.Join(bundle, executable), []byte("fixture"), 0o700); err != nil {
		t.Fatal(err)
	}
	manifest := fmt.Sprintf(`{"manifest_version":2,"plugin_id":"notes","component_kind":"client","display_name":"Notes","plugin_version":"1.0.0","protocol":{"min":2,"max":2},"entrypoint":{"executable":%q,"arguments":[]},"operations":[]}`, executable)
	if err := os.WriteFile(filepath.Join(bundle, "manifest.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundle, "THIRD_PARTY_NOTICES.txt"), []byte("no third-party dependencies"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeUpdateCache(root, updateCheckFile{CheckedAt: time.Now().UTC(), Channel: "stable", Newest: map[string]string{"core": "9.9.9"}})
	before, err := os.ReadFile(updateCheckPath(root))
	if err != nil {
		t.Fatal(err)
	}

	var collision *plugininstall.SettingsFileCollisionError
	err = runInstall([]string{bundle})
	if !errors.As(err, &collision) {
		t.Fatalf("install returned %v", err)
	}
	after, err := os.ReadFile(updateCheckPath(root))
	if err != nil || string(after) != string(before) {
		t.Fatalf("refused install changed the update cache: %s, %v", after, err)
	}
}

// A checked_at in the future is stale.
func TestUpdateNoticeCacheFromTheFutureIsStale(t *testing.T) {
	root := t.TempDir()
	writeUpdateCache(root, updateCheckFile{CheckedAt: time.Now().Add(time.Hour), Channel: "stable", Newest: map[string]string{"core": "9.9.9"}})
	if _, ok := readUpdateCache(root, "stable", time.Now()); ok {
		t.Fatal("a cache from the future was used")
	}
	writeUpdateCache(root, updateCheckFile{CheckedAt: time.Now(), Channel: "stable", Newest: map[string]string{"core": "9.9.9"}})
	data, _ := os.ReadFile(updateCheckPath(root))
	if err := os.WriteFile(updateCheckPath(root), append(data, []byte(`{"x":1}`)...), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := readUpdateCache(root, "stable", time.Now()); ok {
		t.Fatal("a cache with trailing data was used")
	}
}

// runStatus runs `teamup status ARGS` through run() with a stand-in core that
// executes fixture, a project in the working folder and the given update
// check, and returns what it wrote to stdout and stderr and its error.
func runStatus(t *testing.T, fixture commandFixture, updates func(string) ([]updateNotice, bool), args ...string) (stdout, stderr string, err error) {
	t.Helper()
	core := filepath.Join(t.TempDir(), programName("core"))
	copyTestCommand(t, core, fixture)
	selected, err := project.Init(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(selected.Root)
	oldCore, oldUpdates := statusCore, statusUpdates
	statusCore = func() (string, error) { return core, nil }
	statusUpdates = func(root, _ string) ([]updateNotice, bool) { return updates(root) }
	t.Cleanup(func() { statusCore, statusUpdates = oldCore, oldUpdates })
	outFile, _ := os.CreateTemp(t.TempDir(), "out")
	errFile, _ := os.CreateTemp(t.TempDir(), "err")
	realOut, realErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = outFile, errFile
	err = run(append([]string{"status"}, args...))
	os.Stdout, os.Stderr = realOut, realErr
	if closeErr := outFile.Close(); err == nil && closeErr != nil {
		err = closeErr
	}
	if closeErr := errFile.Close(); err == nil && closeErr != nil {
		err = closeErr
	}
	o, _ := os.ReadFile(outFile.Name())
	e, _ := os.ReadFile(errFile.Name())
	return string(o), string(e), err
}

// The command's own output, with the line after the core's block
// and the field spliced into --json; a core failure keeps its status; an
// unreachable source changes nothing.
func TestStatusCommandWiring(t *testing.T) {
	found := func(string) ([]updateNotice, bool) {
		return []updateNotice{{"teamup", "1.0.0", "1.1.0"}}, true
	}
	out, errOut, err := runStatus(t, commandFixture{Default: "Room: x\n"}, found)
	if err != nil || errOut != "" || out != "Room: x\nUpdate available: teamup 1.0.0 → 1.1.0. Run: teamup update\n" {
		t.Fatalf("plain: %q %q %v", out, errOut, err)
	}
	out, _, err = runStatus(t, commandFixture{Default: "{\"state\":\"running\"}\n"}, found, "--json")
	var decoded struct {
		State   string         `json:"state"`
		Updates []updateNotice `json:"updates"`
	}
	if err != nil || json.Unmarshal([]byte(out), &decoded) != nil || decoded.State != "running" || len(decoded.Updates) != 1 {
		t.Fatalf("json: %q %v", out, err)
	}
	// The status block is complete before the release read starts.
	var seenBefore string
	probe := func(string) ([]updateNotice, bool) {
		data, _ := os.ReadFile(filepath.Join(os.Getenv("STATUS_OUT")))
		seenBefore = string(data)
		return nil, false
	}
	outFile := filepath.Join(t.TempDir(), "block")
	t.Setenv("STATUS_OUT", outFile)
	_, _, _ = runStatus(t, commandFixture{Default: "Room: x\n", WriteStatus: true}, probe)
	if seenBefore != "Room: x\n" {
		t.Fatalf("the read started before the block was written: %q", seenBefore)
	}
	// The core's exit status stays; nothing is added.
	out, _, err = runStatus(t, commandFixture{Default: "Room: x\n", Exit: 3}, found)
	var exit childExit
	if !errors.As(err, &exit) || int(exit) != 3 || out != "Room: x\n" {
		t.Fatalf("exit: %q %v", out, err)
	}
	// An unreachable source: stdout as the core wrote it, no stderr, no error.
	var requests atomic.Int32
	var fail atomic.Bool
	fail.Store(true)
	t.Setenv("TEAMUP_RELEASE_API_BASE", releaseSource(t, &requests, &fail, "1.2.0"))
	unreachable := func(root string) ([]updateNotice, bool) {
		return updatesFor(testCtx(t), root, "stable", noticeParts())
	}
	for _, args := range [][]string{nil, {"--json"}} {
		fixture := commandFixture{Default: "Room: x\n"}
		want := "Room: x\n"
		if args != nil {
			fixture.Default, want = "{\"state\":\"running\"}\n", "{\"state\":\"running\"}\n"
		}
		out, errOut, err = runStatus(t, fixture, unreachable, args...)
		if err != nil || errOut != "" || out != want {
			t.Fatalf("unreachable %v: %q %q %v", args, out, errOut, err)
		}
	}
}

func TestStatusUsesTheVerifiedRunningVersionWithPinnedFallback(t *testing.T) {
	original := buildinfo.Version
	buildinfo.Version = "1.2.0"
	t.Cleanup(func() { buildinfo.Version = original })
	selected := webTestProject(t)
	if err := toolchain.Create(selected.Root, toolchain.Document{
		FormatVersion: toolchain.FormatVersion, Platform: toolchain.Platform,
		Core: toolchain.Core{Source: "local", SourceRef: selected.Root, Version: buildinfo.Version,
			Commit: "abc", BuildTime: "now", ExecutableSHA256: strings.Repeat("a", 64)},
	}); err != nil {
		t.Fatal(err)
	}
	legacy := []byte(`{"state":"running"}`)
	if got := projectReleaseDifference(selected.Root, legacy, true); got != nil {
		t.Fatalf("legacy health with current pin produced a release difference: %+v", got)
	}
	running := []byte(`{"state":"running","running_version":"1.1.0"}`)
	got := projectReleaseDifference(selected.Root, running, true)
	if want := (releaseDifference{Installed: "1.1.0", Teamup: "1.2.0"}); got == nil || *got != want {
		t.Fatalf("release difference = %+v, want %+v", got, want)
	}
	rendered := withStatusField(running, "release", got)
	if !strings.Contains(string(rendered), `"release":{"installed":"1.1.0","teamup":"1.2.0"}`) {
		t.Fatalf("status output = %s", rendered)
	}
}

// The whole check, from `checkForUpdates`, answers within the 5 s
// bound when the installed teamup command hangs; that part is left out and
// the others still show.
func TestUpdateNoticeWholeCheckIsBounded(t *testing.T) {
	home := t.TempDir()
	localAppData := setInstallFixtureHome(t, home)
	copyTestCommand(t, installedLauncherFixturePath(home, localAppData), commandFixture{Sleep: true})
	selected, err := project.Init(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	digest := strings.Repeat("a", 64)
	doc := toolchain.Document{FormatVersion: toolchain.FormatVersion, Platform: toolchain.Platform, Core: toolchain.Core{Source: "local", SourceRef: t.TempDir(), Version: "1.0.0", Commit: "abc", BuildTime: "now", ExecutableSHA256: digest}}
	if err := toolchain.Create(selected.Root, doc); err != nil {
		t.Fatal(err)
	}
	// A fresh cache, so the only slow read is the installed command.
	writeUpdateCache(selected.Root, updateCheckFile{CheckedAt: time.Now().UTC(), Channel: "stable", Newest: map[string]string{"teamup": "1.2.0", "core": "1.2.0"}})
	start := time.Now()
	updates, ok := checkForUpdates(selected.Root, "stable")
	if took := time.Since(start); took > updateCheckTimeout+2*time.Second {
		t.Fatalf("the check took %v", took)
	}
	if !ok || len(updates) != 0 {
		t.Fatalf("updates %v ok=%v", updates, ok)
	}
}
