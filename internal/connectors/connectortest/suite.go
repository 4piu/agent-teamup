// Package connectortest contains shared behavioral conformance checks for
// production connector profiles. Profile tests supply narrow adapters so the
// suite does not turn harness-specific protocols into a lowest-common-
// denominator production abstraction.
package connectortest

import (
	"runtime"
	"testing"
)

// BootstrapAdapter exposes only the observable lifecycle shared by project
// connector installers. State returns a stable representation of Teamup-owned
// artifacts; it must return an empty string after a complete uninstall.
type BootstrapAdapter struct {
	Install       func(root, executable string) error
	Uninstall     func(root string) error
	State         func(root string) (string, error)
	SeedUnrelated func(root string) (check func() error, err error)
}

// RunBootstrapLifecycle proves the shared install/update/remove contract.
// Profile-specific ownership, syntax, and race checks remain in each profile.
func RunBootstrapLifecycle(t *testing.T, adapter BootstrapAdapter) {
	t.Helper()
	root := t.TempDir()
	checkUnrelated, err := adapter.SeedUnrelated(root)
	if err != nil {
		t.Fatalf("seed unrelated project state: %v", err)
	}
	check := func(stage string) {
		t.Helper()
		if err := checkUnrelated(); err != nil {
			t.Fatalf("%s changed unrelated project state: %v", stage, err)
		}
	}

	if err := adapter.Install(root, NativeFixturePath("/opt/teamup-v1/bin/teamup")); err != nil {
		t.Fatalf("initial install: %v", err)
	}
	initial, err := adapter.State(root)
	if err != nil {
		t.Fatalf("read initial managed state: %v", err)
	}
	if initial == "" {
		t.Fatal("initial install produced no managed state")
	}
	check("initial install")

	if err := adapter.Install(root, NativeFixturePath("/opt/teamup-v1/bin/teamup")); err != nil {
		t.Fatalf("idempotent reinstall: %v", err)
	}
	reinstalled, err := adapter.State(root)
	if err != nil {
		t.Fatalf("read reinstalled managed state: %v", err)
	}
	if reinstalled != initial {
		t.Fatal("same-version reinstall changed managed state")
	}
	check("same-version reinstall")

	if err := adapter.Install(root, NativeFixturePath("/opt/teamup-v2/bin/teamup")); err != nil {
		t.Fatalf("executable update: %v", err)
	}
	updated, err := adapter.State(root)
	if err != nil {
		t.Fatalf("read updated managed state: %v", err)
	}
	if updated == "" || updated == initial {
		t.Fatal("executable update did not replace managed state")
	}
	check("executable update")

	if err := adapter.Uninstall(root); err != nil {
		t.Fatalf("uninstall: %v", err)
	}
	removed, err := adapter.State(root)
	if err != nil {
		t.Fatalf("read uninstalled state: %v", err)
	}
	if removed != "" {
		t.Fatalf("uninstall retained managed state: %q", removed)
	}
	check("uninstall")

	if err := adapter.Uninstall(root); err != nil {
		t.Fatalf("idempotent second uninstall: %v", err)
	}
	removedAgain, err := adapter.State(root)
	if err != nil {
		t.Fatalf("read second-uninstall state: %v", err)
	}
	if removedAgain != "" {
		t.Fatalf("second uninstall restored managed state: %q", removedAgain)
	}
	check("second uninstall")
}

// DeliveryScenario names outcome state-machine cases shared by connector
// profiles. The boundary is the connector's accepted effect-start fence, not
// proof that a harness-native call ran.
type DeliveryScenario string

const (
	DeliveryBeforeEffectStartFailure DeliveryScenario = "before_effect_start_failure"
	DeliveryReceiptRecorded          DeliveryScenario = "receipt_recorded"
	DeliveryAfterEffectStartLoss     DeliveryScenario = "after_effect_start_loss"
)

// DeliveryResult is the profile-observable state-machine result of one
// delivery request. EffectStarts counts accepted transitions across the
// connector's no-effect/effect-possible fence. It does not count or prove
// harness-native invocations. RecordedReceipt is evidence presented to and
// retained by this state machine; its native provenance is profile-local.
type DeliveryResult struct {
	Outcome         string
	RecordedReceipt string
	EffectStarts    int
}

// RunDeliveryOutcomeContract verifies that profiles apply the same outcome
// meanings around their accepted effect-start boundary. Harness-native call
// execution and receipt provenance remain profile-specific and require their
// generated-adapter and live evidence tests.
func RunDeliveryOutcomeContract(t *testing.T, run func(*testing.T, DeliveryScenario) DeliveryResult) {
	t.Helper()
	for _, test := range []struct {
		scenario     DeliveryScenario
		outcome      string
		effectStarts int
		receipt      bool
	}{
		{scenario: DeliveryBeforeEffectStartFailure, outcome: "failed", effectStarts: 0},
		{scenario: DeliveryReceiptRecorded, outcome: "succeeded", effectStarts: 1, receipt: true},
		{scenario: DeliveryAfterEffectStartLoss, outcome: "outcome_unknown", effectStarts: 1},
	} {
		t.Run(string(test.scenario), func(t *testing.T) {
			result := run(t, test.scenario)
			if result.Outcome != test.outcome {
				t.Fatalf("outcome = %q, want %q", result.Outcome, test.outcome)
			}
			if result.EffectStarts != test.effectStarts {
				t.Fatalf("effect starts = %d, want %d", result.EffectStarts, test.effectStarts)
			}
			if test.receipt && result.RecordedReceipt == "" {
				t.Fatal("succeeded outcome retained no receipt")
			}
			if !test.receipt && result.RecordedReceipt != "" {
				t.Fatalf("non-success result retained receipt %q", result.RecordedReceipt)
			}
		})
	}
}

// NativeFixturePath maps a synthetic absolute Unix path to an absolute Windows path.
func NativeFixturePath(path string) string {
	if runtime.GOOS == "windows" {
		return "C:" + path
	}
	return path
}
