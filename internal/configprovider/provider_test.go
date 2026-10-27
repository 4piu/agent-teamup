package configprovider

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/settings"
)

func put(t *testing.T, root, name, text string) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func newRoot(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "config")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	return root
}

func lines(problems []Problem) []string {
	out := make([]string, len(problems))
	for i, p := range problems {
		out[i] = p.String()
	}
	return out
}

func open(t *testing.T, root string) *Provider {
	t.Helper()
	p, problems := Open(root, Options{})
	if len(problems) > 0 {
		t.Fatalf("open: %v", lines(problems))
	}
	return p
}

const minimal = `{"format_version": 2}`

func TestOpenCreatesMissingFolderAndKeepsItEmpty(t *testing.T) {
	root := filepath.Join(t.TempDir(), "config")
	p := open(t, root)
	info, err := os.Stat(root)
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("folder: %v %v", info, err)
	}
	if entries, _ := os.ReadDir(root); len(entries) != 0 {
		t.Fatalf("start materialized files: %v", entries)
	}
	if p.Current().Room.IdleTimeoutMS != settings.Defaults().IdleTimeoutMS {
		t.Fatal("defaults not applied")
	}
}

func TestLoaderRefusesEveryDefectAndReportsAllOfThem(t *testing.T) {
	cases := []struct{ name, file, text, want string }{
		{"unparseable", settingsFile, `{"format_version": 2`, "settings.json: "},
		{"unknown", settingsFile, `{"format_version":2,"nope":1}`, "settings.json: nope: unknown key"},
		{"duplicate", settingsFile, `{"format_version":2,"excerpt_bytes":100,"excerpt_bytes":200}`, "settings.json: excerpt_bytes: appears twice"},
		{"wrong type", settingsFile, `{"format_version":2,"excerpt_bytes":"x"}`, "settings.json: excerpt_bytes: must be an integer"},
		{"null", settingsFile, `{"format_version":2,"excerpt_bytes":null}`, "settings.json: excerpt_bytes: must be an integer"},
		{"range", settingsFile, `{"format_version":2,"excerpt_bytes":1}`, "settings.json: excerpt_bytes: must be between 64 and 16384"},
		{"retired", settingsFile, `{"format_version":2,"jobs_running_per_owner":5}`, "settings.json: jobs_running_per_owner: was removed;"},
		{"old retired", settingsFile, `{"format_version":2,"low_wake_after_ms":5}`, "settings.json: low_wake_after_ms: was removed;"},
		{"missing format", settingsFile, `{"excerpt_bytes":100}`, "settings.json: format_version: is required"},
		{"old format", settingsFile, `{"format_version":1}`, "settings.json: format_version: must be 2"},
		{"bad agents", settingsFile, `{"format_version":2,"agents_after_server_restart":"maybe"}`, "agents_after_server_restart: must be off, last_state or on"},
		{"display control", settingsFile, "{\"format_version\":2,\"display_name\":\"a\\u0007\"}", "display_name: must be 1 to 128"},
		{"whitespace instruction", roomInstrFile, "  \n", "instructions/room.md: has only whitespace"},
		{"templates not object", templatesFile, `[1]`, "templates.json: must be a JSON object"},
		{"plugin empty", "plugins/x.json", ``, "plugins/x.json: is not valid JSON"},
		{"trailing", settingsFile, `{"format_version":2} {}`, "has data after the closing brace"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := newRoot(t)
			put(t, root, tc.file, tc.text)
			p, problems := Open(root, Options{})
			if p != nil || len(problems) == 0 {
				t.Fatal("bad file accepted")
			}
			if got := strings.Join(lines(problems), "\n"); !strings.Contains(got, tc.want) {
				t.Fatalf("want %q in:\n%s", tc.want, got)
			}
		})
	}
	t.Run("two bad files report both", func(t *testing.T) {
		root := newRoot(t)
		put(t, root, settingsFile, `{"format_version":2,"nope":1}`)
		put(t, root, roomInstrFile, " ")
		_, problems := Open(root, Options{})
		if len(problems) != 2 {
			t.Fatalf("problems: %v", lines(problems))
		}
	})
	t.Run("two bad keys in one file report both", func(t *testing.T) {
		root := newRoot(t)
		put(t, root, settingsFile, `{"format_version":2,"a":1,"b":2}`)
		_, problems := Open(root, Options{})
		if len(problems) != 2 {
			t.Fatalf("problems: %v", lines(problems))
		}
	})
}

