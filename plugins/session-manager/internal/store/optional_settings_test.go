package store

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

func TestEnrollOptionalSettingsDoNotGateExactLifecycleProof(t *testing.T) {
	for _, adapter := range []struct{ id, namespace string }{
		{"codex-app-server", "codex"}, {"claude-stream-json", "claude"}, {"copilot-acp", "copilot"}, {"opencode-service", "opencode"},
		{"cursor-acp", "cursor"}, {"grok-build-acp", "grok"}, {"kimi-code-acp", "kimi"}, {"qwen-code-acp", "qwen"},
	} {
		t.Run(adapter.namespace, func(t *testing.T) {
			s := testStore(t, testProjectID)
			sandbox := "danger-full-access"
			profile, err := json.Marshal(map[string]string{"adapter": adapter.id, "sandbox": sandbox})
			if err != nil {
				t.Fatal(err)
			}
			request := EnrollRequest{CommandID: "cmd_optional_enroll", InputDigest: digest("optional-enroll"), ProfileID: "policy", AdapterID: adapter.id, AdapterVersion: "1", SubjectNamespace: adapter.namespace,
				ProfileSnapshot: profile, NativeLocator: "exact-conversation", RequestedSettings: Settings{Sandbox: &sandbox}}
			binding, _, _, err := s.CreateEnroll(context.Background(), request)
			if err != nil {
				t.Fatal(err)
			}
			stamp := "2026-10-02T19:00:00Z"
			observation := Settings{ObservedAt: &stamp}
			if _, err := s.Complete(context.Background(), request.CommandID, "succeeded", Patch{EffectiveSettings: &observation}); !errors.Is(err, ErrUnsafeState) {
				t.Fatalf("optional settings bypassed native/member proof: %v", err)
			}
			if err := s.Advance(context.Background(), request.CommandID, "reserved", "onboarding_requested"); err != nil {
				t.Fatal(err)
			}
			member := "member-optional"
			if err := s.RecordMemberEvidence(context.Background(), request.CommandID, member); err != nil {
				t.Fatal(err)
			}
			done, err := s.Complete(context.Background(), request.CommandID, "succeeded", Patch{EffectiveSettings: &observation})
			if err != nil || done.ID != binding.ID || done.NativeLocator != request.NativeLocator || done.MemberID != member || done.ControllerState != "ready" || done.EffectiveSettings.Model != nil || done.EffectiveSettings.ReasoningEffort != nil || done.RequestedSettings.Model != nil {
				t.Fatalf("nullable metadata rejected or fabricated: %+v err=%v", done, err)
			}
		})
	}
}

func TestLiveTaskEvidenceIsIndependentOfOptionalSettings(t *testing.T) {
	s := testStore(t, testProjectID)
	binding := managed(t, s, "cmd_optional_live")
	stamp := "2026-10-02T19:00:00Z"
	observation := Settings{ObservedAt: &stamp}
	working, err := s.ReconcileLiveObservation(context.Background(), binding.ID, binding.Revision, "working", &observation)
	if err != nil || working.TurnState != "working" || working.AvailabilityCode != "busy" || working.EffectiveSettings.Model != nil || working.EffectiveSettings.ReasoningEffort != nil || !settingsEqual(working.RequestedSettings, binding.RequestedSettings) {
		t.Fatalf("missing optional metadata erased task evidence or restored intent: %+v err=%v", working, err)
	}
	// A real Configure effect still needs its explicit result model, not an
	// unrelated activity observation with null settings.
	target := binding.RequestedSettings
	reserved, _, _, err := s.Reserve(context.Background(), MutationRequest{CommandID: "cmd_optional_configure", InputDigest: digest("optional-configure"), BindingID: working.ID,
		Operation: "worker.configure", ExpectedRevision: working.Revision, TargetSettings: &target})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Complete(context.Background(), "cmd_optional_configure", "succeeded", Patch{RequestedSettings: &target, EffectiveSettings: &observation}); !errors.Is(err, ErrUnsafeState) {
		t.Fatalf("Configure accepted missing explicit receipt: %v", err)
	}
	current, err := s.Get(context.Background(), reserved.ID)
	if err != nil || current.ActiveCommandID != "cmd_optional_configure" || current.Revision != reserved.Revision || !settingsEqual(current.RequestedSettings, binding.RequestedSettings) {
		t.Fatalf("rejected receipt changed durable state: %+v err=%v", current, err)
	}
}
