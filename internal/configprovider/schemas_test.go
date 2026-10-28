package configprovider

import (
	"strings"
	"testing"
)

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
	if len(p.Current().Templates) > 0 || p.Running().Room.ExcerptBytes != 300 || len(p.Current().Problems) == 0 {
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
