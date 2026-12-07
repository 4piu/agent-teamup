//go:build acceptance

package p2config

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// Each configuration case uses a fresh
// scratch room, a 10 s action deadline, and stops at the first wrong
// observable. Texts come from the contract; where a reason wording is not
// frozen the case asserts the `<file>: <key>: ` prefix and a non-empty reason.

var revisionPattern = regexp.MustCompile(`^[0-9a-f]{12}$`)

const (
	editedRefusal = "The configuration files were edited. Run teamup config reload first."
	staleRefusal  = "The configuration changed. Reload it and try again."
)

func settingsWith(pairs ...string) string {
	var b strings.Builder
	b.WriteString("{\n  \"format_version\": 2")
	for i := 0; i+1 < len(pairs); i += 2 {
		fmt.Fprintf(&b, ",\n  %q: %s", pairs[i], pairs[i+1])
	}
	b.WriteString("\n}\n")
	return b.String()
}

// commandPrefix may precede a problem line: the CLI wraps the start
// failure as `teamup: start server: <problem>`.
const commandPrefix = "teamup: start server: "

// problemLines returns the problem lines for one file, with the optional
// command prefix removed. A key problem is `<file>: <key>: <reason>`; a
// whole-file problem is `<file>: <reason>`. Every returned line has a
// non-empty text after `<file>: `; the reason's wording is never read.
func problemLines(out, file string) []string {
	var found []string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimPrefix(strings.TrimSpace(line), commandPrefix)
		if strings.HasPrefix(line, file+": ") && strings.TrimSpace(strings.TrimPrefix(line, file+": ")) != "" {
			found = append(found, line)
		}
	}
	return found
}

// hasKeyLine reports whether a problem line names the key with a non-empty reason.
func hasKeyLine(lines []string, file, key string) bool {
	for _, line := range lines {
		if rest := strings.TrimPrefix(line, file+": "+key+": "); rest != line && strings.TrimSpace(rest) != "" {
			return true
		}
	}
	return false
}

func (f *fixture) serverPID() int {
	f.t.Helper()
	var status struct {
		PID int `json:"pid"`
	}
	if err := json.Unmarshal([]byte(f.must("status", "--json")), &status); err != nil || status.PID <= 0 {
		f.t.Fatalf("status carries no pid: %v", err)
	}
	return status.PID
}

func (f *fixture) startWithWarnings() configDocument {
	f.t.Helper()
	f.up()
	if !f.serverUp() {
		f.t.Fatal("start returned success without a running room")
	}
	return f.doc(f.operator())
}

func (f *fixture) expectStartupWarning(doc configDocument, file, key, reason string) {
	f.t.Helper()
	prefix := file + ": "
	if key != "" {
		prefix += key + ": "
	}
	log, err := os.ReadFile(filepath.Join(f.project, ".teamup", "logs", "server.log"))
	if err != nil {
		f.t.Fatal(err)
	}
	logLines := strings.Split(string(log), "\n")
	for _, line := range doc.Problems {
		if actual, found := strings.CutPrefix(line, prefix); found && strings.TrimSpace(actual) != "" && (reason == "" || actual == reason) {
			if !slices.Contains(logLines, "teamup: warning: "+line) {
				f.t.Fatalf("server log is missing the startup warning %q:\n%s", line, log)
			}
			return
		}
	}
	f.t.Fatalf("configuration problems lack %q with reason %q: %v", prefix, reason, doc.Problems)
}

func expectDefaultIdleTimeout(t *testing.T, doc configDocument) {
	t.Helper()
	const defaultIdleTimeoutMS float64 = 600000
	entry := doc.entry(t, "idle_timeout_ms")
	if entry.Running != defaultIdleTimeoutMS || entry.Default != defaultIdleTimeoutMS {
		t.Fatalf("idle_timeout_ms running=%v and default=%v, want both %v", entry.Running, entry.Default, defaultIdleTimeoutMS)
	}
}

func expectNoSetting(t *testing.T, doc configDocument, key string) {
	t.Helper()
	for _, entry := range doc.Entries {
		if entry.Key == key {
			t.Fatalf("%s must have no running entry, got %v", key, entry.Running)
		}
	}
}

const removedUnusedSetting = "was removed; nothing used this setting; delete the key"

