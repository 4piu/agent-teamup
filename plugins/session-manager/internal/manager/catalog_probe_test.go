package manager

import (
	"context"
	"errors"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
)

func TestCatalogProbeWritesAheadAndCannotCreateOrResume(t *testing.T) {
	for _, route := range []string{"codex", "opencode"} {
		t.Run(route, func(t *testing.T) {
			ctx := context.Background()
			m, profile, _, hook := registrationRouteFixture(t, route)
			var id string
			hook(func(any) {
				probes, err := m.store.ListAttemptedProbes(ctx)
				if err != nil || len(probes) != 1 || probes[0].ProcessEvidence != nil {
					t.Fatalf("probe launched before write-ahead: %+v %v", probes, err)
				}
				id = probes[0].ID
			})
			var probe any
			if route == "codex" {
				p, finish, err := launchCatalogProbe(ctx, m, m.config.Profiles[profile], m.runtime.LaunchProbe)
				if err != nil {
					t.Fatal(err)
				}
				probe = p
				finish()
			} else {
				p, finish, err := launchCatalogProbe(ctx, m, m.config.Profiles[profile], m.openCodeRuntime.LaunchProbe)
				if err != nil {
					t.Fatal(err)
				}
				probe = p
				finish()
			}
			if _, ok := probe.(CodexController); ok {
				t.Fatal("catalog probe exposed a Codex worker")
			}
			if _, ok := probe.(OpenCodeController); ok {
				t.Fatal("catalog probe exposed an OpenCode worker")
			}
			p, err := m.store.ProbeAttempt(ctx, id)
			if err != nil || p.State != "closed" || p.ProcessEvidence == nil {
				t.Fatalf("probe close lacks exact absence: %+v %v", p, err)
			}
			if bindings, _, err := m.store.List(ctx, "", 10); err != nil || len(bindings) != 0 {
				t.Fatalf("probe invented binding: %+v %v", bindings, err)
			}
		})
	}
}

func TestCatalogProbeMissingHandleKeepsDurableObligation(t *testing.T) {
	ctx := context.Background()
	m, _, _ := nativeManagerFixture(t)
	want := errors.New("start response lost")
	_, finish, err := launchCatalogProbe(ctx, m, config.Profile{Adapter: config.CodexAdapterID}, func(context.Context, config.Profile) (CodexCatalogProbe, error) { return nil, want })
	if !errors.Is(err, want) {
		t.Fatal(err)
	}
	probes, err := m.store.ListAttemptedProbes(ctx)
	if err != nil || len(probes) != 1 {
		t.Fatalf("missing handle lost attempt: %+v %v", probes, err)
	}
	finish()
	p, err := m.store.ProbeAttempt(ctx, probes[0].ID)
	if err != nil || p.State != "unresolved" {
		t.Fatalf("missing handle inferred exit: %+v %v", p, err)
	}
}
