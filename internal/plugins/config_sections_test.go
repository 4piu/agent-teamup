package plugins

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/configprovider"
)

func TestSectionsAreFilteredPerPlugin(t *testing.T) {
	templates := []byte(`{"fast":{"adapter":"codex-app-server"}}`)
	own := []byte(`{"codex_binary":"/usr/bin/codex"}`)
	manager := Sections(SessionManagerPluginID, templates, own)
	if string(manager["templates"]) != string(templates) || string(manager["plugin"]) != string(own) || len(manager) != 2 {
		t.Fatalf("session manager sections = %v", manager)
	}
	other := Sections("fixture.service", templates, own)
	if _, hasTemplates := other["templates"]; hasTemplates || string(other["plugin"]) != string(own) || len(other) != 1 {
		t.Fatalf("other plugin sections = %v", other)
	}
	if none := Sections("fixture.service", templates, nil); len(none) != 0 {
		t.Fatalf("a plugin with no file and no templates use got %v", none)
	}
	if empty := Sections(SessionManagerPluginID, nil, nil); len(empty) != 0 {
		t.Fatalf("absent files produce sections: %v", empty)
	}
}

// The service context hands a plugin the current revision and only its own
// sections; it follows the room, not the session's launch.
func TestServiceContextCarriesTheCurrentPluginConfig(t *testing.T) {
	fixture := newProjectRepositoryFixture(t)
	ctx := context.Background()
	if _, err := fixture.repository.Enable(ctx, fixture.actor, projectRepositoryPluginID, EnableRequest{}); err != nil {
		t.Fatal(err)
	}
	bootstrap, err := fixture.repository.IssueServiceSession(ctx, projectRepositoryPluginID, LaunchRequested)
	if err != nil {
		t.Fatal(err)
	}
	read := func() ServiceContext {
		t.Helper()
		current, err := fixture.repository.ServiceContext(ctx, bootstrap.Issued.Handle)
		if err != nil {
			t.Fatal(err)
		}
		return current
	}
	if read().Config != nil {
		t.Fatal("a room with no configuration source sent a config")
	}
	revision, own := "aaaaaaaaaaaa", `{"k":1}`
	fixture.pluginConfig = func(pluginID string) PluginConfig {
		return PluginConfig{Revision: revision, Sections: Sections(pluginID, []byte(`{}`), []byte(own))}
	}
	current := read()
	if current.Config == nil || current.Config.Revision != "aaaaaaaaaaaa" || string(current.Config.Sections["plugin"]) != own || len(current.Config.Sections) != 1 {
		t.Fatalf("config = %+v", current.Config)
	}
	revision, own = "bbbbbbbbbbbb", `{"k":2}`
	if current = read(); current.Config.Revision != "bbbbbbbbbbbb" || string(current.Config.Sections["plugin"]) != `{"k":2}` {
		t.Fatalf("the context kept the launch config: %+v", current.Config)
	}
	encoded, _ := json.Marshal(current)
	if !json.Valid(encoded) {
		t.Fatal("service context is not valid JSON")
	}
}

// The session manager's bootstrap carries its config; a full-size templates
// file and plugin file still fit, and other plugins' bootstraps are unchanged.
func TestServiceBootstrapCarriesConfigWithinItsDerivedBound(t *testing.T) {
	big := func(size int) json.RawMessage {
		return json.RawMessage(`{"k":"` + strings.Repeat("x", size-8) + `"}`)
	}
	document := bootstrapDocument{ProtocolVersion: PluginProtocolVersion, PluginID: SessionManagerPluginID,
		Config: &PluginConfig{Revision: "aaaaaaaaaaaa", Sections: map[string]json.RawMessage{
			"templates": big(configprovider.MaxJSONSectionBytes), "plugin": big(configprovider.MaxJSONSectionBytes)}}}
	payload, err := encodeServiceBootstrap(document)
	if err != nil || len(payload) <= 64<<10 {
		t.Fatalf("full-size config: %d bytes, %v", len(payload), err)
	}
	document.Config.Sections["plugin"] = big(MaxServiceBootstrapBytes)
	if _, err := encodeServiceBootstrap(document); err == nil {
		t.Fatal("a config over its bound was accepted")
	}
	plain, err := encodeServiceBootstrap(bootstrapDocument{ProtocolVersion: PluginProtocolVersion, PluginID: "teamup.webui"})
	if err != nil || strings.Contains(string(plain), `"config"`) {
		t.Fatalf("a plugin with no config got one: %s %v", plain, err)
	}
}