func TestInvalidConfigurationAtStartup(t *testing.T) {
	type defect struct {
		name, file, content, key, reason string
		refuses, unreadable              bool
	}
	defects := []defect{
		{name: "unparseable", file: "settings.json", content: "{ not json", refuses: true},
		{name: "unknown key", file: "settings.json", content: settingsWith("bogus_key", "1"), key: "bogus_key", reason: "unknown key"},
		{name: "duplicate key", file: "settings.json", content: "{\"format_version\":2,\"idle_timeout_ms\":20000,\"idle_timeout_ms\":30000}", key: "idle_timeout_ms", refuses: true},
		{name: "wrong type", file: "settings.json", content: settingsWith("idle_timeout_ms", `"soon"`), key: "idle_timeout_ms"},
		{name: "out of range", file: "settings.json", content: settingsWith("idle_timeout_ms", "5"), key: "idle_timeout_ms"},
		{name: "retired key", file: "settings.json", content: settingsWith("watch_inline_observation_ms", "1"), key: "watch_inline_observation_ms", reason: removedUnusedSetting},
		{name: "whitespace-only instruction", file: "instructions/room.md", content: "   \n\t\n"},
		{name: "bad template format", file: "templates.json", content: `{"dev":{"adapter":"nope"}}`, key: "/dev/adapter"},
		{name: "unreadable", file: "settings.json", content: settingsWith(), refuses: true, unreadable: true},
	}
	for _, d := range defects {
		t.Run(d.name, func(t *testing.T) {
			if d.unreadable {
				notRoot(t)
			}
			f := newFixture(t)
			f.resetConfig(settingsWith())
			if d.file == "templates.json" {
				f.installService(sessionManagerID)
			}
			f.writeConfig(d.file, d.content)
			if d.unreadable {
				if err := os.Chmod(f.configPath(d.file), 0); err != nil {
					t.Fatal(err)
				}
			}
			if !d.refuses {
				doc := f.startWithWarnings()
				f.expectStartupWarning(doc, d.file, d.key, d.reason)
				switch d.key {
				case "idle_timeout_ms":
					expectDefaultIdleTimeout(t, doc)
				case "bogus_key", "watch_inline_observation_ms":
					expectNoSetting(t, doc, d.key)
				case "/dev/adapter":
					var templates map[string]json.RawMessage
					if err := json.Unmarshal(doc.Templates, &templates); err != nil || len(templates) != 0 {
						t.Fatalf("invalid templates applied at startup: %s (%v)", doc.Templates, err)
					}
				}
				return
			}
			out, errOut, code := f.run("start")
			if code == 0 {
				t.Fatalf("start succeeded with a %s defect", d.name)
			}
			lines := problemLines(out+"\n"+errOut, d.file)
			if len(lines) == 0 {
				t.Fatalf("no `%s: <key>: <reason>` line for %s:\nstdout:\n%s\nstderr:\n%s", d.file, d.name, out, errOut)
			}
			if d.key != "" && !hasKeyLine(lines, d.file, d.key) {
				t.Fatalf("no `%s: %s: <reason>` line: %v", d.file, d.key, lines)
			}
			if f.serverUp() {
				t.Fatal("a server remained after a refused start")
			}
		})
	}
	t.Run("two bad files report both", func(t *testing.T) {
		f := newFixture(t)
		f.resetConfig(settingsWith())
		f.installService(sessionManagerID)
		f.writeConfig("settings.json", settingsWith("bogus_key", "1"))
		f.writeConfig("templates.json", `{"dev":{"adapter":"nope"}}`)
		doc := f.startWithWarnings()
		f.expectStartupWarning(doc, "settings.json", "bogus_key", "unknown key")
		f.expectStartupWarning(doc, "templates.json", "/dev/adapter", "")
		expectNoSetting(t, doc, "bogus_key")
	})
}

func TestHandEditPlusReload(t *testing.T) {
	f := newFixture(t)
	f.resetConfig(settingsWith())
	f.up()
	handle := f.operator()
	l := f.openLedger(handle)
	base := l.configChanged()

	f.writeConfig("settings.json", settingsWith("normal_delay_ms", "1500", "excerpt_bytes", "300"))
	f.writeConfig("instructions/room.md", "Keep requests bounded.\n")
	out := f.must("config", "reload")
	if !regexp.MustCompile(`^Applied configuration [0-9a-f]{12}\.`).MatchString(out) {
		t.Fatalf("reload output must start `Applied configuration <12 hex>.`:\n%s", out)
	}
	for _, key := range []string{"normal_delay_ms", "excerpt_bytes"} {
		if !strings.Contains(out, key) {
			t.Fatalf("reload output omits changed key %s:\n%s", key, out)
		}
	}
	f.expectChanges(l, base, 1, noTurnWindow)
	shown := f.must("config", "show")
	if !strings.Contains(shown, "normal_delay_ms: 1500") || !strings.Contains(shown, "excerpt_bytes: 300") {
		t.Fatalf("show does not carry the applied values:\n%s", shown)
	}
}

func TestInvalidReloadChangesNothing(t *testing.T) {
	// the invalid value sits first, in the middle, and last among valid ones
	positions := map[string][]string{
		"first":  {"idle_timeout_ms", "5", "normal_delay_ms", "1500", "excerpt_bytes", "300"},
		"middle": {"normal_delay_ms", "1500", "idle_timeout_ms", "5", "excerpt_bytes", "300"},
		"last":   {"normal_delay_ms", "1500", "excerpt_bytes", "300", "idle_timeout_ms", "5"},
	}
	for name, pairs := range positions {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.resetConfig(settingsWith())
			f.up()
			before := f.doc(f.operator())
			bad := settingsWith(pairs...)
			f.writeConfig("settings.json", bad)
			written := f.snapshot()
			out := f.refused("config", "reload")
			if !strings.Contains(out, "Nothing applied.") {
				t.Fatalf("reload must print `Nothing applied.`:\n%s", out)
			}
			if len(problemLines(out, "settings.json")) == 0 || !strings.Contains(out, "settings.json: idle_timeout_ms: ") {
				t.Fatalf("reload must list the problem line:\n%s", out)
			}
			after := f.doc(f.operator())
			for _, key := range []string{"normal_delay_ms", "excerpt_bytes", "idle_timeout_ms"} {
				if fmt.Sprint(after.entry(t, key).Running) != fmt.Sprint(before.entry(t, key).Running) {
					t.Fatalf("running %s changed from %v to %v", key, before.entry(t, key).Running, after.entry(t, key).Running)
				}
			}
			if !sameSnapshot(written, f.snapshot()) {
				t.Fatal("files are not byte-identical to what the user wrote")
			}
			f.must("stop")
			started := f.startWithWarnings()
			f.expectStartupWarning(started, "settings.json", "idle_timeout_ms", "")
			expectDefaultIdleTimeout(t, started)
			for key, want := range map[string]string{"normal_delay_ms": "1500", "excerpt_bytes": "300"} {
				if running := fmt.Sprint(started.entry(t, key).Running); running != want {
					t.Fatalf("running %s after restart is %s, want %s", key, running, want)
				}
			}
		})
	}
}

