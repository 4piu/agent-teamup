package store

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"testing"
)

// completionSnapshot renders the selected binding axes and native-locator
// presence that Complete's transition decides, plus the journal's terminal
// bookkeeping, so a refactor can prove identical output for those fields.
func completionSnapshot(t *testing.T, state *Store, b Binding, commandID string, completeErr error) string {
	t.Helper()
	if completeErr != nil {
		return "err=" + completeErr.Error()
	}
	journal, _, err := state.Journal(context.Background(), commandID)
	if err != nil {
		t.Fatal(err)
	}
	locator := "set"
	if b.NativeLocator == "" {
		locator = "empty"
	}
	return fmt.Sprintf("locator=%s binding=%s conversation=%s controller=%s turn=%s attachment=%s availability=%s pause=%s desired=%t recovery_consumed=%t | journal=%q phase=%s report=%t",
		locator, b.BindingState, b.ConversationState, b.ControllerState, b.TurnState, b.AttachmentState, b.AvailabilityCode,
		b.PauseState, b.DesiredRunning, b.RecoveryAttemptConsumed, journal.Terminal, journal.Phase, journal.ReportPending)
}

type completionCell struct {
	name     string
	prepare  func(t *testing.T, state *Store) string // returns the command to complete
	terminal string
	patch    func() Patch
}

func memberPatch() Patch {
	member := "member-characterized"
	return Patch{MemberID: &member, Result: json.RawMessage(`{"ok":true}`)}
}

func preparedSpawn(threadStarted, identified bool) func(*testing.T, *Store) string {
	return func(t *testing.T, state *Store) string {
		command := "cmd_char_spawn"
		if _, _, _, err := state.CreateSpawn(context.Background(), spawn(command)); err != nil {
			t.Fatal(err)
		}
		if threadStarted {
			beginThreadStart(t, state, command)
		}
		if identified {
			if err := state.SetNativeIdentity(context.Background(), command, "codex", "thread-char"); err != nil {
				t.Fatal(err)
			}
		}
		return command
	}
}

func preparedEnroll(t *testing.T, state *Store) string {
	command := "cmd_char_enroll"
	if _, _, _, err := state.CreateEnroll(context.Background(), enroll(command, "thread-char-enroll")); err != nil {
		t.Fatal(err)
	}
	return command
}

func enrollSuccessPatch() Patch {
	model, observed := "terra", "2026-10-05T00:00:00Z"
	p := memberPatch()
	p.EffectiveSettings = &Settings{Model: &model, ObservedAt: &observed}
	return p
}

func preparedMutation(operation string, released bool) func(*testing.T, *Store) string {
	return func(t *testing.T, state *Store) string {
		ctx := context.Background()
		worker := managed(t, state, "cmd_char_worker")
		if released {
			_, release, _, err := state.Reserve(ctx, MutationRequest{CommandID: "cmd_char_release_first", InputDigest: digest("char-release-first"), BindingID: worker.ID, Operation: "controller.release", ExpectedRevision: worker.Revision})
			if err != nil {
				t.Fatal(err)
			}
			if worker, err = state.Complete(ctx, release.CommandID, "succeeded", Patch{}); err != nil {
				t.Fatal(err)
			}
		}
		request := MutationRequest{CommandID: "cmd_char_mutation", InputDigest: digest("char-mutation"), BindingID: worker.ID, Operation: operation, ExpectedRevision: worker.Revision}
		if operation == "worker.configure" {
			model, effort, sandbox := "terra", "medium", "danger-full-access"
			request.TargetSettings = &Settings{Model: &model, ReasoningEffort: &effort, Sandbox: &sandbox}
		}
		if _, _, _, err := state.Reserve(ctx, request); err != nil {
			t.Fatal(err)
		}
		if operation == "worker.configure" {
			if err := state.Advance(ctx, request.CommandID, "reserved", "settings_update_requested"); err != nil {
				t.Fatal(err)
			}
		}
		return request.CommandID
	}
}

