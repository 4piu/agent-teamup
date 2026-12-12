package configprovider

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"
)

// PluginSettingsSection describes the settings file for a selected plugin.
type PluginSettingsSection struct {
	Short   string          `json:"short"`
	File    string          `json:"file"`
	Entries []PluginSetting `json:"entries"`
}

// PluginSetting is one documented top-level plugin setting in schema order.
type PluginSetting struct {
	Key         string          `json:"key"`
	Kind        string          `json:"kind"`
	Value       json.RawMessage `json:"value"`
	Default     json.RawMessage `json:"default,omitempty"`
	Title       string          `json:"title,omitempty"`
	Description string          `json:"description,omitempty"`
	Unit        string          `json:"unit,omitempty"`
	Minimum     json.RawMessage `json:"minimum,omitempty"`
	Maximum     json.RawMessage `json:"maximum,omitempty"`
}

// PluginSettings combines a plugin's schema annotations and applied values.
func PluginSettings(schema, values []byte) ([]PluginSetting, error) {
	entries := []PluginSetting{}
	switch string(bytes.TrimSpace(schema)) {
	case "true", "false":
		return entries, nil
	}
	var document struct {
		Properties json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(schema, &document); err != nil {
		return nil, err
	}
	if len(document.Properties) == 0 {
		return entries, nil
	}
	properties, keys, err := objectFields(document.Properties)
	if err != nil {
		return nil, err
	}
	var saved map[string]json.RawMessage
	if len(values) > 0 {
		if err := json.Unmarshal(values, &saved); err != nil {
			return nil, err
		}
	}
	for _, key := range keys {
		var property struct {
			PluginSetting
			DeclaredUnit string          `json:"x-teamup-unit"`
			Type         json.RawMessage `json:"type"`
			Enum         json.RawMessage `json:"enum"`
			Const        json.RawMessage `json:"const"`
		}
		if err := json.Unmarshal(properties[key], &property); err != nil {
			return nil, fmt.Errorf("%s: %w", key, err)
		}
		entry := property.PluginSetting
		entry.Key, entry.Value, entry.Unit = key, saved[key], ""
		switch property.DeclaredUnit {
		case "duration_ms", "bytes", "count", "port":
			entry.Unit = property.DeclaredUnit
		}
		entry.Kind = "other"
		var kind string
		if property.Enum == nil && property.Const == nil && json.Unmarshal(property.Type, &kind) == nil {
			switch kind {
			case "integer", "number", "string", "boolean":
				entry.Kind = kind
			}
		}
		if entry.Value == nil {
			entry.Value = entry.Default
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

// CheckPluginAnnotations checks that every setting is documented. When the
// bundle supplies a settings file, its seeded values must match the defaults.
func CheckPluginAnnotations(schema, defaults []byte) error {
	entries, err := PluginSettings(schema, nil)
	if err != nil {
		return err
	}
	var values map[string]any
	if len(defaults) > 0 {
		decoder := json.NewDecoder(bytes.NewReader(defaults))
		decoder.UseNumber()
		if err := decoder.Decode(&values); err != nil {
			return err
		}
	}
	for _, entry := range entries {
		switch {
		case strings.TrimSpace(entry.Title) == "" || utf8.RuneCountInString(entry.Title) > 40:
			return fmt.Errorf("%s: title must contain 1 to 40 characters", entry.Key)
		case strings.TrimSpace(entry.Description) == "":
			return fmt.Errorf("%s: description is required", entry.Key)
		case entry.Default == nil:
			return fmt.Errorf("%s: default is required", entry.Key)
		}
		want, err := jsonschema.UnmarshalJSON(bytes.NewReader(entry.Default))
		if err != nil {
			return fmt.Errorf("%s: invalid default: %w", entry.Key, err)
		}
		if len(defaults) == 0 {
			continue
		}
		got, present := values[entry.Key]
		comparison := jsonschema.Schema{Const: &want}
		if !present || comparison.Validate(got) != nil {
			return fmt.Errorf("%s: default differs from config-defaults/settings.json", entry.Key)
		}
	}
	return nil
}
