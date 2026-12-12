package configprovider

import (
	"strings"
	"testing"
)

func TestUnknownPluginSettingProblemsNameTheKeys(t *testing.T) {
	const file = "plugin.notes.json"
	const id = "teamup.notes"
	root := newRoot(t)
	put(t, root, file, `{"extra":true,"options":{"a/b~c":0,"other":1}}`)
	schema := []byte(`{"type":"object","additionalProperties":false,
		"properties":{"options":{"type":"object","additionalProperties":false}}}`)
	opts := Options{
		PluginSelections: func() (map[string]string, error) {
			return map[string]string{id: "selected"}, nil
		},
		HostSchemaFiles: func() []string { return []string{file} },
		HostSchemas: func(string) (HostSchema, bool) {
			return HostSchema{Host: id, Path: "schemas/notes.json", Schema: schema}, true
		},
	}
	provider, fatal := Open(root, opts)
	if provider == nil || len(fatal) > 0 {
		t.Fatalf("startup refused: %v", fatal)
	}
	state := provider.Current()
	if _, ok := state.Plugins[id]; ok {
		t.Fatal("invalid plugin settings were applied")
	}
	want := map[string]bool{"/extra": true, "/options/a~1b~0c": true, "/options/other": true}
	for _, problem := range state.Problems {
		if problem.File != file || !want[problem.Key] {
			t.Errorf("unexpected problem: %s", problem)
		}
		delete(want, problem.Key)
	}
	if len(want) > 0 {
		t.Errorf("missing problems for %v", want)
	}
}

func TestDeclaredSchemaStartupIsolationAndAtomicReload(t *testing.T) {
	root := newRoot(t)
	put(t, root, "settings.json", `{"format_version":2,"excerpt_bytes":300}`)
	put(t, root, "templates.json", `{"value":7}`)
	schema := []byte(`{"type":"object","properties":{"value":{"type":"string"}},"additionalProperties":false}`)
	notifications := 0
	opts := Options{HostSchemaFiles: func() []string { return []string{"templates.json"} }, HostSchemas: func(string) (HostSchema, bool) {
		return HostSchema{Host: "fixture.host", Path: "schemas/templates.json", Schema: schema}, true
	}, OnChange: func(Change, State, State) { notifications++ }}
	p, ps := Open(root, opts)
	if p == nil || len(ps) > 0 {
		t.Fatalf("startup refused: %v", ps)
	}
	if string(p.Current().Templates) != "{}" || p.Running().Room.ExcerptBytes != 300 || len(p.Current().Problems) == 0 {
		t.Fatalf("bad file not isolated: %+v", p.Current())
	}
	before := p.Current()
	put(t, root, "settings.json", `{"format_version":2,"excerpt_bytes":400}`)
	if result := p.Reload(); result.Applied || p.Current().Revision != before.Revision || len(result.Problems) == 0 {
		t.Fatalf("bad schema reload applied: %+v", result)
	}
	put(t, root, "templates.json", `{"value":"valid"}`)
	if result := p.Reload(); !result.Applied || len(p.Current().Problems) > 0 || notifications != 1 {
		t.Fatalf("repair not applied: %+v", result)
	}
}

func TestBrokenSchemaRepairNotifiesWithoutConfigEdit(t *testing.T) {
	root := newRoot(t)
	schema := []byte(`{`)
	notifications := 0
	opts := Options{HostSchemaFiles: func() []string { return []string{"templates.json"} }, HostSchemas: func(string) (HostSchema, bool) {
		return HostSchema{Host: "fixture.host", Path: "schemas/templates.json", Schema: schema}, true
	}, OnChange: func(Change, State, State) { notifications++ }}
	p, ps := Open(root, opts)
	if p == nil || len(ps) > 0 {
		t.Fatalf("bundle problem refused room: %v", ps)
	}
	before := p.Current().Revision
	if line, blocked := p.HostSchemaProblem("fixture.host"); !blocked || !strings.Contains(line, "the host is not loaded.") {
		t.Fatalf("bundle not blocked: %s", line)
	}
	schema = []byte(`{"type":"object"}`)
	if result := p.Reload(); !result.Applied || result.Revision != before || notifications != 1 {
		t.Fatalf("schema-only repair lost: %+v", result)
	}
	if _, blocked := p.HostSchemaProblem("fixture.host"); blocked {
		t.Fatal("schema repair did not clear bundle problem")
	}
}

