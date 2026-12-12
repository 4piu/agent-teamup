package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/configprovider"
	"github.com/4piu/agent-teamup/internal/session"
)

// providerConfig serves the routes from a real provider over a temp folder.
type providerConfig struct{ provider *configprovider.Provider }

func (c providerConfig) Document(_ context.Context, memberID string) ConfigDocument {
	document := ConfigDocument{Revision: c.provider.Current().Revision, Entries: []ConfigEntry{}, Plugins: map[string]json.RawMessage{}}
	for _, e := range c.provider.Entries() {
		document.Entries = append(document.Entries, ConfigEntry{Key: e.Key, Saved: e.Saved, Running: e.Running, Default: e.Default,
			StartOnly: e.StartOnly, Pending: e.Pending, Meaning: e.Meaning,
			Label: e.Label, Group: e.Group, Unit: e.Unit, Minimum: e.Minimum, Maximum: e.Maximum, NeverValue: e.Never})
	}
	if memberID == "" {
		edited := c.provider.FilesEdited()
		document.FilesEdited = &edited
	}
	return document
}
func (c providerConfig) Reload(context.Context) configprovider.Result { return c.provider.Reload() }
func (c providerConfig) Write(_ context.Context, section, revision string, values map[string]json.RawMessage) (configprovider.Change, []configprovider.Problem, error) {
	return c.provider.WriteSection(section, revision, values)
}

func newConfigFixture(t *testing.T) (mailboxAPIFixture, string) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "config")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "settings.json"), []byte(`{"format_version":2}`), 0o600); err != nil {
		t.Fatal(err)
	}
	provider, problems := configprovider.Open(root, configprovider.Options{})
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	f := newMailboxAPIFixture(t)
	f.api.server.config = providerConfig{provider: provider}
	return f, root
}