func TestLoaderFileChecks(t *testing.T) {
	root := newRoot(t)
	put(t, root, settingsFile, minimal)
	if err := os.Chmod(filepath.Join(root, settingsFile), 0o644); err != nil {
		t.Fatal(err)
	}
	if p, problems := Open(root, Options{}); p != nil || !strings.Contains(strings.Join(lines(problems), "\n"), "settings.json: must not be readable") {
		t.Fatalf("group-readable file: %v", lines(problems))
	}
	root = newRoot(t)
	target := filepath.Join(t.TempDir(), "real")
	os.WriteFile(target, []byte(minimal), 0o600)
	if err := os.Symlink(target, filepath.Join(root, settingsFile)); err != nil {
		t.Fatal(err)
	}
	if p, _ := Open(root, Options{}); p != nil {
		t.Fatal("symlink followed")
	}
	root = newRoot(t)
	put(t, root, settingsFile, `{"format_version":2,"display_name":"`+strings.Repeat("x", maxSettingsBytes)+`"}`)
	if p, _ := Open(root, Options{}); p != nil {
		t.Fatal("oversize file accepted")
	}
}

func TestRevisionIsContentDerivedAndStableAcrossRestart(t *testing.T) {
	root := newRoot(t)
	put(t, root, settingsFile, minimal)
	first := open(t, root).Current().Revision
	if len(first) != 12 {
		t.Fatalf("revision %q", first)
	}
	if again := open(t, root).Current().Revision; again != first {
		t.Fatalf("restart changed revision: %s %s", first, again)
	}
	put(t, root, roomInstrFile, "hello")
	if open(t, root).Current().Revision == first {
		t.Fatal("new file did not change revision")
	}
	// Name matters, not only content.
	a := Revision(map[string][]byte{"a": []byte("x")})
	b := Revision(map[string][]byte{"b": []byte("x")})
	if a == b {
		t.Fatal("revision ignores file names")
	}
}

func TestReloadAppliesAllNoChangeOrNothing(t *testing.T) {
	root := newRoot(t)
	put(t, root, settingsFile, minimal)
	var events []Change
	p, problems := Open(root, Options{OnChange: func(c Change, _, _ State) { events = append(events, c) }})
	if len(problems) > 0 {
		t.Fatal(lines(problems))
	}
	first := p.Current().Revision

	if r := p.Reload(); r.Applied || len(r.Problems) != 0 || r.Revision != first || len(events) != 0 {
		t.Fatalf("no-change reload: %+v events=%d", r, len(events))
	}

	put(t, root, settingsFile, `{"format_version":2,"excerpt_bytes":500,"idle_timeout_ms":20000}`)
	put(t, root, roomInstrFile, "be kind")
	r := p.Reload()
	if !r.Applied || r.Revision == first || len(events) != 1 {
		t.Fatalf("reload: %+v events=%d", r, len(events))
	}
	got := strings.Join(r.Change.Lines, "\n")
	for _, want := range []string{"settings.json: excerpt_bytes: 2048 -> 500", "settings.json: idle_timeout_ms: 600000 -> 20000 (applies at next start)", "instructions/room.md: added"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in:\n%s", want, got)
		}
	}
	if !reflect.DeepEqual(r.Change.Sections, []string{"instructions", "settings"}) {
		t.Fatalf("sections %v", r.Change.Sections)
	}
	if p.Current().Room.ExcerptBytes != 500 {
		t.Fatal("not applied")
	}
	if p.Running().Room.IdleTimeoutMS != 600000 || p.Running().Room.ExcerptBytes != 500 {
		t.Fatalf("running: %+v", p.Running().Room.Settings)
	}
	if r := p.Reload(); r.Applied || len(events) != 1 {
		t.Fatal("second reload should change nothing")
	}

	// One invalid value among valid ones: nothing applies, files untouched.
	for _, text := range []string{
		`{"format_version":2,"excerpt_bytes":1,"idle_timeout_ms":30000,"normal_delay_ms":5}`,
		`{"format_version":2,"excerpt_bytes":600,"idle_timeout_ms":1,"normal_delay_ms":5}`,
		`{"format_version":2,"excerpt_bytes":600,"idle_timeout_ms":30000,"normal_delay_ms":-5}`,
	} {
		put(t, root, settingsFile, text)
		before := p.Current().Revision
		r := p.Reload()
		if r.Applied || len(r.Problems) != 1 || p.Current().Revision != before || p.Current().Room.ExcerptBytes != 500 || len(events) != 1 {
			t.Fatalf("invalid reload applied: %+v", r)
		}
		onDisk, _ := os.ReadFile(filepath.Join(root, settingsFile))
		if string(onDisk) != text {
			t.Fatal("reload rewrote the user's file")
		}
	}
}

