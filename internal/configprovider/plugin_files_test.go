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
	if result := p.Reload(); len(result.Problems) != 1 || result.Problems[0].File != "config/plugins/" {
		t.Fatalf("reload: %+v", result)
	}
}
