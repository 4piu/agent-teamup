package manager

import (
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/processfacts"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

func TestProcessScanLifecycleEligibility(t *testing.T) {
	for _, tc := range []struct {
		name    string
		binding store.Binding
		want    bool
	}{
		{"idle", store.Binding{BindingState: "managed", TurnState: "idle", ControllerState: "ready"}, true},
		{"root gone", store.Binding{BindingState: "managed", TurnState: "idle", ControllerState: "none"}, true},
		{"paused root gone", store.Binding{BindingState: "managed", TurnState: "idle", ControllerState: "none", PauseState: "paused"}, true},
		{"busy", store.Binding{BindingState: "managed", TurnState: "working", ControllerState: "ready"}, false},
		{"unknown turn with ready controller", store.Binding{BindingState: "managed", TurnState: "unknown", ControllerState: "ready"}, false},
		{"unknown turn with no controller", store.Binding{BindingState: "managed", TurnState: "unknown", ControllerState: "none"}, false},
		{"controller starting", store.Binding{BindingState: "managed", TurnState: "idle", ControllerState: "starting"}, false},
		{"controller stopping", store.Binding{BindingState: "managed", TurnState: "idle", ControllerState: "stopping"}, false},
		{"controller unknown", store.Binding{BindingState: "managed", TurnState: "idle", ControllerState: "unknown"}, false},
		{"creating", store.Binding{BindingState: "creating", TurnState: "idle", ControllerState: "none"}, false},
		{"failed", store.Binding{BindingState: "failed", TurnState: "idle", ControllerState: "none"}, false},
		{"removing", store.Binding{BindingState: "removing", TurnState: "idle", ControllerState: "none"}, false},
		{"removed", store.Binding{BindingState: "removed", TurnState: "idle", ControllerState: "none"}, false},
	} {
		if got := processScanEligible(tc.binding); got != tc.want {
			t.Errorf("%s eligible=%v", tc.name, got)
		}
	}
}

func TestProcessSnapshotsAreEvictedAcrossIneligibleTransitions(t *testing.T) {
	transitions := []store.Binding{{ID: "b", BindingState: "managed", TurnState: "working", ControllerState: "ready"}, {ID: "b", BindingState: "managed", TurnState: "unknown", ControllerState: "ready"}, {ID: "b", BindingState: "managed", TurnState: "idle", ControllerState: "stopping"}, {ID: "b", BindingState: "removing", TurnState: "idle", ControllerState: "none"}, {ID: "b", BindingState: "removed", TurnState: "idle", ControllerState: "none"}}
	for _, transition := range transitions {
		service := &ProcessService{cache: processfacts.NewCache()}
		service.cache.Put(map[string]processfacts.Snapshot{"b": {ScanID: "stale", ScannedAt: time.Now().Format(time.RFC3339Nano)}})
		if service.cachedEligible(transition) {
			t.Fatalf("transition remained eligible: %+v", transition)
		}
		if _, ok := service.cache.Get("b"); ok {
			t.Fatalf("stale snapshot survived: %+v", transition)
		}
	}
}

func TestBindingEnvironmentPinsFreshMarker(t *testing.T) {
	got := bindingEnvironment([]string{"A=1", processfacts.BindingEnvironment + "=stale", "B=2"}, "bnd_fresh")
	if strings.Join(got, "|") != "A=1|B=2|"+processfacts.BindingEnvironment+"=bnd_fresh" {
		t.Fatalf("environment=%v", got)
	}
}

func TestManagedLaunchesPinBindingAndNonManagedLaunchesDoNot(t *testing.T) {
	base := []string{"A=1", processfacts.BindingEnvironment + "=stale"}
	adapters := []struct {
		name        string
		environment func(string) []string
	}{
		{"codex", (&LocalCodexRuntime{environment: base}).launchEnvironment},
		{"claude", (&LocalClaudeRuntime{environment: base}).launchEnvironment},
		{"copilot", (&LocalCopilotRuntime{environment: base}).launchEnvironment},
		{"opencode", (&LocalOpenCodeRuntime{environment: base}).launchEnvironment},
	}
	for _, adapter := range adapters {
		t.Run(adapter.name, func(t *testing.T) {
			managed := strings.Join(adapter.environment(testBinding), "|")
			if !strings.Contains(managed, processfacts.BindingEnvironment+"="+testBinding) || strings.Contains(managed, "=stale") {
				t.Fatalf("managed environment=%s", managed)
			}
			probe := strings.Join(adapter.environment(""), "|")
			if strings.Contains(probe, processfacts.BindingEnvironment+"=") {
				t.Fatalf("probe/inspection inherited marker: %s", probe)
			}
		})
	}
}

func TestProcessTargetUsesSnapshotVersionForNamedAndDirectProfiles(t *testing.T) {
	for _, tc := range []struct{ name, adapter, version string }{
		{name: "named copilot", adapter: config.CopilotAdapterID, version: "1.0.95"},
		{name: "direct codex", adapter: config.CodexAdapterID, version: "0.162.1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshot, err := encodeProfileSnapshot(config.Profile{Adapter: tc.adapter, SupportedVersion: tc.version}, "")
			if err != nil {
				t.Fatal(err)
			}
			target := processTarget(store.Binding{ID: testBinding, AdapterID: tc.adapter, AdapterVersion: managedAdapterVersion, ProfileSnapshot: snapshot}, "/workspace")
			if target.Version != tc.version || target.Workspace != "/workspace" || target.Adapter != tc.adapter {
				t.Fatalf("target=%+v", target)
			}
		})
	}
}

func TestProcessServicePublishesConfiguredStaleThreshold(t *testing.T) {
	service := NewProcessService(nil, "/workspace", processfacts.Baselines{}, 47*time.Second, 0, 0)
	if service.staleAfterSeconds != 94 {
		t.Fatalf("stale threshold=%d, want 94", service.staleAfterSeconds)
	}
}