func TestConfigRoutesReadWriteAndReload(t *testing.T) {
	fixture, root := newConfigFixture(t)
	api, operator := fixture.api, fixture.operator
	got := api.request(http.MethodGet, "/v1/config", "", operator, nil)
	if got.Code != http.StatusOK {
		t.Fatalf("get=%d %s", got.Code, got.Body)
	}
	assertContractSchema(t, "/components/schemas/ConfigDocument", got.Body.Bytes())
	var document ConfigDocument
	decodeResponse(t, got, &document)
	if len(document.Revision) != 12 || len(document.Entries) < 20 {
		t.Fatalf("document=%+v", document)
	}

	put := api.request(http.MethodPut, "/v1/config/settings", `{"expected_revision":"`+document.Revision+`","values":{"excerpt_bytes":300,"normal_delay_ms":1000}}`, operator, nil)
	if put.Code != http.StatusOK {
		t.Fatalf("put=%d %s", put.Code, put.Body)
	}
	assertContractSchema(t, "/components/schemas/ConfigWriteResult", put.Body.Bytes())

	// A second writer holding the old revision is stale.
	stale := api.request(http.MethodPut, "/v1/config/settings", `{"expected_revision":"`+document.Revision+`","values":{"excerpt_bytes":400}}`, operator, nil)
	if stale.Code != http.StatusConflict || !strings.Contains(stale.Body.String(), "The configuration changed. Reload it and try again.") || !strings.Contains(stale.Body.String(), "config_stale") {
		t.Fatalf("stale=%d %s", stale.Code, stale.Body)
	}
	assertContractSchema(t, "/components/schemas/Error", stale.Body.Bytes())

	// An invalid multi-key write names the key and changes nothing.
	current := api.request(http.MethodGet, "/v1/config", "", operator, nil)
	decodeResponse(t, current, &document)
	invalid := api.request(http.MethodPut, "/v1/config/settings", `{"expected_revision":"`+document.Revision+`","values":{"excerpt_bytes":500,"max_amendments":9999}}`, operator, nil)
	if invalid.Code != http.StatusUnprocessableEntity || !strings.Contains(invalid.Body.String(), "settings.json: max_amendments: was removed; nothing uses it any more; delete the key") {
		t.Fatalf("invalid=%d %s", invalid.Code, invalid.Body)
	}
	assertContractSchema(t, "/components/schemas/ConfigInvalid", invalid.Body.Bytes())

	// A hand edit that is not reloaded refuses the write, with the exact text.
	if err := os.WriteFile(filepath.Join(root, "settings.json"), []byte(`{"format_version":2,"excerpt_bytes":777}`), 0o600); err != nil {
		t.Fatal(err)
	}
	edited := api.request(http.MethodPut, "/v1/config/settings", `{"expected_revision":"`+document.Revision+`","values":{"normal_delay_ms":5}}`, operator, nil)
	if edited.Code != http.StatusConflict || !strings.Contains(edited.Body.String(), "The configuration files were edited. Run teamup config reload first.") {
		t.Fatalf("edited=%d %s", edited.Code, edited.Body)
	}

	reload := api.request(http.MethodPost, "/v1/config:reload", "", operator, nil)
	assertContractSchema(t, "/components/schemas/ConfigReloadResult", reload.Body.Bytes())
	var result ConfigReloadResult
	decodeResponse(t, reload, &result)
	if result.Outcome != "applied" || len(result.Lines) == 0 {
		t.Fatalf("reload=%+v", result)
	}
	again := api.request(http.MethodPost, "/v1/config:reload", "", operator, nil)
	decodeResponse(t, again, &result)
	if result.Outcome != "unchanged" {
		t.Fatalf("second reload=%+v", result)
	}
	if err := os.WriteFile(filepath.Join(root, "settings.json"), []byte(`{"format_version":2,"excerpt_bytes":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	refused := api.request(http.MethodPost, "/v1/config:reload", "", operator, nil)
	decodeResponse(t, refused, &result)
	if result.Outcome != "refused" || len(result.Problems) != 1 || !strings.HasPrefix(result.Problems[0], "settings.json: excerpt_bytes:") {
		t.Fatalf("refused=%+v", result)
	}
}

func TestConfigWritesAndReloadAreOperatorOnlyAndRoutesAbsentWhenUnconfigured(t *testing.T) {
	fixture, _ := newConfigFixture(t)
	api, operator := fixture.api, fixture.operator
	f := newMailboxAPIFixture(t)
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodPost, "/v1/config:reload", ""},
		{http.MethodPut, "/v1/config/settings", `{"expected_revision":"x","values":{}}`},
	} {
		if r := api.request(tc.method, tc.path, tc.body, fixture.agentHandle, nil); r.Code != http.StatusForbidden && r.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s by an agent=%d %s", tc.method, tc.path, r.Code, r.Body)
		}
		if r := f.api.request(tc.method, tc.path, tc.body, f.operator, nil); r.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s %s unconfigured=%d %s", tc.method, tc.path, r.Code, r.Body)
		}
	}
	for _, old := range []string{"/v1/project/settings", "/v1/project/limits", "/v1/project/agents-after-server-restart", "/v1/room/settings"} {
		if r := api.request(http.MethodGet, old, "", operator, nil); r.Code != http.StatusNotFound && r.Code != http.StatusMethodNotAllowed {
			t.Fatalf("removed route %s answers %d", old, r.Code)
		}
	}
	_ = chat.ErrForbidden
	_ = session.RoleOperator
}

// A removed setting is invalid input at the HTTP boundary.
func TestSettingsWriteRefusesRemovedKeys(t *testing.T) {
	fixture, _ := newConfigFixture(t)
	var document ConfigDocument
	decodeResponse(t, fixture.api.request(http.MethodGet, "/v1/config", "", fixture.operator, nil), &document)
	for _, key := range []string{"wake_retry_min_ms", "wake_retry_max_ms", "wake_inbox_bytes", "amend_ms", "max_amendments"} {
		t.Run(key, func(t *testing.T) {
			result := fixture.api.request(http.MethodPut, "/v1/config/settings", `{"expected_revision":"`+document.Revision+`","values":{"`+key+`":1}}`, fixture.operator, nil)
			if result.Code != http.StatusUnprocessableEntity || !strings.Contains(result.Body.String(), `"code":"config_invalid"`) || !strings.Contains(result.Body.String(), "settings.json: "+key+": "+configprovider.RemovedKeys[key]) {
				t.Fatalf("status=%d body=%s", result.Code, result.Body)
			}
		})
	}
}

// File changes are visible on every folder read without a reload.
func TestSetreloadFilesEdited(t *testing.T) {
	f, root := newConfigFixture(t)
	check := func(want bool) {
		t.Helper()
		for _, handle := range []string{f.operator, f.agentHandle} {
			got := f.api.request(http.MethodGet, "/v1/config", "", handle, nil)
			if got.Code != http.StatusOK {
				t.Fatalf("read: %d %s", got.Code, got.Body)
			}
			var fields map[string]json.RawMessage
			decodeResponse(t, got, &fields)
			raw, present := fields["files_edited"]
			if handle == f.agentHandle {
				if present {
					t.Fatalf("agent received files_edited: %s", got.Body)
				}
			} else if !present || string(raw) != fmt.Sprint(want) {
				t.Fatalf("files_edited want %v: %s", want, got.Body)
			}
		}
	}
	write := func(name, data string) {
		t.Helper()
		full := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	reload := func(want string) {
		t.Helper()
		got := f.api.request(http.MethodPost, "/v1/config:reload", "", f.operator, nil)
		var result ConfigReloadResult
		decodeResponse(t, got, &result)
		if result.Outcome != want {
			t.Fatalf("reload: %+v", result)
		}
	}
	check(false)
	write("settings.json", `{"format_version":2,"excerpt_bytes":777}`)
	check(true)
	reload("applied")
	check(false)
	write("instructions/room.md", `A room instruction`)
	check(true)
	reload("applied")
	check(false)
	if err := os.Remove(filepath.Join(root, "instructions/room.md")); err != nil {
		t.Fatal(err)
	}
	check(true)
	reload("applied")
	check(false)
	write("settings.json", `{`)
	check(true)
	reload("refused")
	check(true)
}

func TestUsageWarningRoomEntryAppliesLive(t *testing.T) {
	fixture, _ := newConfigFixture(t)
	read := func() ConfigDocument {
		t.Helper()
		response := fixture.api.request(http.MethodGet, "/v1/config", "", fixture.operator, nil)
		if response.Code != http.StatusOK {
			t.Fatalf("get: %d %s", response.Code, response.Body)
		}
		var document ConfigDocument
		decodeResponse(t, response, &document)
		return document
	}
	before := read()
	response := fixture.api.request(http.MethodPut, "/v1/config/settings", `{"expected_revision":"`+before.Revision+`","values":{"usage_warn_percent":90}}`, fixture.operator, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("put: %d %s", response.Code, response.Body)
	}
	for _, entry := range read().Entries {
		if entry.Key == "usage_warn_percent" {
			if fmt.Sprint(entry.Running) != "90" || fmt.Sprint(entry.Default) != "80" || entry.StartOnly {
				t.Fatalf("entry: %+v", entry)
			}
			return
		}
	}
	t.Fatal("missing usage warning setting")
}

func TestConfigReloadReportsTheIgnoredPluginFolderEvenWithoutChanges(t *testing.T) {
	fixture, root := newConfigFixture(t)
	legacy := filepath.Join(root, "plugins")
	if err := os.Mkdir(legacy, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacy, "x.json"), []byte(`{"value":1}`), 0o600); err != nil {
		t.Fatal(err)
	}

	const notice = "config/plugins/: no longer read; move x.json to plugin.x.json"
	for range 2 {
		response := fixture.api.request(http.MethodPost, "/v1/config:reload", "", fixture.operator, nil)
		if response.Code != http.StatusOK {
			t.Fatalf("reload: %d %s", response.Code, response.Body)
		}
		var result ConfigReloadResult
		decodeResponse(t, response, &result)
		if result.Outcome != "unchanged" || len(result.Problems) != 0 || len(result.Lines) != 1 || result.Lines[0] != notice {
			t.Fatalf("reload: %+v", result)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "settings.json"), []byte(`{"format_version":2,"excerpt_bytes":300}`), 0o600); err != nil {
		t.Fatal(err)
	}
	response := fixture.api.request(http.MethodPost, "/v1/config:reload", "", fixture.operator, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("reload: %d %s", response.Code, response.Body)
	}
	var applied ConfigReloadResult
	decodeResponse(t, response, &applied)
	if applied.Outcome != "applied" || len(applied.Problems) != 0 || !slices.Contains(applied.Lines, notice) {
		t.Fatalf("reload after settings edit: %+v", applied)
	}
}
