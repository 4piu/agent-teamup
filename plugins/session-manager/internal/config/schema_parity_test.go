package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"
)

// Exercise the host's refusal branches through the same sections it loads
// in production, and validate those inputs with the room's compiler and regex.
func TestConfigurationSchemaParity(t *testing.T) {
	schemas := map[string]*jsonschema.Schema{}
	for _, name := range []string{"plugin", "templates"} {
		data, err := os.ReadFile("../../schemas/" + name + ".schema.json")
		if err != nil {
			t.Fatal(err)
		}
		doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		c := jsonschema.NewCompiler()
		c.DefaultDraft(jsonschema.Draft2020)
		id := "urn:teamup:parity:" + name
		if err := c.AddResource(id, doc); err != nil {
			t.Fatal(err)
		}
		schemas[name], err = c.Compile(id)
		if err != nil {
			t.Fatal(err)
		}
	}
	type row struct {
		name, section string
		value         any
		accept        bool
	}
	var rows []row
	add := func(name, section string, value any, accept bool) {
		rows = append(rows, row{name, section, value, accept})
	}
	profile := func(fields map[string]any) map[string]any {
		p := map[string]any{"adapter": CodexAdapterID}
		for k, v := range fields {
			p[k] = v
		}
		return map[string]any{"worker": p}
	}
	// Each semantic refusal in Validate, including both sides of ranges.
	for _, tc := range []struct {
		name   string
		fields map[string]any
	}{
		{"adapter", map[string]any{"adapter": "unknown"}},
		{"approval", map[string]any{"approval_policy": "ask"}},
		{"sandbox", map[string]any{"sandbox": "unknown"}},
		{"external-client", map[string]any{"adapter": ClaudeAdapterID, "allow_external_clients": true}},
		{"copilot-sandbox", map[string]any{"adapter": CopilotAdapterID, "sandbox": "workspace-write"}},
		{"copilot-instructions", map[string]any{"adapter": CopilotAdapterID, "base_instructions": "x"}},
		{"opencode-sandbox", map[string]any{"adapter": OpenCodeAdapterID, "sandbox": "workspace-write"}},
		{"opencode-instructions", map[string]any{"adapter": OpenCodeAdapterID, "base_instructions": "x"}},
	} {
		add(tc.name, "templates", profile(tc.fields), false)
	}
	for _, id := range []string{"", "Worker", strings.Repeat("a", 65)} {
		add("profile-id/"+id, "templates", map[string]any{id: map[string]any{"adapter": CodexAdapterID}}, false)
	}
	// The schema bounds either source to 64 templates. The host can receive
	// the union of both sources, including five built-ins beside a full file.
	for _, count := range []int{64, 65, 69, 128, 129} {
		t.Run(fmt.Sprintf("profile-count/%d", count), func(t *testing.T) {
			profiles := map[string]any{}
			for i := range count {
				profiles[fmt.Sprintf("p%d", i)] = map[string]any{"adapter": CodexAdapterID}
			}
			if err := schemas["templates"].Validate(profiles); (err == nil) != (count <= 64) {
				t.Errorf("source schema verdict for %d profiles: %v", count, err)
			}
			data, err := json.Marshal(profiles)
			if err != nil {
				t.Fatal(err)
			}
			_, err = (Document{FormatVersion: FormatVersion}).WithSections(data, nil)
			if (err == nil) != (count <= 128) {
				t.Errorf("applied set verdict for %d profiles: %v", count, err)
			}
		})
	}
	add("profile-id-boundary", "templates", map[string]any{strings.Repeat("a", 64): map[string]any{"adapter": CodexAdapterID}}, true)
	for _, adapter := range []string{CodexAdapterID, ClaudeAdapterID, CopilotAdapterID, OpenCodeAdapterID} {
		add(adapter+"-defaults", "templates", profile(map[string]any{"adapter": adapter}), true)
		add(adapter+"-explicit", "templates", profile(map[string]any{"adapter": adapter, "sandbox": "danger-full-access", "base_instructions": "", "approval_policy": "never"}), true)
	}
	for _, sandbox := range []string{"read-only", "workspace-write"} {
		add(sandbox, "templates", profile(map[string]any{"sandbox": sandbox}), true)
	}
	add("external-client-codex", "templates", profile(map[string]any{"allow_external_clients": true}), true)
	add("instructions-codex", "templates", profile(map[string]any{"base_instructions": "x"}), true)
	for _, tc := range []struct {
		key       string
		low, high int
	}{{"worker_start_timeout_ms", 10000, 900000}, {"recovery_warning_ms", 5000, 3600000}, {"candidate_refresh_ms", 60000, 86400000}, {"max_candidates", 1, 200}} {
		for _, n := range []int{tc.low - 1, tc.low, tc.high, tc.high + 1} {
			add(fmt.Sprintf("%s/%d", tc.key, n), "plugin", map[string]any{tc.key: n}, n >= tc.low && n <= tc.high)
		}
	}
	for _, policy := range []string{"", "invalid", "off", "on", "last_state"} {
		add("restart/"+policy, "plugin", map[string]any{"restart_policy": map[string]any{"default": policy}}, policy == "off" || policy == "on" || policy == "last_state")
	}
	add("restart-required", "plugin", map[string]any{"restart_policy": map[string]any{}}, false)
	add("plugin-defaults", "plugin", map[string]any{}, true)
	add("unknown-teamup-command", "plugin", map[string]any{"teamup_binary": ""}, false)
	// Commands: optional text length, trimming, NUL, and the separate CR/LF
	// refusal. Unicode spaces match strings.TrimSpace, not just ASCII whitespace.
	for _, key := range []string{"codex_binary", "claude_binary", "copilot_binary", "antigravity_binary", "opencode_binary"} {
		for _, tc := range []struct {
			name, value string
			accept      bool
		}{
			{"empty", "", true}, {"normal", "/usr/bin/tool", true}, {"interior-space", "a b", true},
			{"limit", strings.Repeat("a", 1024), true}, {"unicode-limit", strings.Repeat("😀", 1024), true},
			{"over-host-bytes", strings.Repeat("a", MaximumCommandBytes+1), false},
			{"nul", "a\x00b", false}, {"cr", "a\rb", false}, {"lf", "a\nb", false},
		} {
			add(key+"/"+tc.name, "plugin", map[string]any{key: tc.value}, tc.accept)
		}
		for _, space := range []string{" ", "\t", "\n", "\r", "\v", "\f", "\u0085", "\u00a0", "\u1680", "\u2000", "\u2001", "\u2002", "\u2003", "\u2004", "\u2005", "\u2006", "\u2007", "\u2008", "\u2009", "\u200a", "\u2028", "\u2029", "\u202f", "\u205f", "\u3000"} {
			for _, value := range []string{space + "tool", "tool" + space} {
				add(fmt.Sprintf("%s/trim/%q", key, value), "plugin", map[string]any{key: value}, false)
			}
		}
	}
	// The room applies its own 1024-character limit. Keep this
	// visible boundary separate from the host's 4096-byte refusal above.
	for _, key := range []string{"codex_binary", "claude_binary", "copilot_binary", "antigravity_binary", "opencode_binary"} {
		t.Run(key+"/schema-character-bound", func(t *testing.T) {
			value := map[string]any{key: strings.Repeat("a", 1025)}
			data, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := (Document{FormatVersion: FormatVersion}).WithSections(nil, data); err != nil {
				t.Fatalf("host byte-bound control: %v", err)
			}
			if err := schemas["plugin"].Validate(value); err == nil {
				t.Fatal("1025 characters accepted by room schema")
			}
		})
	}

	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			data, err := json.Marshal(tc.value)
			if err != nil {
				t.Fatal(err)
			}
			var templates, plugin json.RawMessage
			if tc.section == "templates" {
				templates = data
			} else {
				plugin = data
			}
			_, hostErr := (Document{FormatVersion: FormatVersion}).WithSections(templates, plugin)
			value, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
			if err != nil {
				t.Fatal(err)
			}
			schemaErr := schemas[tc.section].Validate(value)
			if (hostErr == nil) != tc.accept {
				t.Errorf("host acceptance=%v, want %v: %v", hostErr == nil, tc.accept, hostErr)
			}
			if (schemaErr == nil) != tc.accept {
				t.Errorf("schema acceptance=%v, want %v: %v", schemaErr == nil, tc.accept, schemaErr)
			}
		})
	}
}
