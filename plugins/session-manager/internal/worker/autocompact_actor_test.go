package worker

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

type limitApp struct{ actorApp }

func (*limitApp) Capabilities(context.Context) (adapter.Capabilities, error) {
	return adapter.Capabilities{ChangeModel: true, Autocompact: &adapter.AutocompactRange{Min: 100000, Max: 1000000}}, nil
}

func TestChangeAutocompactPreservesRunningLimitAndReplaysOutcome(t *testing.T) {
	w := sampleWorker()
	w.State, w.RunSwitch, w.SubState = "running", "run", stringPtr("busy")
	w.LaunchNonce = stringPtr("old-nonce")
	w.Autocompact, w.LaunchAutocompact = int64ptr(150000), int64ptr(150000)
	s, _ := openActorStore(t)
	if err := s.save(context.Background(), &w, nil); err != nil {
		t.Fatal(err)
	}
	app, room := &limitApp{}, &actorRoom{}
	a, err := NewActor(context.Background(), s, w.MemberID, app, room, ActorOptions{AppName: "Codex"})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	mustEvent(t, a, ActorEvent{CapabilityReport: &teamup.AdapterCapabilities{Adapter: w.Adapter, Autocompact: &teamup.AutocompactRange{Min: 100000, Max: 1000000}}})
	c := cmd("limit-change", "change_autocompact")
	c.Args = json.RawMessage(`{"autocompact":200000}`)
	v := mustEvent(t, a, ActorEvent{Command: &c})
	if *v.Worker.Autocompact != 200000 || *v.Worker.LaunchAutocompact != 150000 || v.Worker.State != "running" || value(v.Worker.SubState) != "busy" {
		t.Fatalf("changed launch: %+v", v.Worker)
	}
	if app.stops != 0 || app.creates != 0 {
		t.Fatal("setting restarted the app")
	}
	room.mu.Lock()
	result := room.results[c.ID]
	room.mu.Unlock()
	if result.Outcome != "done" || result.Text != "Applies when the worker next starts." {
		t.Fatalf("%+v", result)
	}
	// A replay with changed input must return the durable first outcome.
	c.Args = json.RawMessage(`{"autocompact":"auto"}`)
	v = mustEvent(t, a, ActorEvent{Command: &c})
	if *v.Worker.Autocompact != 200000 {
		t.Fatal("replay reapplied a setting")
	}
}

func TestAutocompactStateAdmission(t *testing.T) {
	for _, row := range []struct{ state, sub, reason string }{{"starting", "", ""}, {"recovering", "", ""}, {"stopped", "", ""}, {"needs_you", "", "auth_required"}, {"running", "idle", ""}, {"running", "busy", ""}} {
		if text, err := commandRefusal(row.state, row.sub, row.reason, "change_autocompact"); err != nil || text != "" {
			t.Fatalf("%+v: %s %v", row, text, err)
		}
	}
	if text, err := commandRefusal("removed", "", "", "change_autocompact"); err != nil || text != "The worker was removed." {
		t.Fatal(text, err)
	}
}
