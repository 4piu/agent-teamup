package config

import (
	"encoding/json"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func TestBundleSchemaPropertiesMatchStrictHostStructs(t *testing.T) {
	for _, tc := range []struct {
		file     string
		typ      reflect.Type
		template bool
	}{{"plugin.schema.json", reflect.TypeOf(pluginSection{}), false}, {"templates.schema.json", reflect.TypeOf(template{}), true}} {
		data, err := os.ReadFile("../../schemas/" + tc.file)
		if err != nil {
			t.Fatal(err)
		}
		var schema map[string]any
		if err = json.Unmarshal(data, &schema); err != nil {
			t.Fatal(err)
		}
		if tc.template {
			schema = schema["additionalProperties"].(map[string]any)
		}
		properties := schema["properties"].(map[string]any)
		got := []string{}
		for key := range properties {
			got = append(got, key)
		}
		want := []string{}
		for i := 0; i < tc.typ.NumField(); i++ {
			want = append(want, strings.Split(tc.typ.Field(i).Tag.Get("json"), ",")[0])
		}
		sort.Strings(got)
		sort.Strings(want)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: schema=%v struct=%v", tc.file, got, want)
		}
		if !tc.template {
			nested := properties["restart_policy"].(map[string]any)["properties"].(map[string]any)
			if len(nested) != 1 || nested["default"] == nil {
				t.Fatal("restart policy schema drift")
			}
		}
	}
}