func raw(s string) json.RawMessage { return json.RawMessage(s) }

func TestWriteSectionDigestRevisionAndAtomicity(t *testing.T) {
	root := newRoot(t)
	put(t, root, settingsFile, minimal)
	var events []Change
	p, _ := Open(root, Options{OnChange: func(c Change, _, _ State) { events = append(events, c) }})
	rev := p.Current().Revision

	change, problems, err := p.WriteSection("settings", rev, map[string]json.RawMessage{"excerpt_bytes": raw("300"), "normal_delay_ms": raw("1000")})
	if err != nil || len(problems) != 0 || len(events) != 1 || change.Revision == rev {
		t.Fatalf("write: %v %v", err, problems)
	}
	info, _ := os.Stat(filepath.Join(root, settingsFile))
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", info.Mode().Perm())
	}
	if open(t, root).Current().Room.NormalDelayMS != 1000 {
		t.Fatal("write did not persist")
	}

	// Invalid multi-key write applies nothing.
	rev = p.Current().Revision
	before, _ := os.ReadFile(filepath.Join(root, settingsFile))
	_, problems, err = p.WriteSection("settings", rev, map[string]json.RawMessage{"excerpt_bytes": raw("400"), "max_amendments": raw("9999")})
	after, _ := os.ReadFile(filepath.Join(root, settingsFile))
	if err == nil || len(problems) == 0 || string(before) != string(after) || p.Current().Room.ExcerptBytes != 300 || len(events) != 1 {
		t.Fatalf("invalid write changed state: %v %v", err, problems)
	}
	if _, _, err := p.WriteSection("nope", rev, nil); err == nil {
		t.Fatal("unknown section accepted")
	}

	// Stale: second writer with the same old revision loses.
	if _, _, err := p.WriteSection("settings", rev, map[string]json.RawMessage{"excerpt_bytes": raw("350")}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := p.WriteSection("settings", rev, map[string]json.RawMessage{"excerpt_bytes": raw("360")}); !errors.Is(err, ErrStale) {
		t.Fatalf("stale writer: %v", err)
	}
}

func TestWriteRefusesEveryKindOfUnreloadedEdit(t *testing.T) {
	edits := map[string]func(t *testing.T, root string){
		"same key": func(t *testing.T, root string) {
			put(t, root, settingsFile, `{"format_version":2,"excerpt_bytes":777}`)
		},
		"other key": func(t *testing.T, root string) {
			put(t, root, settingsFile, `{"format_version":2,"normal_delay_ms":777}`)
		},
		"new file":  func(t *testing.T, root string) { put(t, root, "plugins/p.json", `{}`) },
		"new instr": func(t *testing.T, root string) { put(t, root, roomInstrFile, `hi`) },
		"deleted":   func(t *testing.T, root string) { os.Remove(filepath.Join(root, settingsFile)) },
	}
	for name, edit := range edits {
		t.Run(name, func(t *testing.T) {
			root := newRoot(t)
			put(t, root, settingsFile, minimal)
			put(t, root, templatesFile, `{}`)
			p := open(t, root)
			rev := p.Current().Revision
			edit(t, root)
			handEdited := snapshotDir(t, root)
			_, _, err := p.WriteSection("templates", rev, map[string]json.RawMessage{"k": raw(`{"adapter":"claude-stream-json"}`)})
			if !errors.Is(err, ErrEdited) || err.Error() != "The configuration files were edited. Run teamup config reload first." {
				t.Fatalf("err: %v", err)
			}
			if !reflect.DeepEqual(handEdited, snapshotDir(t, root)) {
				t.Fatal("hand edit was overwritten")
			}
			if _, err := p.WriteInstruction(roomInstrFile, "x"); !errors.Is(err, ErrEdited) {
				t.Fatalf("instruction write: %v", err)
			}
			// After a reload the write succeeds and keeps both changes.
			if r := p.Reload(); len(r.Problems) != 0 {
				t.Fatal(lines(r.Problems))
			}
			if _, _, err := p.WriteSection("templates", p.Current().Revision, map[string]json.RawMessage{"k": raw(`{"adapter":"claude-stream-json"}`)}); err != nil {
				t.Fatal(err)
			}
			for n, data := range handEdited {
				if n == templatesFile {
					continue
				}
				if got, _ := os.ReadFile(filepath.Join(root, n)); string(got) != data {
					t.Fatalf("%s lost after reload+write", n)
				}
			}
		})
	}
}

func snapshotDir(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			rel, _ := filepath.Rel(root, path)
			b, _ := os.ReadFile(path)
			out[filepath.ToSlash(rel)] = string(b)
		}
		return nil
	})
	return out
}