func TestReloadWithNoChange(t *testing.T) {
	f := newFixture(t)
	f.resetConfig(settingsWith())
	f.up()
	l := f.openLedger(f.operator())
	base := l.configChanged()
	f.writeConfig("settings.json", settingsWith("normal_delay_ms", "1500"))
	first := f.must("config", "reload")
	if !strings.HasPrefix(first, "Applied configuration ") {
		t.Fatalf("first reload:\n%s", first)
	}
	f.expectChanges(l, base, 1, 0)
	second := f.must("config", "reload")
	if !regexp.MustCompile(`^No changes\. Configuration [0-9a-f]{12}\.`).MatchString(second) {
		t.Fatalf("second reload must print `No changes. Configuration <revision>.`:\n%s", second)
	}
	f.expectChanges(l, base, 1, 5*time.Second)
}

func TestWritePersistsAndDispatches(t *testing.T) {
	f := newFixture(t)
	f.resetConfig(settingsWith())
	f.up()
	handle := f.operator()
	l := f.openLedger(handle)
	base := l.configChanged()
	doc := f.doc(handle)

	r := f.put(handle, "settings", doc.Revision, map[string]any{"excerpt_bytes": 300, "normal_delay_ms": 1000})
	if r.Status != http.StatusOK {
		t.Fatalf("valid multi-key write: %d %s", r.Status, r.Body)
	}
	var written struct {
		Revision string `json:"revision"`
	}
	r.decode(t, &written)
	if !revisionPattern.MatchString(written.Revision) || written.Revision == doc.Revision {
		t.Fatalf("write must return a new 12-hex revision, got %q after %q", written.Revision, doc.Revision)
	}
	if got := f.mode("settings.json"); got != 0o600 {
		t.Fatalf("settings.json mode %v, want 0600", got)
	}
	file := f.readConfig("settings.json")
	if !strings.Contains(file, "excerpt_bytes") || !strings.Contains(file, "normal_delay_ms") {
		t.Fatalf("written file lacks the values:\n%s", file)
	}
	f.expectChanges(l, base, 1, noTurnWindow)

	f.restart()
	handle = f.operator()
	after := f.doc(handle)
	if fmt.Sprint(after.entry(t, "excerpt_bytes").Running) != "300" || after.Revision != written.Revision {
		t.Fatalf("write did not survive restart: revision %s want %s, excerpt_bytes %v", after.Revision, written.Revision, after.entry(t, "excerpt_bytes").Running)
	}

	// an invalid write applies nothing
	before := f.snapshot()
	for name, values := range map[string]map[string]any{
		"unknown key":  {"bogus_key": 1},
		"wrong type":   {"excerpt_bytes": "big"},
		"out of range": {"excerpt_bytes": 1},
		"one bad key":  {"normal_delay_ms": 2000, "excerpt_bytes": 1},
	} {
		bad := f.put(handle, "settings", after.Revision, values)
		if bad.Status < 400 || bad.Status >= 500 {
			t.Fatalf("%s: status %d %s", name, bad.Status, bad.Body)
		}
		if !sameSnapshot(before, f.snapshot()) {
			t.Fatalf("%s changed the files", name)
		}
	}

	// a read-only folder refuses visibly, with the file and running value unchanged
	t.Run("read-only folder", func(t *testing.T) {
		notRoot(t)
		f := *f
		f.t = t
		// Resolve the live endpoint while status can still validate the directory mode.
		socket := f.socket()
		if socket == "" {
			t.Fatal("room is down before making its configuration directory read-only")
		}
		if err := os.Chmod(f.configDir(), 0o500); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(f.configDir(), 0o700)
		bad := f.doAtSocket(socket, http.MethodPut, "/v1/config/settings", handle, map[string]any{
			"expected_revision": after.Revision,
			"values":            map[string]any{"normal_delay_ms": 3000},
		})
		if err := os.Chmod(f.configDir(), 0o700); err != nil {
			t.Fatal(err)
		}
		if bad.Status < 400 {
			t.Fatalf("write into a read-only folder: %d %s", bad.Status, bad.Body)
		}
		if !sameSnapshot(before, f.snapshot()) {
			t.Fatal("a refused write changed the files")
		}
		if fmt.Sprint(f.doc(handle).entry(t, "normal_delay_ms").Running) != "1000" {
			t.Fatal("running value changed after a refused write")
		}
	})
}

