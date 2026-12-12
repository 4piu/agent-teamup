package configprovider

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestInstalledPluginSettingsUseTheShortFilename(t *testing.T) {
	root := newRoot(t)
	put(t, root, "plugin.notes.json", `{"colour":"blue"}`)
	put(t, root, "plugin.uninstalled.json", `{"colour":"red"}`)
	put(t, root, "plugins/teamup.notes.json", `{"colour":"green"}`)
	var changed Change
	p, problems := Open(root, Options{
		PluginSelections: func() (map[string]string, error) { return map[string]string{"teamup.notes": "build"}, nil },
		OnChange:         func(change Change, _, _ State) { changed = change },
	})
	if p == nil {
		t.Fatal(problems)
	}
	problems = p.Current().Problems
	if len(problems) != 1 || problems[0].String() != "config/plugins/: no longer read; move teamup.notes.json to plugin.notes.json" {
		t.Fatalf("open: %v", problems)
	}
	state := p.Current()
	if len(state.Plugins) != 1 || string(state.Plugins["teamup.notes"]) != `{"colour":"blue"}` || len(state.Files()) != 1 || p.FilesEdited() {
		t.Fatalf("loaded the wrong files: %+v", state)
	}
	change, problems, err := p.WriteSection("plugins/teamup.notes", state.Revision, map[string]json.RawMessage{"colour": json.RawMessage(`"yellow"`)})
	if err != nil || len(problems) != 0 || !reflect.DeepEqual(change.Sections, []string{"plugins/teamup.notes"}) || changed.Revision != change.Revision {
		t.Fatalf("write: %+v, %v, %v", change, problems, err)
	}
	if len(p.Current().Problems) != 1 || p.FilesEdited() {
		t.Fatalf("write lost the warning or left files edited: %+v", p.Current())
	}
	put(t, root, "plugin.notes.json", `{"colour":"pink"}`)
	notice := p.Current().Problems[0].String()
	if result := p.Reload(); !result.Applied || len(result.Problems) != 0 ||
		!reflect.DeepEqual(result.Change.Lines, []string{"plugin.notes.json: changed", notice}) {
		t.Fatalf("reload with a supported edit: %+v", result)
	}
	if got := string(p.Current().Plugins["teamup.notes"]); got != `{"colour":"pink"}` {
		t.Fatalf("supported settings after reload: %s", got)
	}
	if result := p.Reload(); result.Applied || len(result.Problems) != 0 || !reflect.DeepEqual(result.Change.Lines, []string{notice}) {
		t.Fatalf("reload without edits: %+v", result)
	}
}

func TestReloadRefreshesSelectionsWithoutAFileChange(t *testing.T) {
	var selected map[string]string
	p, problems := Open(newRoot(t), Options{
		PluginSelections: func() (map[string]string, error) { return selected, nil },
	})
	if p == nil {
		t.Fatal(problems)
	}
	revision := p.Current().Revision
	selected = map[string]string{"acme.notes": "selected"}
	if result := p.Reload(); result.Applied || result.Revision != revision || len(result.Problems) != 0 {
		t.Fatalf("reload: %+v", result)
	}
	if _, problems, err := p.WriteSection("plugins/acme.notes", revision, map[string]json.RawMessage{"size": json.RawMessage("2")}); err != nil || len(problems) != 0 {
		t.Fatalf("initial write after selection: %v, %v", err, problems)
	}
}
