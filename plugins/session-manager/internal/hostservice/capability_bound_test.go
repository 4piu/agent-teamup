package hostservice

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
	"testing"
	"time"
)

type boundedReserveAdapter struct {
	limitAdapter
	t *testing.T
}

func (a *boundedReserveAdapter) Capabilities(ctx context.Context) (adapter.Capabilities, error) {
	if d, ok := ctx.Deadline(); !ok || time.Until(d) > 15*time.Second {
		a.t.Errorf("real reservation path passes native capability lookup an unbounded context: deadline=%v present=%v", d, ok)
	}
	return a.limitAdapter.Capabilities(ctx)
}
func TestReserveBoundsCapabilityRead(t *testing.T) {
	a := &boundedReserveAdapter{t: t}
	a.folder = t.TempDir()
	a.caps = adapter.Capabilities{Models: []adapter.ModelChoice{{Model: "requested"}}, Autocompact: &adapter.AutocompactRange{Min: 100000, Max: 1000000}}
	d := &config.Document{Profiles: map[string]config.Profile{"template": {Adapter: config.CodexAdapterID}}, Templates: map[string]json.RawMessage{"template": json.RawMessage(`{"adapter":"codex-app-server"}`)}}
	args, _ := json.Marshal(map[string]any{"host": "host", "template": "template", "adapter": config.CodexAdapterID, "conversation": "thread", "autocompact": "auto"})
	_, err := reserveWorker(context.Background(), teamup.HostCommand{ID: "cmd", MemberID: "member", Kind: "add_existing", Args: args}, d, map[string]Factory{config.CodexAdapterID: func() adapter.Adapter { return a }}, "host")
	if err != nil {
		t.Fatal(err)
	}
}

type stalledReserveAdapter struct{ limitAdapter }

func (a *stalledReserveAdapter) Capabilities(ctx context.Context) (adapter.Capabilities, error) {
	if _, ok := ctx.Deadline(); !ok {
		return adapter.Capabilities{}, fmt.Errorf("reservation supplied no deadline")
	}
	<-ctx.Done()
	return adapter.Capabilities{}, ctx.Err()
}
func TestReserveCapabilityReaderExpires(t *testing.T) {
	a := &stalledReserveAdapter{}
	d := &config.Document{Profiles: map[string]config.Profile{"template": {Adapter: config.CodexAdapterID}}}
	c := teamup.HostCommand{Kind: "add_existing", Args: json.RawMessage(`{"host":"host","template":"template","adapter":"codex-app-server","conversation":"thread","autocompact":"auto"}`)}
	started := time.Now()
	_, err := reserveWorker(context.Background(), c, d, map[string]Factory{config.CodexAdapterID: func() adapter.Adapter { return a }}, "host")
	if err == nil || err.Error() != "Codex isn't available because its models couldn't be read." {
		t.Fatalf("stalled reader: %v", err)
	}
	if elapsed := time.Since(started); elapsed > 17*time.Second {
		t.Fatalf("read exceeded bound: %s", elapsed)
	}
}

func TestReserveRefusesUnavailableModelCatalog(t *testing.T) {
	for _, kind := range []string{"create", "add_existing"} {
		t.Run(kind, func(t *testing.T) {
			for _, tc := range []struct {
				name string
				err  error
				want string
			}{
				{"signed out", fmt.Errorf("native probe: %w", adapter.ErrSignedOut), "Codex isn't signed in. Sign in to Codex, then try again."},
				{"other failure", errors.New("native failure"), "Codex isn't available because its models couldn't be read."},
			} {
				t.Run(tc.name, func(t *testing.T) {
					app := &availabilityApp{id: config.CodexAdapterID, err: tc.err}
					doc := &config.Document{Profiles: map[string]config.Profile{"template": {Adapter: app.id}}}
					cmd := teamup.HostCommand{Kind: kind, Args: json.RawMessage(`{"host":"host","template":"template","adapter":"codex-app-server"}`)}
					_, err := reserveWorker(context.Background(), cmd, doc, map[string]Factory{app.id: func() adapter.Adapter { return app }}, "host")
					if err == nil || err.Error() != tc.want {
						t.Fatalf("got %v, want %q", err, tc.want)
					}
				})
			}
		})
	}
}