func TestUnreloadedEditIsNeverOverwritten(t *testing.T) {
	kinds := map[string]func(f *fixture){
		"same key":     func(f *fixture) { f.writeConfig("settings.json", settingsWith("excerpt_bytes", "400")) },
		"other key":    func(f *fixture) { f.writeConfig("settings.json", settingsWith("normal_delay_ms", "1700")) },
		"new file":     func(f *fixture) { f.writeConfig("templates.json", "{}\n") },
		"deleted file": func(f *fixture) { _ = os.Remove(f.configPath("settings.json")) },
	}
	for name, edit := range kinds {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.resetConfig(settingsWith("excerpt_bytes", "200"))
			f.up()
			handle := f.operator()
			doc := f.doc(handle)
			edit(f)
			hand := f.snapshot()
			r := f.put(handle, "settings", doc.Revision, map[string]any{"excerpt_bytes": 500})
			if r.Status != http.StatusConflict || !strings.Contains(r.text(), editedRefusal) {
				t.Fatalf("write after an unreloaded edit: %d %s", r.Status, r.Body)
			}
			if !sameSnapshot(hand, f.snapshot()) {
				t.Fatal("the hand edit was not left intact")
			}
			f.must("config", "reload")
			doc = f.doc(handle)
			ok := f.put(handle, "settings", doc.Revision, map[string]any{"excerpt_bytes": 500})
			if ok.Status != http.StatusOK {
				t.Fatalf("write after reload: %d %s", ok.Status, ok.Body)
			}
			if !strings.Contains(f.readConfig("settings.json"), "500") {
				t.Fatal("the write was not kept")
			}
			switch name {
			case "other key":
				if !strings.Contains(f.readConfig("settings.json"), "1700") {
					t.Fatal("the hand edit was lost by the write")
				}
			case "new file":
				if !f.configExists("templates.json") {
					t.Fatal("the new file was lost by the write")
				}
			case "deleted file":
				if fmt.Sprint(f.doc(handle).entry(t, "excerpt_bytes").Running) != "500" {
					t.Fatal("running value does not carry the write after the deleted-file reload")
				}
			}
		})
	}
}

func TestStaleWriters(t *testing.T) {
	f := newFixture(t)
	f.resetConfig(settingsWith())
	f.up()
	handle := f.operator()
	r0 := f.doc(handle).Revision

	first := f.put(handle, "settings", r0, map[string]any{"excerpt_bytes": 300})
	second := f.put(handle, "settings", r0, map[string]any{"excerpt_bytes": 400})
	if first.Status != http.StatusOK {
		t.Fatalf("first writer: %d %s", first.Status, first.Body)
	}
	if second.Status != http.StatusConflict || !strings.Contains(second.text(), staleRefusal) {
		t.Fatalf("second writer must get the stale text: %d %s", second.Status, second.Body)
	}
	var w struct {
		Revision string `json:"revision"`
	}
	first.decode(t, &w)
	if retry := f.put(handle, "settings", f.doc(handle).Revision, map[string]any{"excerpt_bytes": 400}); retry.Status != http.StatusOK {
		t.Fatalf("retry after GET: %d %s", retry.Status, retry.Body)
	}

	// a revision from before a restart: still valid when content is identical,
	// stale once the content differs.
	f.restart()
	handle = f.operator()
	current := f.doc(handle).Revision
	f.restart()
	handle = f.operator()
	if f.doc(handle).Revision != current {
		t.Fatalf("revision changed across restart with identical content")
	}
	if ok := f.put(handle, "settings", current, map[string]any{"excerpt_bytes": 450}); ok.Status != http.StatusOK {
		t.Fatalf("pre-restart revision with identical content: %d %s", ok.Status, ok.Body)
	}
	f.writeConfig("settings.json", settingsWith("excerpt_bytes", "460"))
	f.must("config", "reload")
	f.restart()
	handle = f.operator()
	if stale := f.put(handle, "settings", current, map[string]any{"excerpt_bytes": 470}); stale.Status != http.StatusConflict || !strings.Contains(stale.text(), staleRefusal) {
		t.Fatalf("pre-restart revision with changed content: %d %s", stale.Status, stale.Body)
	}
}