func TestServiceBootstrapCarriesCombinedTemplatesWithEscapedText(t *testing.T) {
	const host = SessionManagerPluginID
	schema, err := os.ReadFile(filepath.Join("..", "..", "plugins", "session-manager", "schemas", "templates.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	source := func(prefix string) []byte {
		entries := make([]string, 16)
		for i := range entries {
			entries[i] = fmt.Sprintf(`"%s-%d":{"adapter":"codex-app-server","base_instructions":"%s"}`, prefix, i, strings.Repeat("<", 16_000))
		}
		return []byte("{" + strings.Join(entries, ",") + "}")
	}
	folder := t.TempDir()
	if err := os.WriteFile(filepath.Join(folder, "templates.json"), source("folder"), 0o600); err != nil {
		t.Fatal(err)
	}
	provider, problems := configprovider.Open(folder, configprovider.Options{
		HostSchemaFiles: func() []string { return []string{"templates.json"} },
		HostSchemas: func(string) (configprovider.HostSchema, bool) {
			return configprovider.HostSchema{Host: host, Path: "templates.schema.json", Schema: schema, Defaults: source("bundle")}, true
		},
	})
	if provider == nil || len(problems) != 0 {
		t.Fatal(problems)
	}
	state := provider.Current()
	if len(state.Problems) != 0 || len(configprovider.TemplateIDs(state.Templates)) != 32 {
		t.Fatalf("applied %d templates, problems = %v", len(configprovider.TemplateIDs(state.Templates)), state.Problems)
	}
	ownSettings := []byte(`{"text":"` + strings.Repeat("<", configprovider.MaxJSONSectionBytes-11) + `"}`)
	payload, err := encodeServiceBootstrap(bootstrapDocument{ProtocolVersion: PluginProtocolVersion, PluginID: host,
		Config: &PluginConfig{Revision: state.Revision, Sections: Sections(host, state.Templates, ownSettings)}})
	if err != nil || !strings.Contains(string(payload), `\u003c`) {
		t.Fatalf("combined templates: encoded %d bytes, %v", len(payload), err)
	}
}

func TestConfigSectionsNameTheAffectedPlugins(t *testing.T) {
	for _, test := range []struct {
		sections []string
		want     []string
	}{
		{[]string{"settings", "instructions"}, nil},
		{[]string{"templates"}, []string{SessionManagerPluginID}},
		{[]string{"plugins/teamup.webui", "settings"}, []string{"teamup.webui"}},
		{[]string{"templates", "plugins/" + SessionManagerPluginID, "plugins/a.b"}, []string{"a.b", SessionManagerPluginID}},
	} {
		if got := ConfigPlugins(test.sections); strings.Join(got, ",") != strings.Join(test.want, ",") {
			t.Errorf("%v -> %v, want %v", test.sections, got, test.want)
		}
	}
}

// Only enabled services with a launched session are addressed; the context's
// sequence lets a service resume the event stream with nothing missed.
func TestConfigTargetsAreTheEnabledServicesOfAffectedPlugins(t *testing.T) {
	fixture := newProjectRepositoryFixture(t)
	ctx := context.Background()
	sections := []string{"plugins/" + projectRepositoryPluginID, "plugins/not.enabled"}
	if got := fixture.repository.ConfigTargets(ctx, sections); len(got) != 0 {
		t.Fatalf("a plugin that is not enabled was addressed: %v", got)
	}
	enabled, err := fixture.repository.Enable(ctx, fixture.actor, projectRepositoryPluginID, EnableRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if got := fixture.repository.ConfigTargets(ctx, sections); len(got) != 1 || got[0] != enabled.Enablement.ServiceID {
		t.Fatalf("targets = %v, want [%s]", got, enabled.Enablement.ServiceID)
	}
	if got := fixture.repository.ConfigTargets(ctx, []string{"settings"}); len(got) != 0 {
		t.Fatalf("a settings-only change addressed %v", got)
	}

	bootstrap, err := fixture.repository.IssueServiceSession(ctx, projectRepositoryPluginID, LaunchRequested)
	if err != nil {
		t.Fatal(err)
	}
	fixture.pluginConfig = func(pluginID string) PluginConfig {
		return PluginConfig{Revision: "aaaaaaaaaaaa", Sections: Sections(pluginID, nil, []byte(`{}`))}
	}
	var head int64
	if err := fixture.store.DB().QueryRow("SELECT COALESCE(MAX(sequence),0) FROM durable_events").Scan(&head); err != nil {
		t.Fatal(err)
	}
	current, err := fixture.repository.ServiceContext(ctx, bootstrap.Issued.Handle)
	if err != nil || current.Config == nil || current.Config.Sequence != head || head == 0 {
		t.Fatalf("context sequence = %+v, head %d, %v", current.Config, head, err)
	}
}
