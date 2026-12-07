package hostservice

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

type limitAdapter struct {
	serviceApp
	caps   adapter.Capabilities
	folder string
}

func (*limitAdapter) ID() string { return config.CodexAdapterID }
func (a *limitAdapter) Capabilities(context.Context) (adapter.Capabilities, error) {
	return a.caps, nil
}
func (a *limitAdapter) Adopt(_ context.Context, id string) (adapter.Subject, string, error) {
	return adapter.Subject{Namespace: "codex", Value: id}, a.folder, nil
}
func TestReserveValidatesAndStoresDesiredAutocompactPerAdapter(t *testing.T) {
	app := &limitAdapter{folder: t.TempDir(), caps: adapter.Capabilities{Models: []adapter.ModelChoice{{Model: "requested"}}, Autocompact: &adapter.AutocompactRange{Min: 100000, Max: 1000000}}}
	factories := map[string]Factory{config.CodexAdapterID: func() adapter.Adapter { return app }}
	d := &config.Document{Profiles: map[string]config.Profile{"template": {Adapter: config.CodexAdapterID}}, Templates: map[string]json.RawMessage{"template": json.RawMessage(`{"adapter":"codex-app-server"}`)}}
	for _, kind := range []string{"create", "add_existing"} {
		args, _ := json.Marshal(map[string]any{"host": "host", "template": "template", "folder": app.folder, "model": "requested", "effort": nil, "conversation": "thread", "autocompact": 150000})
		w, err := reserveWorker(context.Background(), teamup.HostCommand{ID: "cmd", MemberID: "member", Kind: kind, Args: args}, d, factories, "host")
		if err != nil || w.Autocompact == nil || *w.Autocompact != 150000 || w.Adapter != config.CodexAdapterID {
			t.Fatal(w, err)
		}
	}
	args := json.RawMessage(`{"host":"host","template":"template","autocompact":99999}`)
	_, err := reserveWorker(context.Background(), teamup.HostCommand{Kind: "create", Args: args}, d, factories, "host")
	if err == nil || err.Error() != "The auto-compact limit for Codex must be between 100000 and 1000000 tokens." {
		t.Fatal(err)
	}
	app.caps.Autocompact = nil
	_, err = reserveWorker(context.Background(), teamup.HostCommand{Kind: "create", Args: args}, d, factories, "host")
	if err == nil || err.Error() != "Codex doesn't let Teamup set when it compacts." {
		t.Fatal(err)
	}
}
func TestAdapterCapabilityProjection(t *testing.T) {
	c := capabilityReport(config.CodexAdapterID, adapter.Capabilities{Compact: true, AbortTurn: true, ChangeModel: true, Autocompact: &adapter.AutocompactRange{Min: 100000, Max: 1000000}})
	if c.Adapter != config.CodexAdapterID || !c.Capabilities.Compact || !c.Capabilities.StopTask || !c.Capabilities.ChangeModel || c.Autocompact == nil || c.Autocompact.Min != 100000 || c.Autocompact.Max != 1000000 {
		t.Fatal(c)
	}
	c = capabilityReport(config.ClaudeAdapterID, adapter.Capabilities{ChangeModel: true})
	data, _ := json.Marshal(c)
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(data, &fields)
	if c.Capabilities.Compact || c.Capabilities.StopTask || !c.Capabilities.ChangeModel || fields["autocompact"] != nil || fields["capabilities"] == nil {
		t.Fatal(string(data))
	}
}