func TestStartOnlyKeys(t *testing.T) {
	f := newFixture(t)
	f.resetConfig(settingsWith())
	f.up()
	handle := f.operator()
	doc := f.doc(handle)
	running := fmt.Sprint(doc.entry(t, "idle_timeout_ms").Running)

	r := f.put(handle, "settings", doc.Revision, map[string]any{"idle_timeout_ms": 1200000})
	if r.Status != http.StatusOK {
		t.Fatalf("write: %d %s", r.Status, r.Body)
	}
	shown := f.must("config", "show")
	want := "idle_timeout_ms: saved 1200000, running " + running + " (applies at next start)"
	if !strings.Contains(shown, want) {
		t.Fatalf("show must carry %q:\n%s", want, shown)
	}
	if e := f.doc(handle).entry(t, "idle_timeout_ms"); fmt.Sprint(e.Running) != running || !e.AppliesAtNextStart || !e.StartOnly {
		t.Fatalf("route entry after a write: %+v", e)
	}

	// hand edit plus reload: the second pre-restart write keeps the latest saved
	f.writeConfig("settings.json", settingsWith("idle_timeout_ms", "1300000"))
	out := f.must("config", "reload")
	if !strings.Contains(out, "idle_timeout_ms") || !strings.Contains(out, "(applies at next start)") {
		t.Fatalf("reload line must carry the start-only label:\n%s", out)
	}
	shown = f.must("config", "show")
	if !strings.Contains(shown, "saved 1300000, running "+running+" (applies at next start)") {
		t.Fatalf("latest saved value must win with the old running value:\n%s", shown)
	}
	// live keys never carry the label
	f.put(handle, "settings", f.doc(handle).Revision, map[string]any{"excerpt_bytes": 300})
	for _, line := range strings.Split(f.must("config", "show"), "\n") {
		if strings.HasPrefix(line, "excerpt_bytes:") && strings.Contains(line, "(applies at next start)") {
			t.Fatalf("a live key carries the start-only label: %s", line)
		}
	}
	f.restart()
	after := f.must("config", "show")
	for _, line := range strings.Split(after, "\n") {
		if strings.HasPrefix(line, "idle_timeout_ms:") && (strings.Contains(line, "(applies at next start)") || !strings.Contains(line, "1300000")) {
			t.Fatalf("after restart saved and running must be equal: %s", line)
		}
	}
}

func TestLiveKeys(t *testing.T) {
	f := newFixture(t)
	f.resetConfig(settingsWith("max_message_bytes", "1024"))
	f.up()
	handle := f.operator()
	l := f.openLedger(handle)
	base := l.configChanged()

	var members struct {
		Members []struct {
			ID string `json:"id"`
		} `json:"members"`
	}
	f.do(http.MethodGet, "/v1/members", handle, nil).decode(t, &members)
	var channels struct {
		Channels []struct{ ID, Name string } `json:"channels"`
	}
	f.do(http.MethodGet, "/v1/channels", handle, nil).decode(t, &channels)
	if len(members.Members) == 0 || len(channels.Channels) == 0 {
		t.Fatal("fixture room lacks a member or channel to send to")
	}
	long := strings.Repeat("x", 1500)
	send := func() (string, int) { return f.sendCLI(channels.Channels[0].ID, members.Members[0].ID, long) }
	// the refusal must be the size refusal, naming the setting; a 403 or any
	// other failure is not a refusal for this oracle
	if out, code := send(); code == 0 || !strings.Contains(out, "max_message_bytes") {
		t.Fatalf("a send over max_message_bytes 1024 must be refused naming max_message_bytes (exit %d):\n%s", code, out)
	}
	doc := f.doc(handle)
	if r := f.put(handle, "settings", doc.Revision, map[string]any{"max_message_bytes": 4096, "excerpt_bytes": 300}); r.Status != http.StatusOK {
		t.Fatalf("write: %d %s", r.Status, r.Body)
	}
	if out, code := send(); code != 0 {
		t.Fatalf("the next send must use the new max_message_bytes without restart (exit %d):\n%s", code, out)
	}
	after := f.doc(handle)
	if fmt.Sprint(after.entry(t, "excerpt_bytes").Running) != "300" {
		t.Fatal("excerpt_bytes is not live")
	}
	f.expectChanges(l, base, 1, noTurnWindow)
}

func TestInstructionsAsFiles(t *testing.T) {
	f := newFixture(t)
	f.resetConfig(settingsWith())
	f.up()
	handle := f.operator()
	type instr struct {
		Text     string `json:"text"`
		Revision int    `json:"revision"`
	}
	room := func() instr {
		var i instr
		f.do(http.MethodGet, "/v1/room/instructions", handle, nil).decode(t, &i)
		return i
	}
	start := room()
	f.writeConfig("instructions/room.md", "First line.\nÜñî 日本語\n")
	f.must("config", "reload")
	edited := room()
	if edited.Revision != start.Revision+1 || edited.Text != "First line.\nÜñî 日本語\n" {
		t.Fatalf("hand edit: revision %d->%d text %q", start.Revision, edited.Revision, edited.Text)
	}
	stale := f.do(http.MethodPut, "/v1/room/instructions", handle, map[string]any{"expected_revision": start.Revision, "text": "x"})
	if stale.Status != http.StatusConflict {
		t.Fatalf("stale instruction write: %d %s", stale.Status, stale.Body)
	}
	body := "Zeile eins\n多行 text — ünïcode ✓\n\nlast line with trailing newline\n"
	if r := f.do(http.MethodPut, "/v1/room/instructions", handle, map[string]any{"expected_revision": edited.Revision, "text": body}); r.Status != http.StatusOK {
		t.Fatalf("current-revision write: %d %s", r.Status, r.Body)
	}
	if got := f.readConfig("instructions/room.md"); got != body {
		t.Fatalf("round trip is not byte-identical: %q", got)
	}
	now := room()
	if r := f.do(http.MethodPut, "/v1/room/instructions", handle, map[string]any{"expected_revision": now.Revision, "text": ""}); r.Status != http.StatusOK {
		t.Fatalf("empty write: %d %s", r.Status, r.Body)
	}
	if f.configExists("instructions/room.md") {
		t.Fatal("an empty write must delete the file")
	}

	// channel instructions: the file follows the channel and goes with it
	create := f.do(http.MethodPost, "/v1/channels", handle, map[string]any{"name": "c11"})
	var channel struct {
		Channel struct {
			ID       string `json:"id"`
			Revision int    `json:"revision"`
		} `json:"channel"`
		ID       string `json:"id"`
		Revision int    `json:"revision"`
	}
	create.decode(t, &channel)
	id, rev := channel.Channel.ID, channel.Channel.Revision
	if id == "" {
		id, rev = channel.ID, channel.Revision
	}
	if id == "" {
		t.Fatalf("channel create: %d %s", create.Status, create.Body)
	}
	if r := f.do(http.MethodPut, "/v1/channels/"+id+"/instructions", handle, map[string]any{"expected_revision": 0, "text": "channel body\n"}); r.Status != http.StatusOK {
		t.Fatalf("channel instruction write: %d %s", r.Status, r.Body)
	}
	rel := "instructions/channels/" + id + ".md"
	if f.readConfig(rel) != "channel body\n" {
		t.Fatal("channel instruction file is not byte-identical")
	}
	if r := f.do(http.MethodPost, "/v1/channels/"+id+":delete", handle, map[string]any{"expected_revision": rev}); r.Status >= 300 {
		t.Fatalf("channel delete: %d %s", r.Status, r.Body)
	}
	if f.configExists(rel) {
		t.Fatal("deleting a channel must remove its instruction file")
	}
}