func TestCrashDuringWriteLeavesOldOrNewFile(t *testing.T) {
	for _, stage := range []string{"before-sync", "before-rename"} {
		root := newRoot(t)
		put(t, root, settingsFile, minimal)
		p := open(t, root)
		p.SetFailHook(func(s string) error {
			if s == stage {
				return errors.New("injected")
			}
			return nil
		})
		before := snapshotDir(t, root)
		_, _, err := p.WriteSection("settings", p.Current().Revision, map[string]json.RawMessage{"excerpt_bytes": raw("300")})
		if err == nil {
			t.Fatal("hook did not fail the write")
		}
		if !reflect.DeepEqual(before, snapshotDir(t, root)) {
			t.Fatalf("%s: folder changed or temp file leaked: %v", stage, snapshotDir(t, root))
		}
		if p.Current().Room.ExcerptBytes == 300 {
			t.Fatal("state moved on a failed write")
		}
		p.SetFailHook(nil)
		if _, _, err := p.WriteSection("settings", p.Current().Revision, map[string]json.RawMessage{"excerpt_bytes": raw("300")}); err != nil {
			t.Fatalf("retry after failure: %v", err)
		}
	}
}

func TestInstructionWriteClearsAndRoundTrips(t *testing.T) {
	root := newRoot(t)
	p := open(t, root)
	text := "line one\né世界 \U0001F600\nlast"
	if _, err := p.WriteInstruction(roomInstrFile, text); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(root, roomInstrFile)); string(got) != text {
		t.Fatal("round trip not byte identical")
	}
	if p.Current().Instructions[roomInstrFile] != text {
		t.Fatal("state lacks instruction")
	}
	if _, err := p.WriteInstruction(roomInstrFile, "   "); err == nil {
		t.Fatal("whitespace-only accepted")
	}
	if _, err := p.WriteInstruction(roomInstrFile, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, roomInstrFile)); !os.IsNotExist(err) {
		t.Fatal("empty write did not delete the file")
	}
	if _, err := p.WriteInstruction("instructions/channels/../x.md", "x"); err == nil {
		t.Fatal("path escape accepted")
	}
	if _, err := p.WriteInstruction("instructions/channels/chn_1.md", "c"); err != nil {
		t.Fatal(err)
	}
	if err := p.DeleteFile("instructions/channels/chn_1.md"); err != nil {
		t.Fatal(err)
	}
}

func TestStartOnlyKeysShowSavedAndRunning(t *testing.T) {
	root := newRoot(t)
	put(t, root, settingsFile, minimal)
	p := open(t, root)
	put(t, root, settingsFile, `{"format_version":2,"idle_timeout_ms":1200000,"excerpt_bytes":100}`)
	p.Reload()
	byKey := map[string]Entry{}
	for _, e := range p.Entries() {
		byKey[e.Key] = e
	}
	idle := byKey["idle_timeout_ms"]
	if idle.Saved != int64(1200000) || idle.Running != int64(600000) || !idle.Pending || !idle.StartOnly {
		t.Fatalf("idle: %+v", idle)
	}
	if e := byKey["excerpt_bytes"]; e.Pending || e.StartOnly || e.Running != int64(100) {
		t.Fatalf("live key: %+v", e)
	}
}

func TestEveryLoaderKeyIsInTheTableAndEveryTableKeyIsLoaded(t *testing.T) {
	inTable := map[string]bool{}
	for _, key := range Keys {
		if inTable[key.Name] {
			t.Fatalf("%s listed twice", key.Name)
		}
		inTable[key.Name] = true
		if key.Meaning == "" {
			t.Fatalf("%s has no meaning", key.Name)
		}
	}
	rt := reflect.TypeOf(settings.Settings{})
	for i := 0; i < rt.NumField(); i++ {
		name := strings.Split(rt.Field(i).Tag.Get("json"), ",")[0]
		if !inTable[name] {
			t.Fatalf("settings key %s not in the table", name)
		}
	}
	// Every table key is accepted by the loader (one valid value each).
	valid := map[string]string{"format_version": "2", "on_demand": "false", "agents_after_server_restart": `"on"`,
		"allow_dismissed_rejoin": "true", "display_name": `"Room"`}
	for _, key := range Keys {
		text, ok := valid[key.Name]
		if !ok {
			text = jsonText(DefaultRoom().Value(key.Name))
		}
		doc := `{"format_version":2,"` + key.Name + `":` + text + `}`
		if key.Name == "format_version" {
			doc = `{"format_version":2}`
		}
		_, _, problems := decodeSettings([]byte(doc))
		if len(problems) != 0 {
			t.Fatalf("%s not loaded: %v", key.Name, lines(problems))
		}
	}
	for removed := range RemovedKeys {
		if inTable[removed] {
			t.Fatalf("%s is both removed and loaded", removed)
		}
	}
}

