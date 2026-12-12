package configprovider

import (
	"reflect"
	"testing"
)

func TestPluginSettingsKindsUseOnlyUnconstrainedScalarTypes(t *testing.T) {
	schema := []byte(`{"properties":{
		"items":{"type":"integer","default":2},
		"weight":{"type":"number","default":1.5},
		"label":{"type":"string","default":""},
		"visible":{"type":"boolean","default":true},
		"policy":{"type":"string","enum":["auto","manual"],"default":"auto"},
		"fixed":{"type":"integer","const":5,"default":5},
		"mixed":{"type":["string","null"],"default":null},
		"options":{"type":"array","default":[]},
		"any":{"default":null}
	}}`)
	entries, err := PluginSettings(schema, []byte(`{"items":4}`))
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, entry := range entries {
		kinds = append(kinds, entry.Kind)
	}
	want := []string{"integer", "number", "string", "boolean", "other", "other", "other", "other", "other"}
	if !reflect.DeepEqual(kinds, want) {
		t.Fatalf("setting kinds = %v, want %v", kinds, want)
	}
	if string(entries[0].Value) != "4" || string(entries[0].Default) != "2" || string(entries[2].Value) != `""` {
		t.Fatalf("applied and fallback values: %+v", entries)
	}
}