func preparedResumingAcquire(t *testing.T, state *Store) string {
	ctx := context.Background()
	worker := managed(t, state, "cmd_char_pause_worker")
	pause := MutationRequest{CommandID: "cmd_char_pause", InputDigest: digest("char-pause"), BindingID: worker.ID, Operation: "controller.pause", ExpectedRevision: worker.Revision}
	if _, _, _, err := state.ReservePause(ctx, pause); err != nil {
		t.Fatal(err)
	}
	if _, err := state.SetPauseFenceExpectation(ctx, pause.CommandID, 3); err != nil {
		t.Fatal(err)
	}
	pausing, err := state.ConfirmPauseFence(ctx, pause.CommandID, 4)
	if err != nil {
		t.Fatal(err)
	}
	paused, err := state.FinishPauseRelease(ctx, worker.ID, pausing.Revision)
	if err != nil {
		t.Fatal(err)
	}
	acquire := MutationRequest{CommandID: "cmd_char_resume", InputDigest: digest("char-resume"), BindingID: worker.ID, Operation: "controller.acquire", ExpectedRevision: paused.Revision}
	if _, _, _, err := state.Reserve(ctx, acquire); err != nil {
		t.Fatal(err)
	}
	return acquire.CommandID
}

func preparedRecoveryAcquire(origin string) func(*testing.T, *Store) string {
	return func(t *testing.T, state *Store) string {
		ready := recoveryReadyBinding(t, state, "cmd_char_recovery_source")
		request := MutationRequest{CommandID: "cmd_char_recovery_acquire", InputDigest: digest("char-recovery-acquire"), BindingID: ready.ID,
			Operation: "controller.acquire", ExpectedRevision: ready.Revision, ServiceContext: &recoveryServiceContext}
		if origin == JournalOriginManagerRecovery {
			request.Origin, request.SourceAcquisitionID = origin, ready.DesiredSourceAcquisitionID
		}
		if _, _, _, err := state.Reserve(context.Background(), request); err != nil {
			t.Fatal(err)
		}
		return request.CommandID
	}
}

func completionCells() []completionCell {
	none := func() Patch { return Patch{} }
	return []completionCell{
		{"spawn/succeeded", preparedSpawn(true, true), "succeeded", memberPatch},
		{"spawn/succeeded/recovered-controller-absent", preparedSpawn(true, true), "succeeded", func() Patch {
			p := memberPatch()
			p.RecoveredControllerAbsent = true
			return p
		}},
		{"spawn/failed/before-thread", preparedSpawn(false, false), "failed", none},
		{"spawn/outcome_unknown", preparedSpawn(true, false), "outcome_unknown", none},
		{"enroll/succeeded", preparedEnroll, "succeeded", enrollSuccessPatch},
		{"enroll/succeeded/recovered-controller-absent", preparedEnroll, "succeeded", func() Patch {
			p := enrollSuccessPatch()
			p.RecoveredControllerAbsent = true
			return p
		}},
		{"enroll/failed", preparedEnroll, "failed", none},
		{"enroll/failed/clear-native-locator", preparedEnroll, "failed", func() Patch { return Patch{ClearNativeLocator: true} }},
		{"enroll/outcome_unknown", preparedEnroll, "outcome_unknown", none},
		{"release/succeeded", preparedMutation("controller.release", false), "succeeded", none},
		{"release/failed", preparedMutation("controller.release", false), "failed", none},
		{"release/outcome_unknown", preparedMutation("controller.release", false), "outcome_unknown", none},
		{"acquire/succeeded", preparedMutation("controller.acquire", true), "succeeded", none},
		{"acquire/failed", preparedMutation("controller.acquire", true), "failed", none},
		{"acquire/outcome_unknown", preparedMutation("controller.acquire", true), "outcome_unknown", none},
		{"configure/succeeded", preparedMutation("worker.configure", false), "succeeded", func() Patch {
			model, effort, sandbox, observed := "terra", "medium", "danger-full-access", "2026-10-05T00:00:00Z"
			target := Settings{Model: &model, ReasoningEffort: &effort, Sandbox: &sandbox}
			effective := target
			effective.ObservedAt = &observed
			return Patch{RequestedSettings: &target, EffectiveSettings: &effective}
		}},
		{"configure/failed", preparedMutation("worker.configure", false), "failed", none},
		{"configure/outcome_unknown", preparedMutation("worker.configure", false), "outcome_unknown", none},
		{"configure/outcome_unknown/controller-absent", preparedMutation("worker.configure", false), "outcome_unknown", func() Patch { return Patch{ConfigureControllerAbsent: true} }},
		{"configure/outcome_unknown/clear-effective-settings", preparedMutation("worker.configure", false), "outcome_unknown", func() Patch { return Patch{ClearEffectiveSettings: true} }},
		{"configure/failed/clear-effective-settings-rejected", preparedMutation("worker.configure", false), "failed", func() Patch { return Patch{ClearEffectiveSettings: true} }},
		{"resuming-acquire/succeeded", preparedResumingAcquire, "succeeded", none},
		{"resuming-acquire/failed", preparedResumingAcquire, "failed", none},
		{"resuming-acquire/outcome_unknown", preparedResumingAcquire, "outcome_unknown", none},
		{"core-acquire/succeeded/report-eligibility", preparedRecoveryAcquire(""), "succeeded", none},
		{"recovery-acquire/succeeded/report-eligibility", preparedRecoveryAcquire(JournalOriginManagerRecovery), "succeeded", none},
	}
}