func TestValidatorsCheckTemplatesAndPlugins(t *testing.T) {
	root := newRoot(t)
	put(t, root, templatesFile, `{"bad":1}`)
	validators := map[string]Validator{"templates": func(data []byte) []Problem {
		return []Problem{{Key: "bad", Reason: "no such template field"}}
	}}
	_, problems := Open(root, Options{Validators: validators})
	if len(problems) != 1 || problems[0].String() != "templates.json: bad: no such template field" {
		t.Fatalf("%v", lines(problems))
	}
}

func TestTemplatesFormatIsCheckedByTheRoom(t *testing.T) {
	good := `{"worker":{"adapter":"codex-app-server","model":"m","reasoning_effort":null,"sandbox":"workspace-write","approval_policy":"never","base_instructions":"x","allow_external_clients":true}}`
	root := newRoot(t)
	put(t, root, templatesFile, good)
	if _, problems := Open(root, Options{}); len(problems) != 0 {
		t.Fatalf("good template refused: %v", lines(problems))
	}
	cases := map[string]string{
		`{"w":{}}`:                       "templates.json: w.adapter: is required",
		`{"w":{"adapter":"cursor-acp"}}`: "templates.json: w.adapter: must be one of",
		`{"w":{"adapter":"claude-stream-json","sandbox":"open"}}`:                     "templates.json: w.sandbox: must be one of",
		`{"w":{"adapter":"claude-stream-json","approval_policy":"ask"}}`:              `templates.json: w.approval_policy: must be "never"`,
		`{"w":{"adapter":"claude-stream-json","reasoning_effort":3}}`:                 "templates.json: w.reasoning_effort: must be a string or null",
		`{"w":{"adapter":"claude-stream-json","base_instructions":3}}`:                "templates.json: w.base_instructions: must be a string",
		`{"w":{"adapter":"claude-stream-json","allow_external_clients":"yes"}}`:       "templates.json: w.allow_external_clients: must be true or false",
		`{"w":{"adapter":"claude-stream-json","allow_external_clients":true}}`:        "w.allow_external_clients: is valid only for a codex-app-server template",
		`{"w":{"adapter":"claude-stream-json","nope":1}}`:                             "templates.json: w.nope: unknown key",
		`{"W":{"adapter":"claude-stream-json"}}`:                                      "templates.json: W: template ID must start",
		`{"w":{"adapter":"claude-stream-json"},"w":{"adapter":"claude-stream-json"}}`: "templates.json: w: appears twice",
		`{"w":{"adapter":"copilot-acp","sandbox":"read-only"}}`:                       "a copilot-acp template needs",
		`{"w":"x"}`: "templates.json: w: must be an object",
	}
	for text, want := range cases {
		root := newRoot(t)
		put(t, root, templatesFile, text)
		_, problems := Open(root, Options{})
		if got := strings.Join(lines(problems), "\n"); !strings.Contains(got, want) {
			t.Fatalf("%s\nwant %q in:\n%s", text, want, got)
		}
	}
	// A format error refuses the whole reload and the old templates stay.
	root = newRoot(t)
	put(t, root, templatesFile, good)
	p := open(t, root)
	before := p.Current().Revision
	put(t, root, templatesFile, `{"worker":{"adapter":"nope"}}`)
	put(t, root, settingsFile, `{"format_version":2,"excerpt_bytes":500}`)
	r := p.Reload()
	if r.Applied || len(r.Problems) != 1 || p.Current().Revision != before || p.Current().Room.ExcerptBytes == 500 {
		t.Fatalf("bad template reload applied something: %+v", r)
	}
}

// A file with several defects is refused with a line for each, including the
// range errors that sit beside an unknown key or a wrong type.
func TestSettingsReportEveryDefectInOneFile(t *testing.T) {
	root := newRoot(t)
	put(t, root, "settings.json", `{"format_version":2,"excerpt_bytes":1,"max_message_bytes":1,"idle_timeout_ms":"soon","nope":true}`)
	_, problems := Open(root, Options{})
	got := strings.Join(lines(problems), "\n")
	for _, want := range []string{"settings.json: nope: unknown key", "settings.json: idle_timeout_ms:", "settings.json: excerpt_bytes:", "settings.json: max_message_bytes:"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if len(problems) != 4 {
		t.Fatalf("want 4 lines, got %d:\n%s", len(problems), got)
	}
}
