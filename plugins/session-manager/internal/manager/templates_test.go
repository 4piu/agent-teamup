package manager

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

func templatesContext(revision, templates string) teamup.ServiceContext {
	sections := map[string]json.RawMessage{}
	if templates != "" {
		sections["templates"] = json.RawMessage(templates)
	}
	return teamup.ServiceContext{ServiceID: "svc_00000000000000000000000000", EnablementRevision: 1,
		Config: &teamup.PluginConfig{Revision: revision, Sections: sections}}
}

func templateModel(t *testing.T, manager *NativeManager, template string) (string, error) {
	t.Helper()
	profile, _, err := manager.selectedSpawn(operations.SpawnInput{HarnessID: "codex", ProfileID: template})
	return profile.Model, err
}

// A template change reaches the next Create; the manager keeps the previous
// templates when a new set can't be used, and a revision it already holds
// costs nothing.
func TestTemplatesFollowTheRoomAtEachCreate(t *testing.T) {
	ctx := context.Background()
	manager, _, _ := nativeManagerFixture(t)
	client := &fakeServiceContextClient{value: templatesContext("aaaaaaaaaaaa", `{"fast":{"adapter":"codex-app-server","model":"gpt-x","reasoning_effort":"low"}}`)}
	manager.SetServiceContextClient(client)
	if _, err := templateModel(t, manager, "fast"); err == nil {
		t.Fatal("a template the room has not served yet was selectable")
	}
	if err := manager.refreshTemplates(ctx); err != nil {
		t.Fatal(err)
	}
	if model, err := templateModel(t, manager, "fast"); err != nil || model != "gpt-x" {
		t.Fatalf("after the first refresh: %q %v", model, err)
	}
	if _, err := templateModel(t, manager, "default"); err == nil {
		t.Fatal("a template the room no longer lists is still selectable")
	}

	client.mu.Lock()
	client.value = templatesContext("bbbbbbbbbbbb", `{"fast":{"adapter":"codex-app-server","model":"gpt-y","reasoning_effort":"low"}}`)
	client.mu.Unlock()
	if err := manager.refreshTemplates(ctx); err != nil {
		t.Fatal(err)
	}
	if model, _ := templateModel(t, manager, "fast"); model != "gpt-y" {
		t.Fatalf("the next Create did not see the new template: %q", model)
	}

	client.mu.Lock()
	client.value = templatesContext("cccccccccccc", `{"fast":{"adapter":"codex-app-server","model":"gpt-z","bogus":true}}`)
	client.mu.Unlock()
	if err := manager.refreshTemplates(ctx); err == nil {
		t.Fatal("an unusable template set was accepted")
	}
	if model, _ := templateModel(t, manager, "fast"); model != "gpt-y" {
		t.Fatalf("an unusable set replaced the previous templates: %q", model)
	}

	client.setError(context.DeadlineExceeded)
	if err := manager.refreshTemplates(ctx); err == nil {
		t.Fatal("an unreachable room was not reported")
	}
	if model, _ := templateModel(t, manager, "fast"); model != "gpt-y" {
		t.Fatalf("an unreachable room dropped the templates: %q", model)
	}
}

// With no room configuration to offer, the manager keeps the templates it was started with.
func TestTemplatesStayWhenTheRoomOffersNoConfig(t *testing.T) {
	manager, _, _ := nativeManagerFixture(t)
	manager.SetServiceContextClient(&fakeServiceContextClient{value: teamup.ServiceContext{ServiceID: "svc_00000000000000000000000000", EnablementRevision: 1}})
	if err := manager.refreshTemplates(context.Background()); err != nil {
		t.Fatal(err)
	}
	if model, err := templateModel(t, manager, "default"); err != nil || model != "fixture-model" {
		t.Fatalf("%q %v", model, err)
	}
}