// expectedCompletions was recorded from the code before the transition was
// extracted (TEAMUP_RECORD_COMPLETIONS=1 prints the current table).
var expectedCompletions = map[string]string{
	"acquire/failed":          "locator=set binding=managed conversation=available controller=none turn=idle attachment=unknown availability=ready pause=none desired=false recovery_consumed=false | journal=\"failed\" phase=terminal report=true",
	"acquire/outcome_unknown": "locator=set binding=managed conversation=available controller=unknown turn=unknown attachment=unknown availability=unknown pause=none desired=false recovery_consumed=false | journal=\"outcome_unknown\" phase=terminal report=false",
	"acquire/succeeded":       "locator=set binding=managed conversation=available controller=ready turn=idle attachment=online availability=ready pause=none desired=false recovery_consumed=false | journal=\"succeeded\" phase=terminal report=true",
	"configure/failed":        "locator=set binding=managed conversation=available controller=ready turn=idle attachment=online availability=ready pause=none desired=false recovery_consumed=false | journal=\"failed\" phase=terminal report=true",
	"configure/failed/clear-effective-settings-rejected": "err=effective settings may be cleared only for uncertain configure",
	"configure/outcome_unknown":                          "locator=set binding=managed conversation=available controller=unknown turn=unknown attachment=unknown availability=unknown pause=none desired=false recovery_consumed=false | journal=\"outcome_unknown\" phase=terminal report=false",
	"configure/outcome_unknown/clear-effective-settings": "locator=set binding=managed conversation=available controller=unknown turn=unknown attachment=unknown availability=unknown pause=none desired=false recovery_consumed=false | journal=\"outcome_unknown\" phase=terminal report=false",
	"configure/outcome_unknown/controller-absent":        "locator=set binding=managed conversation=available controller=none turn=idle attachment=unknown availability=unknown pause=none desired=false recovery_consumed=false | journal=\"outcome_unknown\" phase=terminal report=false",
	"configure/succeeded":                                "locator=set binding=managed conversation=available controller=ready turn=idle attachment=online availability=ready pause=none desired=false recovery_consumed=false | journal=\"succeeded\" phase=terminal report=true",
	"core-acquire/succeeded/report-eligibility":          "locator=set binding=managed conversation=available controller=ready turn=idle attachment=online availability=ready pause=none desired=true recovery_consumed=false | journal=\"succeeded\" phase=terminal report=true",
	"enroll/failed":                                      "locator=set binding=failed conversation=unknown controller=none turn=unknown attachment=unknown availability=unverified pause=none desired=false recovery_consumed=false | journal=\"failed\" phase=terminal report=true",
	"enroll/failed/clear-native-locator":                 "locator=empty binding=failed conversation=unknown controller=none turn=unknown attachment=unknown availability=unverified pause=none desired=false recovery_consumed=false | journal=\"failed\" phase=terminal report=true",
	"enroll/outcome_unknown":                             "locator=set binding=creating conversation=unknown controller=unknown turn=unknown attachment=unknown availability=unknown pause=none desired=false recovery_consumed=false | journal=\"outcome_unknown\" phase=terminal report=false",
	"enroll/succeeded":                                   "locator=set binding=managed conversation=available controller=ready turn=idle attachment=online availability=ready pause=none desired=false recovery_consumed=false | journal=\"succeeded\" phase=terminal report=true",
	"enroll/succeeded/recovered-controller-absent":       "locator=set binding=managed conversation=available controller=none turn=idle attachment=unknown availability=ready pause=none desired=false recovery_consumed=false | journal=\"succeeded\" phase=terminal report=true",
	"recovery-acquire/succeeded/report-eligibility":      "locator=set binding=managed conversation=available controller=ready turn=idle attachment=online availability=ready pause=none desired=true recovery_consumed=false | journal=\"succeeded\" phase=terminal report=false",
	"release/failed":                                     "locator=set binding=managed conversation=available controller=ready turn=idle attachment=online availability=ready pause=none desired=false recovery_consumed=false | journal=\"failed\" phase=terminal report=true",
	"release/outcome_unknown":                            "locator=set binding=managed conversation=available controller=unknown turn=unknown attachment=unknown availability=unknown pause=none desired=false recovery_consumed=false | journal=\"outcome_unknown\" phase=terminal report=false",
	"release/succeeded":                                  "locator=set binding=managed conversation=available controller=none turn=idle attachment=unknown availability=ready pause=none desired=false recovery_consumed=false | journal=\"succeeded\" phase=terminal report=true",
	"resuming-acquire/failed":                            "locator=set binding=managed conversation=available controller=none turn=idle attachment=unknown availability=ready pause=paused desired=false recovery_consumed=false | journal=\"failed\" phase=terminal report=true",
	"resuming-acquire/outcome_unknown":                   "locator=set binding=managed conversation=available controller=unknown turn=unknown attachment=unknown availability=unknown pause=error desired=false recovery_consumed=false | journal=\"outcome_unknown\" phase=terminal report=false",
	"resuming-acquire/succeeded":                         "locator=set binding=managed conversation=available controller=ready turn=idle attachment=online availability=ready pause=resuming desired=false recovery_consumed=false | journal=\"\" phase=resume_attached report=false",
	"spawn/failed/before-thread":                         "locator=empty binding=failed conversation=unknown controller=none turn=unknown attachment=unknown availability=unverified pause=none desired=false recovery_consumed=false | journal=\"failed\" phase=terminal report=true",
	"spawn/outcome_unknown":                              "locator=empty binding=creating conversation=unknown controller=unknown turn=unknown attachment=unknown availability=unknown pause=none desired=false recovery_consumed=false | journal=\"outcome_unknown\" phase=terminal report=false",
	"spawn/succeeded":                                    "locator=set binding=managed conversation=available controller=ready turn=idle attachment=online availability=ready pause=none desired=false recovery_consumed=false | journal=\"succeeded\" phase=terminal report=true",
	"spawn/succeeded/recovered-controller-absent":        "locator=set binding=managed conversation=available controller=none turn=idle attachment=unknown availability=ready pause=none desired=false recovery_consumed=false | journal=\"succeeded\" phase=terminal report=true",
}

func TestCompleteTransitionCharacterization(t *testing.T) {
	recorded := map[string]string{}
	for _, cell := range completionCells() {
		state := testStore(t, testProjectID)
		command := cell.prepare(t, state)
		binding, err := state.Complete(context.Background(), command, cell.terminal, cell.patch())
		recorded[cell.name] = completionSnapshot(t, state, binding, command, err)
	}
	if os.Getenv("TEAMUP_RECORD_COMPLETIONS") == "1" {
		var names []string
		for name := range recorded {
			names = append(names, name)
		}
		sort.Strings(names)
		var out strings.Builder
		for _, name := range names {
			fmt.Fprintf(&out, "\t%q: %q,\n", name, recorded[name])
		}
		t.Logf("recorded completions:\n%s", out.String())
	}
	for name, got := range recorded {
		if want, ok := expectedCompletions[name]; !ok || got != want {
			t.Errorf("%s:\n got  %s\n want %s", name, got, want)
		}
	}
	if len(expectedCompletions) != len(recorded) {
		t.Errorf("expected table has %d cells, matrix has %d", len(expectedCompletions), len(recorded))
	}
}
