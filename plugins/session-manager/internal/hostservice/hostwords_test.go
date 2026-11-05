package hostservice

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

// A-5 (H-4): each refusal reads exactly as the spec words it.
func TestHostWordsRefusals(t *testing.T) {
	app := &limitAdapter{folder: t.TempDir(), caps: adapter.Capabilities{Models: []adapter.ModelChoice{{Model: "requested"}}, Autocompact: &adapter.AutocompactRange{Min: 100000, Max: 1000000}}}
	factories := map[string]Factory{config.CodexAdapterID: func() adapter.Adapter { return app }}
	d := &config.Document{Profiles: map[string]config.Profile{"template": {Adapter: config.CodexAdapterID}, "other": {Adapter: "no-such-app"}}, Templates: map[string]json.RawMessage{"template": json.RawMessage(`{"adapter":"codex-app-server"}`)}}
	for _, row := range []struct {
		name, kind, args, want string
	}{
		{"unknown app", "create", `{"host":"host","template":"other"}`, "This host can't run that app."},
		{"missing folder", "create", `{"host":"host","template":"template","folder":"/no/such/folder","model":"requested","effort":null,"autocompact":"auto"}`, "The folder /no/such/folder doesn't exist on Teamup Session Manager."},
		{"bad auto-compact", "create", `{"host":"host","template":"template","autocompact":"soon"}`, "The auto-compact limit must be the app's default or a whole number of tokens."},
		{"bad auto-compact fraction", "create", `{"host":"host","template":"template","autocompact":1.5}`, "The auto-compact limit must be the app's default or a whole number of tokens."},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, err := reserveWorker(context.Background(), teamup.HostCommand{Kind: row.kind, Args: json.RawMessage(row.args)}, d, factories, "host")
			if err == nil || err.Error() != row.want {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

// The host's name in a refusal is the one GET /v1/hosts shows: the manifest's.
func TestHostWordsDisplayNameMatchesManifest(t *testing.T) {
	data, err := os.ReadFile("../../manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		DisplayName string `json:"display_name"`
	}
	if err = json.Unmarshal(data, &document); err != nil || document.DisplayName != hostDisplayName {
		t.Fatalf("manifest display name %q, host %q, %v", document.DisplayName, hostDisplayName, err)
	}
}