func TestRemovedSettingsAndRoutes(t *testing.T) {
	removed := []string{"watch_inline_observation_ms", "watch_decision_deadline_ms", "jobs_running_per_owner", "jobs_running_per_room",
		"notice_budget_per_owner", "job_retention_hours", "recovery_backoff_min_ms", "recovery_backoff_max_ms", "operation_queue_capacity"}
	for _, key := range removed {
		t.Run(key, func(t *testing.T) {
			f := newFixture(t)
			f.resetConfig(settingsWith(key, "1"))
			doc := f.startWithWarnings()
			f.expectStartupWarning(doc, "settings.json", key, removedUnusedSetting)
			expectNoSetting(t, doc, key)
		})
	}
	t.Run("routes", func(t *testing.T) {
		f := newFixture(t)
		f.resetConfig(settingsWith())
		f.up()
		handle := f.operator()
		for _, route := range []struct{ method, path string }{
			{http.MethodGet, "/v1/project/settings"}, {http.MethodGet, "/v1/project/limits"},
			{http.MethodGet, "/v1/project/agents-after-server-restart"}, {http.MethodPut, "/v1/project/agents-after-server-restart"},
			{http.MethodGet, "/v1/room/settings"}, {http.MethodPatch, "/v1/room/settings"},
		} {
			if r := f.do(route.method, route.path, handle, map[string]any{}); r.Status != http.StatusNotFound {
				t.Errorf("%s %s: %d, want 404 (%s)", route.method, route.path, r.Status, r.Body)
			}
		}
	})
}

func TestTemplatesFormatAndRoomSection(t *testing.T) {
	// This case checks the format at reload, and the
	// room's template section. The Create half and the host's addressed copy
	// are exercised by the worker-host tests.
	f := newFixture(t)
	f.resetConfig(settingsWith())
	f.installService(sessionManagerID)
	f.up()
	handle := f.operator()
	l := f.openLedger(handle)
	base := l.configChanged()

	good := `{"dev":{"adapter":"codex-app-server","supported_version":"1","authentication_method":"chatgpt","model":"model-a","reasoning_effort":null,"sandbox":"workspace-write","approval_policy":"never","base_instructions":"Work.","allow_external_clients":false}}`
	f.writeConfig("templates.json", good)
	if out := f.must("config", "reload"); !strings.HasPrefix(out, "Applied configuration ") {
		t.Fatalf("valid template reload:\n%s", out)
	}
	f.expectChanges(l, base, 1, 0)
	if !strings.Contains(string(f.doc(handle).Templates), "model-a") {
		t.Fatal("the room's templates section lacks the new template")
	}

	bad := strings.Replace(good, `"codex-app-server"`, `"nope"`, 1)
	f.writeConfig("templates.json", bad)
	written := f.snapshot()
	out := f.refused("config", "reload")
	if !strings.Contains(out, "Nothing applied.") || !hasKeyLine(problemLines(out, "templates.json"), "templates.json", "/dev/adapter") {
		t.Fatalf("format-invalid template must be refused with its line:\n%s", out)
	}
	if !sameSnapshot(written, f.snapshot()) {
		t.Fatal("a refused reload changed the files")
	}
	if !strings.Contains(string(f.doc(handle).Templates), "model-a") || strings.Contains(string(f.doc(handle).Templates), "nope") {
		t.Fatal("the running templates changed after a refused reload")
	}
	f.expectChanges(l, base, 1, 5*time.Second)
}

