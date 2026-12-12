package configprovider

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestAppliedTemplatesKeepBundleOrderAndReplaceWholeEntries(t *testing.T) {
	base := filepath.Join("..", "..", "plugins", "session-manager")
	read := func(name string) []byte {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(base, name))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	schema := HostSchema{
		Host: "teamup.session-manager", Path: "schemas/templates.schema.json",
		Schema: read("schemas/templates.schema.json"), Defaults: read("config-defaults/templates.json"),
	}
	root := newRoot(t)
	var notified Change
	opts := Options{
		HostSchemaFiles: func() []string { return []string{templatesFile} },
		HostSchemas:     func(string) (HostSchema, bool) { return schema, true },
		OnChange:        func(change Change, _, _ State) { notified = change },
	}
	p, problems := Open(root, opts)
	if p == nil || len(problems) != 0 {
		t.Fatalf("open = %v", problems)
	}
	builtins := []string{"codex", "claude", "opencode", "copilot", "antigravity"}
	check := func(order []string, codex string) {
		t.Helper()
		raw := p.Current().Templates
		fields, got, err := objectFields(raw)
		if err != nil || !reflect.DeepEqual(got, order) {
			t.Fatalf("templates = %s, order %q, want %q, error %v", raw, got, order, err)
		}
		var gotCodex, wantCodex map[string]string
		if json.Unmarshal(fields["codex"], &gotCodex) != nil ||
			json.Unmarshal([]byte(codex), &wantCodex) != nil ||
			!reflect.DeepEqual(gotCodex, wantCodex) {
			t.Fatalf("codex = %s, want %s", fields["codex"], codex)
		}
	}
	const original = `{"adapter":"codex-app-server","sandbox":"danger-full-access","approval_policy":"never"}`
	check(builtins, original)
	const override = `{"adapter":"codex-app-server","sandbox":"read-only"}`
	const folder = `{"z-extra":{"adapter":"claude-stream-json"},"codex":` + override + `,"codex-ro":` + override + `}`
	put(t, root, templatesFile, folder)
	if result := p.Reload(); !result.Applied {
		t.Fatalf("reload = %+v", result)
	}
	check(append(append([]string{}, builtins...), "z-extra", "codex-ro"), override)

	if !reflect.DeepEqual(notified.Sections, []string{"templates"}) {
		t.Fatalf("override reload reported %+v", notified)
	}
	put(t, root, templatesFile, `{"codex":{"adapter":"unknown"}}`)
	if result := p.Reload(); result.Applied || len(result.Problems) != 1 || result.Problems[0].Key != "/codex/adapter" {
		t.Fatalf("reload with invalid templates = %+v", result)
	}
	check(append(append([]string{}, builtins...), "z-extra", "codex-ro"), override)
	p, problems = Open(root, opts)
	if p == nil || len(problems) != 0 {
		t.Fatalf("startup with invalid templates = %v", problems)
	}
	if got := p.Current().Problems; len(got) != 1 || got[0].Key != "/codex/adapter" {
		t.Fatalf("startup template problems = %v", got)
	}
	check(builtins, original)
	if _, problems, err := p.WriteSection("templates", p.Current().Revision, map[string]json.RawMessage{"codex-ro": json.RawMessage(override)}); err == nil || len(problems) != 1 || problems[0].Key != "/codex/adapter" {
		t.Fatalf("write leaving the folder templates invalid = %v, %v", err, problems)
	}
	check(builtins, original)

	if err := os.Remove(filepath.Join(root, templatesFile)); err != nil {
		t.Fatal(err)
	}
	if result := p.Reload(); !result.Applied {
		t.Fatalf("reload after removal = %+v", result)
	}
	if _, problems, err := p.WriteSection("templates", p.Current().Revision, map[string]json.RawMessage{"codex-ro": json.RawMessage(override)}); err != nil || len(problems) != 0 {
		t.Fatalf("write = %v, %v", err, problems)
	}
	check(append(append([]string{}, builtins...), "codex-ro"), original)
	saved, _, err := objectFields(p.Current().Files()[templatesFile])
	if err != nil || len(saved) != 1 || len(saved["codex-ro"]) == 0 {
		t.Fatalf("file has more than the user's template: %s, %v", p.Current().Files()[templatesFile], err)
	}
}