func TestBrokenBundleDoesNotBlockOtherReloadsAndClearsAfterRepair(t *testing.T) {
	root := newRoot(t)
	put(t, root, settingsFile, `{"format_version":2,"excerpt_bytes":300}`)
	put(t, root, templatesFile, `{"value":"before"}`)
	put(t, root, "plugin.broken.host.json", `{"other":"before"}`)
	put(t, root, "plugin.healthy.host.json", `{"value":"before"}`)
	valid := []byte(`{"type":"object","additionalProperties":{"type":"string"}}`)
	broken := false
	opts := Options{PluginSelections: schemaTestPlugins, HostSchemaFiles: func() []string {
		return []string{templatesFile, "plugin.broken.host.json", "plugin.healthy.host.json"}
	}, HostSchemas: func(file string) (HostSchema, bool) {
		host := "broken.host"
		if file == "plugin.healthy.host.json" {
			host = "healthy.host"
		}
		schema := valid
		if broken && file == templatesFile {
			schema = []byte(`{`)
		}
		return HostSchema{Host: host, Path: file + ".schema", Schema: schema}, true
	}}
	p, ps := Open(root, opts)
	if p == nil || len(ps) != 0 {
		t.Fatalf("initial open: %v", ps)
	}
	broken = true
	put(t, root, settingsFile, `{"format_version":2,"excerpt_bytes":400}`)
	// Even the broken bundle's other, valid schema must not validate/apply its file.
	put(t, root, templatesFile, `{`)
	put(t, root, "plugin.broken.host.json", `{"other":7}`)
	put(t, root, "plugin.healthy.host.json", `{"value":"after"}`)
	result := p.Reload()
	if !result.Applied || len(result.Problems) != 0 || p.Running().Room.ExcerptBytes != 400 || !strings.Contains(string(p.Current().Plugins["healthy.host"]), "after") {
		t.Fatalf("broken bundle blocked unrelated reload: %+v", result)
	}
	if len(p.Current().Templates) != 0 || len(p.Current().Plugins["broken.host"]) != 0 {
		t.Fatal("broken bundle files applied")
	}
	if _, blocked := p.HostSchemaProblem("broken.host"); !blocked || len(p.Current().Problems) != 1 || !strings.Contains(strings.Join(result.Change.Lines, "\n"), "the host is not loaded.") {
		t.Fatalf("missing bundle problem: %+v", result)
	}
	// Config-file defects in a healthy bundle still refuse everything atomically.
	put(t, root, settingsFile, `{"format_version":2,"excerpt_bytes":500}`)
	put(t, root, "plugin.healthy.host.json", `{"value":7}`)
	if result := p.Reload(); result.Applied || len(result.Problems) == 0 || p.Running().Room.ExcerptBytes != 400 {
		t.Fatalf("healthy config defect partially applied: %+v", result)
	}
	broken = false
	put(t, root, templatesFile, `{"value":"repaired"}`)
	put(t, root, "plugin.broken.host.json", `{"other":"repaired"}`)
	put(t, root, "plugin.healthy.host.json", `{"value":"after"}`)
	if result := p.Reload(); !result.Applied || len(p.Current().Problems) != 0 || p.Running().Room.ExcerptBytes != 500 || !strings.Contains(string(p.Current().Templates), "repaired") {
		t.Fatalf("repair did not clear/reapply on first reload: %+v", result)
	}
	if _, blocked := p.HostSchemaProblem("broken.host"); blocked {
		t.Fatal("fixed bundle still blocked")
	}
}

func TestReloadUnloadedBundleFilesAreReportedNotApplied(t *testing.T) {
	root := newRoot(t)
	files := []string{templatesFile, "plugin.broken.host.json", "plugin.healthy.host.json"}
	for _, file := range files {
		put(t, root, file, `{"value":"before"}`)
	}
	opts := Options{PluginSelections: schemaTestPlugins, HostSchemaFiles: func() []string { return files }, HostSchemas: func(file string) (HostSchema, bool) {
		host := "broken.host"
		schema := []byte(`{"type":"object"}`)
		if file == "plugin.healthy.host.json" {
			host = "healthy.host"
		}
		if file == templatesFile {
			schema = []byte(`{`)
		}
		return HostSchema{Host: host, Path: file + ".schema", Schema: schema}, true
	}}
	p, problems := Open(root, opts)
	if p == nil || len(problems) != 0 {
		t.Fatalf("open: %v", problems)
	}
	for _, file := range files {
		put(t, root, file, `{"value":"after"}`)
	}
	result := p.Reload()
	if !result.Applied {
		t.Fatalf("reload: %+v", result)
	}
	lines := map[string]bool{}
	for _, line := range result.Change.Lines {
		lines[line] = true
	}
	for _, file := range []string{templatesFile, "plugin.broken.host.json"} {
		if !lines[file+": not applied; the host is not loaded."] || lines[file+": changed"] {
			t.Errorf("unloaded file %s: %v", file, result.Change.Lines)
		}
	}
	if !lines["plugin.healthy.host.json: changed"] {
		t.Errorf("healthy change not reported: %v", result.Change.Lines)
	}
	problem, blocked := p.HostSchemaProblem("broken.host")
	if !blocked || !lines[problem] {
		t.Errorf("bundle problem missing from output: %v", result.Change.Lines)
	}
}

func schemaTestPlugins() (map[string]string, error) {
	return map[string]string{"broken.host": "", "healthy.host": ""}, nil
}
