package config

import (
	"encoding/json"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func TestRestartPolicyStrictDecodeRejectsWorkerOverrides(t *testing.T) {
	for _, body := range []string{
		`{"restart_policy":{"default":"off","workers":{"a":"on"}}}`,
		`{"restart_policy":{"default":"sometimes"}}`,
		`{"restart_policy":{"default":3}}`,
	} {
		if _, err := (Document{FormatVersion: FormatVersion}).WithSections(nil, json.RawMessage(body)); err == nil {
			t.Fatalf("invalid policy accepted: %s", body)
		}
	}
}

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
		if strict, ok := schema["additionalProperties"].(bool); !ok || strict {
			t.Fatalf("%s must refuse unknown fields", tc.file)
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
			policy := properties["restart_policy"].(map[string]any)
			if strict, ok := policy["additionalProperties"].(bool); !ok || strict {
				t.Fatal("restart policy must refuse unknown fields")
			}
			nested := policy["properties"].(map[string]any)
			if len(nested) != 1 || nested["default"] == nil {
				t.Fatal("restart policy schema drift")
			}
		}
	}
}