func TestDisplayNameAndAvatar(t *testing.T) {
	f := newFixture(t)
	f.resetConfig(settingsWith())
	f.up()
	handle := f.operator()
	doc := f.doc(handle)
	if r := f.put(handle, "settings", doc.Revision, map[string]any{"display_name": "Teamup redesign"}); r.Status != http.StatusOK {
		t.Fatalf("display_name write: %d %s", r.Status, r.Body)
	}
	if got := f.doc(handle).entry(t, "display_name").Running; fmt.Sprint(got) != "Teamup redesign" {
		t.Fatalf("display_name running %v", got)
	}
	for name, value := range map[string]string{"control character": "a\u0007b", "too long": strings.Repeat("n", 129), "blank": "   "} {
		if r := f.put(handle, "settings", f.doc(handle).Revision, map[string]any{"display_name": value}); r.Status < 400 || r.Status >= 500 {
			t.Fatalf("display_name %s must be refused: %d %s", name, r.Status, r.Body)
		}
	}
	var members struct {
		Members []struct {
			ID         string  `json:"id"`
			Revision   int     `json:"revision"`
			AvatarSeed *string `json:"avatar_seed"`
		} `json:"members"`
	}
	f.do(http.MethodGet, "/v1/members", handle, nil).decode(t, &members)
	if len(members.Members) == 0 {
		t.Fatal("no member to edit")
	}
	m := members.Members[0]
	if r := f.do(http.MethodPatch, "/v1/members/"+m.ID, handle, map[string]any{"expected_revision": m.Revision, "avatar_seed": "seed_1-A"}); r.Status != http.StatusOK {
		t.Fatalf("avatar_seed write: %d %s", r.Status, r.Body)
	}
	var shown struct {
		Member struct {
			AvatarSeed *string `json:"avatar_seed"`
			Revision   int     `json:"revision"`
		} `json:"member"`
		AvatarSeed *string `json:"avatar_seed"`
		Revision   int     `json:"revision"`
	}
	f.do(http.MethodGet, "/v1/members/"+m.ID, handle, nil).decode(t, &shown)
	seed, rev := shown.AvatarSeed, shown.Revision
	if shown.Member.AvatarSeed != nil || shown.Member.Revision != 0 {
		seed, rev = shown.Member.AvatarSeed, shown.Member.Revision
	}
	if seed == nil || *seed != "seed_1-A" {
		t.Fatalf("member route avatar_seed %v", seed)
	}
	for name, value := range map[string]string{"space": "bad seed", "symbol": "bad!", "too long": strings.Repeat("a", 65)} {
		if r := f.do(http.MethodPatch, "/v1/members/"+m.ID, handle, map[string]any{"expected_revision": rev, "avatar_seed": value}); r.Status < 400 || r.Status >= 500 {
			t.Fatalf("avatar_seed %s must be refused: %d %s", name, r.Status, r.Body)
		}
	}
	_ = filepath.Walk(filepath.Join(f.project, ".teamup"), func(path string, info os.FileInfo, err error) error {
		// .teamup/project.json is the room's own identity file and stays
		if err == nil && !info.IsDir() && path != filepath.Join(f.project, ".teamup", "project.json") && (info.Name() == "project.json" || info.Name() == "avatars.json") {
			t.Errorf("Web UI file still exists: %s", path)
		}
		return nil
	})
}

func TestCommandLineWithRoomStopped(t *testing.T) {
	f := newFixture(t)
	f.resetConfig(settingsWith("normal_delay_ms", "1100"))
	if f.serverUp() {
		t.Fatal("room is running")
	}
	if out := f.must("config", "path"); !strings.Contains(out, ".teamup") {
		t.Fatalf("config path:\n%s", out)
	}
	shown := f.must("config", "show")
	if !strings.HasPrefix(shown, "The room isn't running. Showing saved values.") || !strings.Contains(shown, "normal_delay_ms") || !strings.Contains(shown, "—") {
		t.Fatalf("stopped configuration output:\n%s", shown)
	}
	f.refused("config", "set", "no_such_key", "1")
	f.refused("config", "set", "excerpt_bytes", "1")
	if !strings.Contains(f.readConfig("settings.json"), "1100") {
		t.Fatal("a refused set changed the file")
	}
	f.must("config", "set", "excerpt_bytes", "300")
	if f.serverUp() {
		t.Fatal("a stopped `config set` started the room")
	}
	if !strings.Contains(f.readConfig("settings.json"), "300") || f.mode("settings.json") != 0o600 {
		t.Fatalf("stopped set must write settings.json atomically at 0600: %v", f.mode("settings.json"))
	}
	entries, _ := os.ReadDir(f.configDir())
	for _, e := range entries {
		if strings.Contains(e.Name(), "tmp") || strings.HasPrefix(e.Name(), ".") {
			t.Fatalf("temporary file left behind: %s", e.Name())
		}
	}
	if out := f.must("config", "reload"); !strings.Contains(out, "The room isn't running. Changes apply when it starts.") {
		t.Fatalf("stopped reload:\n%s", out)
	}
	if f.serverUp() {
		t.Fatal("a stopped reload started the room")
	}
}

