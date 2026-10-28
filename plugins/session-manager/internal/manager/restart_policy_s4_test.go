package manager

import (
	"encoding/json"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

func TestInitializeServiceContextThreeHostPolicies(t *testing.T) {
	for _, policy := range []string{"on", "off", "last_state"} {
		t.Run(policy, func(t *testing.T) {
			binding, state, manager, current := clearedBindingAfterServerStop(t, "host-policy-"+policy)
			baseline := store.ServiceContext{ServiceID: current.ServiceID, EnablementRevision: current.EnablementRevision, IntentionalStopCount: current.IntentionalStopCount}
			if _, err := state.PromoteForServerStart(authorizedContext(), baseline); err != nil {
				t.Fatal(err)
			}
			configured, err := manager.config.WithSections(nil, json.RawMessage(`{"restart_policy":{"default":"`+policy+`"}}`))
			if err != nil {
				t.Fatal(err)
			}
			manager.config = configured
			current.LaunchPurpose = "server_start"
			manager.SetServiceContextClient(&fakeServiceContextClient{value: current})
			if err = manager.InitializeServiceContext(authorizedContext()); err != nil {
				t.Fatal(err)
			}
			got, err := state.Get(authorizedContext(), binding.ID)
			if err != nil || got.DesiredRunning != (policy != "off") {
				t.Fatalf("policy %s: desired_running=%t, %v", policy, got.DesiredRunning, err)
			}
			if _, err = state.PromoteForServerStart(authorizedContext(), baseline); err != nil {
				t.Fatal(err)
			}
			if _, err = manager.refreshServiceContext(authorizedContext()); err != nil {
				t.Fatal(err)
			}
			got, err = state.Get(authorizedContext(), binding.ID)
			if err != nil || !got.DesiredRunning {
				t.Fatalf("refresh overwrote later manual intent: %+v, %v", got, err)
			}
		})
	}
}