// A plugin service gets exactly one copy addressed to it per
// applied change that touches its own plugins/<id>.json (or templates.json for
// the session manager), none for a settings-only change, none for a refused
// Or unchanged reload; and no frame that starts a model turn follows.
func TestServiceReceivesOnlyItsOwnAddressedCopy(t *testing.T) {
	f := newFixture(t)
	f.resetConfig(settingsWith())
	sf := f.installService("fixture.configuration")
	f.up()
	sf.enable()
	handle := f.operator()
	base := len(sf.configChanged())

	// settings-only change: the service hears nothing
	f.writeConfig("settings.json", settingsWith("normal_delay_ms", "1500"))
	f.must("config", "reload")
	sf.expectAddressed(base, 0, 5*time.Second)

	// its own file changes: exactly one addressed copy, and the section is new
	own := f.readConfig("plugins/fixture.configuration.json")
	var section map[string]any
	if err := json.Unmarshal([]byte(own), &section); err != nil {
		t.Fatal(err)
	}
	section["note"] = "second"
	changed, _ := json.Marshal(section)
	f.writeConfig("plugins/fixture.configuration.json", string(changed))
	out := f.must("config", "reload")
	if !strings.HasPrefix(out, "Applied configuration ") {
		t.Fatalf("reload:\n%s", out)
	}
	sf.expectAddressed(base, 1, 5*time.Second)
	f.waitFor(actionTimeout, func() bool { return strings.Contains(sf.section("plugin"), `"second"`) }, "the service's section to show the new value")

	// a refused reload and an unchanged reload send it nothing
	f.writeConfig("plugins/fixture.configuration.json", "{ not json")
	if out := f.refused("config", "reload"); !strings.Contains(out, "Nothing applied.") {
		t.Fatalf("refused reload:\n%s", out)
	}
	sf.expectAddressed(base, 1, 5*time.Second)
	f.writeConfig("plugins/fixture.configuration.json", string(changed))
	f.must("config", "reload")
	sf.expectAddressed(base, 1, noTurnWindow)
	_ = handle
}

// The host that receives the
// templates section is addressed once for a valid change and shows the new
// model; a format-invalid change is refused and the host keeps the old
// Templates. The worker-host tests cover Create.
func TestHostReceivesTemplateChanges(t *testing.T) {
	f := newFixture(t)
	f.resetConfig(settingsWith())
	template := func(model, adapter string) string {
		return `{"dev":{"adapter":"` + adapter + `","supported_version":"1","authentication_method":"chatgpt","model":"` + model +
			`","reasoning_effort":null,"sandbox":"workspace-write","approval_policy":"never","base_instructions":"Work.","allow_external_clients":false}}`
	}
	f.writeConfig("templates.json", template("model-a", "codex-app-server"))
	host := f.installService(sessionManagerID)
	f.up()
	host.enable()
	if !strings.Contains(host.section("templates"), "model-a") {
		t.Fatalf("host bootstrap section lacks the templates: %q", host.section("templates"))
	}
	base := len(host.configChanged())

	f.writeConfig("templates.json", template("model-b", "codex-app-server"))
	if out := f.must("config", "reload"); !strings.HasPrefix(out, "Applied configuration ") {
		t.Fatalf("valid template reload:\n%s", out)
	}
	host.expectAddressed(base, 1, 5*time.Second)
	f.waitFor(actionTimeout, func() bool { return strings.Contains(host.section("templates"), "model-b") }, "the host's section to show the new model")

	f.writeConfig("templates.json", template("model-c", "nope"))
	out := f.refused("config", "reload")
	if !strings.Contains(out, "Nothing applied.") || !hasKeyLine(problemLines(out, "templates.json"), "templates.json", "/dev/adapter") {
		t.Fatalf("format-invalid template must be refused:\n%s", out)
	}
	host.expectAddressed(base, 1, noTurnWindow)
	if section := host.section("templates"); !strings.Contains(section, "model-b") || strings.Contains(section, "model-c") {
		t.Fatalf("the host must keep the old templates, has %q", section)
	}
}

// refusalError judges a command the contract says is refused: exit 1,
// and the output must be the refusal itself, not an arbitrary failure. For
// `config reload` the output begins `Nothing applied.`; for `config set <key>`
// it names the key. nil means a proper refusal.
func refusalError(args []string, out, errOut string, code int) error {
	if code != 1 {
		return fmt.Errorf("%v: exit %d, want 1\nstdout:\n%s\nstderr:\n%s", args, code, out, errOut)
	}
	switch {
	case len(args) >= 2 && args[0] == "config" && args[1] == "reload":
		if !strings.HasPrefix(out, "Nothing applied.") {
			return fmt.Errorf("refused reload output must begin `Nothing applied.`:\n%s", out)
		}
	case len(args) >= 3 && args[0] == "config" && args[1] == "set":
		if !strings.Contains(out+errOut, args[2]) {
			return fmt.Errorf("refused set must name the key %q:\nstdout:\n%s\nstderr:\n%s", args[2], out, errOut)
		}
	}
	return nil
}

// refused runs a command expected to be refused and returns its output.
func (f *fixture) refused(args ...string) string {
	f.t.Helper()
	out, errOut, code := f.run(args...)
	if err := refusalError(args, out, errOut, code); err != nil {
		f.t.Fatal(err)
	}
	return out + errOut
}

// sendCLI sends as the operator through the CLI, as room-settings does; a raw
// operator API session may not send. It returns the combined output and exit.
func (f *fixture) sendCLI(channel, to, text string) (string, int) {
	f.t.Helper()
	out, errOut, code := f.run("send", "--channel", channel, "--to", to, "--text", text, "--priority", "normal", "--json")
	return out + errOut, code
}
