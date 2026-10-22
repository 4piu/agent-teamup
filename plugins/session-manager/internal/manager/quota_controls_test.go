package manager

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claude"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

type quotaPrelaunchFailure struct {
	ClaudeRuntime
	phase string
}

type quotaBindFailure struct{ ClaudeRuntime }
type quotaBindFailurePlane struct{ ClaudeControlPlane }

func (runtime quotaBindFailure) OpenControl(bindingID, sessionID string) (ClaudeControlPlane, error) {
	plane, err := runtime.ClaudeRuntime.OpenControl(bindingID, sessionID)
	if err != nil {
		return nil, err
	}
	return quotaBindFailurePlane{plane}, nil
}

func (quotaBindFailurePlane) Bind(ClaudeController) error {
	return errors.New("bind refused after claim")
}

func TestQuotaClearBindFailurePreservesClaimedConversationAndResumesExact(t *testing.T) {
	manager, state, runtime := claudeManagerFixture(t)
	spawned := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{CommandID: testCommand, InputDigest: testDigest("quota-spawn"), Input: operations.SpawnInput{HarnessID: "claude", ProfileID: "claude"}}))
	original := manager.claudeRuntime
	manager.claudeRuntime = quotaBindFailure{original}
	request := MutationRequest{CommandID: "cmd_quota_bind_refusal", InputDigest: testDigest("quota-bind-refusal"), Operation: "worker.clear", Input: operations.MutationInput{BindingID: spawned.BindingID, ExpectedRevision: spawned.Revision}}
	outcome := manager.Mutate(authorizedContext(), request)
	manager.claudeRuntime = original
	created := runtime.launches[1].sessionID
	result, ok := outcome.Result.(store.ClearResult)
	if outcome.Terminal != "succeeded" || !ok || !result.Cleared || result.RestartFailure == nil || result.NativeConversationID == nil || *result.NativeConversationID != created || result.ControllerState != "none" {
		t.Fatalf("claimed native conversation lost: %+v", outcome)
	}
	binding, err := state.Get(authorizedContext(), spawned.BindingID)
	journal, _, journalErr := state.Journal(authorizedContext(), request.CommandID)
	if err != nil || journalErr != nil || binding.NativeLocator != created || binding.ControllerState != "none" || binding.ControlOwner == nil || binding.ControlOwner.AcquisitionID != store.AcquisitionID(journal) || binding.ControlOwner.ControlMode != "byoc" || binding.PendingOwnerRelease != nil || binding.PendingControlClaim != nil || runtime.planes[1].managed == nil || runtime.launches[1].closed != 1 || runtime.launches[1].submits != 0 {
		t.Fatalf("post-claim stopped state=%+v journal=%+v error=%v/%v", binding, journal, err, journalErr)
	}
	sessions, err := state.ConversationSessions(authorizedContext(), binding.ID)
	if err != nil || !reflect.DeepEqual(sessions, []string{*spawned.NativeConversationID}) {
		t.Fatalf("authoritative native ID was retired: %v error=%v", sessions, err)
	}
	if replay := manager.Mutate(authorizedContext(), request); replay.Terminal != outcome.Terminal || !reflect.DeepEqual(replay.Result, outcome.Result) || runtime.launchedNew != 2 || runtime.launchedResume != 0 {
		t.Fatalf("replay=%+v new=%d resume=%d", replay, runtime.launchedNew, runtime.launchedResume)
	}
	restarted := successfulProjection(t, manager.Mutate(authorizedContext(), MutationRequest{CommandID: "cmd_quota_after_bind_refusal", InputDigest: testDigest("after-bind-refusal"), Operation: "controller.acquire", Input: operations.MutationInput{BindingID: binding.ID, ExpectedRevision: binding.Revision}}))
	if restarted.NativeConversationID == nil || *restarted.NativeConversationID != created || restarted.MemberID == nil || *restarted.MemberID != *spawned.MemberID || runtime.launchedNew != 2 || runtime.launchedResume != 1 {
		t.Fatalf("restart=%+v new=%d resume=%d", restarted, runtime.launchedNew, runtime.launchedResume)
	}
}

func TestQuotaClearClaimRefusalDiscardsCreatedConversationAndRestartsFresh(t *testing.T) {
	manager, state, runtime := claudeManagerFixture(t)
	spawned := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{CommandID: testCommand, InputDigest: testDigest("quota-spawn"), Input: operations.SpawnInput{HarnessID: "claude", ProfileID: "claude"}}))
	owners := manager.owners.(*fakeControlOwnerClient)
	owners.setClaimFailure(&teamup.ResponseError{Status: 409, Code: "revision_conflict"}, true)
	request := MutationRequest{CommandID: "cmd_quota_claim_refusal", InputDigest: testDigest("quota-claim-refusal"), Operation: "worker.clear", Input: operations.MutationInput{BindingID: spawned.BindingID, ExpectedRevision: spawned.Revision}}
	outcome := manager.Mutate(authorizedContext(), request)
	owners.setClaimFailure(nil, false)
	result, ok := outcome.Result.(store.ClearResult)
	if outcome.Terminal != "succeeded" || !ok || !result.Cleared || result.RestartFailure == nil || result.NativeConversationID != nil || result.ControllerState != "none" {
		t.Fatalf("clear did not preserve fresh-startable success: %+v", outcome)
	}
	if runtime.launchedNew != 2 || runtime.launchedResume != 0 || runtime.launches[1].closed != 1 || runtime.launches[1].submits != 0 {
		t.Fatalf("failed automatic restart was not created then stopped without input: %+v", runtime)
	}
	failedNative := runtime.launches[1].sessionID
	binding, err := state.Get(authorizedContext(), spawned.BindingID)
	if err != nil || binding.NativeLocator != "" || binding.ActiveCommandID != "" || binding.PendingControlClaim != nil || binding.PendingOwnerRelease != nil || binding.ControllerState != "none" || binding.MemberID != *spawned.MemberID {
		t.Fatalf("cleared binding=%+v error=%v", binding, err)
	}
	sessions, err := state.ConversationSessions(authorizedContext(), spawned.BindingID)
	if err != nil || !reflect.DeepEqual(sessions, []string{failedNative, *spawned.NativeConversationID}) {
		t.Fatalf("archived sessions=%v error=%v", sessions, err)
	}
	if replay := manager.Mutate(authorizedContext(), request); replay.Terminal != outcome.Terminal || !reflect.DeepEqual(replay.Result, outcome.Result) || runtime.launchedNew != 2 {
		t.Fatalf("replay=%+v launches=%d", replay, runtime.launchedNew)
	}
	restarted := successfulProjection(t, manager.Mutate(authorizedContext(), MutationRequest{CommandID: "cmd_quota_after_claim_refusal", InputDigest: testDigest("after-claim-refusal"), Operation: "controller.acquire", Input: operations.MutationInput{BindingID: binding.ID, ExpectedRevision: binding.Revision}}))
	if restarted.NativeConversationID == nil || *restarted.NativeConversationID == failedNative || *restarted.NativeConversationID == *spawned.NativeConversationID || restarted.MemberID == nil || *restarted.MemberID != *spawned.MemberID || runtime.launchedNew != 3 || runtime.launchedResume != 0 {
		t.Fatalf("restart=%+v runtime=%+v", restarted, runtime)
	}
}

func (runtime quotaPrelaunchFailure) Prepare(profile config.Profile) (config.Profile, error) {
	if runtime.phase == "prepare" {
		return config.Profile{}, errors.New("runtime unavailable before launch")
	}
	return runtime.ClaudeRuntime.Prepare(profile)
}
func (runtime quotaPrelaunchFailure) OpenControl(bindingID, sessionID string) (ClaudeControlPlane, error) {
	if runtime.phase == "open control" {
		return nil, errors.New("control unavailable before launch")
	}
	return runtime.ClaudeRuntime.OpenControl(bindingID, sessionID)
}
func (runtime quotaPrelaunchFailure) ProxyConfig(profile config.Profile, bindingID, sessionID, lifecycle, driver string) (string, error) {
	if runtime.phase == "proxy config" {
		return "", errors.New("proxy configuration unavailable before launch")
	}
	return runtime.ClaudeRuntime.ProxyConfig(profile, bindingID, sessionID, lifecycle, driver)
}
func (runtime quotaPrelaunchFailure) LaunchNew(ctx context.Context, authority RegisteredBinding, profile config.Profile, sessionID, mcpConfig string) (ClaudeController, error) {
	if runtime.phase == "launch refusal" {
		return nil, nativeprocess.WrapLaunchError(errors.New("no process started"), false, nativeprocess.Identity{})
	}
	return runtime.ClaudeRuntime.LaunchNew(ctx, authority, profile, sessionID, mcpConfig)
}

func TestQuotaClearStartupFailureKeepsClearedWorkerStartable(t *testing.T) {
	for _, tc := range []struct{ phase, code string }{{"prepare", "setup_required"}, {"open control", "provider_unavailable"}, {"proxy config", "setup_required"}, {"launch refusal", "provider_unavailable"}} {
		t.Run(tc.phase, func(t *testing.T) {
			manager, state, runtime := claudeManagerFixture(t)
			spawned := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{CommandID: testCommand, InputDigest: testDigest("quota-spawn"), Input: operations.SpawnInput{HarnessID: "claude", ProfileID: "claude"}}))
			original := manager.claudeRuntime
			manager.claudeRuntime = quotaPrelaunchFailure{ClaudeRuntime: original, phase: tc.phase}
			request := MutationRequest{CommandID: "cmd_quota_clear_failed", InputDigest: testDigest("quota-clear-failed"), Operation: "worker.clear", Input: operations.MutationInput{BindingID: spawned.BindingID, ExpectedRevision: spawned.Revision}}
			outcome := manager.Mutate(authorizedContext(), request)
			manager.claudeRuntime = original
			result, ok := outcome.Result.(store.ClearResult)
			if outcome.Terminal != "succeeded" || outcome.Code != "" || !ok || !result.Cleared || result.RestartFailure == nil || result.RestartFailure.Code != tc.code || result.RestartFailure.Detail == "" || result.ControllerState != "none" || result.NativeConversationID != nil {
				t.Fatalf("clear=%+v", outcome)
			}
			journal, found, err := state.Journal(authorizedContext(), request.CommandID)
			if err != nil || !found || journal.Terminal != "succeeded" || journal.FailureCode != "" || journal.FailureSummary != "" {
				t.Fatalf("successful clear report=%+v found=%v error=%v", journal, found, err)
			}
			binding, err := state.Get(authorizedContext(), spawned.BindingID)
			if err != nil {
				t.Fatal(err)
			}
			if binding.ControllerState != "none" || binding.TurnState != "idle" || binding.AttachmentState != "unknown" || binding.NativeLocator != "" || binding.ActiveCommandID != "" || binding.MemberID != *spawned.MemberID || runtime.launches[0].closed != 1 {
				t.Fatalf("failed clear did not leave a stopped, cleared worker: %+v old closed=%d", binding, runtime.launches[0].closed)
			}
			archived, err := state.ConversationSessions(authorizedContext(), binding.ID)
			if err != nil || len(archived) != 1 || archived[0] != *spawned.NativeConversationID {
				t.Fatalf("old history=%v err=%v", archived, err)
			}
			if replay := manager.Mutate(authorizedContext(), request); replay.Terminal != outcome.Terminal || replay.Code != outcome.Code || !reflect.DeepEqual(replay.Result, outcome.Result) || runtime.launchedNew != 1 {
				t.Fatalf("clear replay=%+v launches=%d", replay, runtime.launchedNew)
			}
			restarted := successfulProjection(t, manager.Mutate(authorizedContext(), MutationRequest{CommandID: "cmd_quota_after_failed_clear", InputDigest: testDigest("restart-after-clear"), Operation: "controller.acquire", Input: operations.MutationInput{BindingID: binding.ID, ExpectedRevision: binding.Revision}}))
			if restarted.NativeConversationID == nil || *restarted.NativeConversationID == *spawned.NativeConversationID || restarted.MemberID == nil || *restarted.MemberID != *spawned.MemberID || runtime.launchedNew != 2 || runtime.launchedResume != 0 {
				t.Fatalf("restarted=%+v runtime=%+v", restarted, runtime)
			}
		})
	}
}

func TestQuotaClearClaudeKeepsMemberStartsNewAndReplays(t *testing.T) {
	manager, state, runtime := claudeManagerFixture(t)
	spawned := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{CommandID: testCommand, InputDigest: testDigest("quota-spawn"), Input: operations.SpawnInput{HarnessID: "claude", ProfileID: "claude"}}))
	request := MutationRequest{CommandID: "cmd_quota_clear", InputDigest: testDigest("quota-clear"), Operation: "worker.clear", Input: operations.MutationInput{BindingID: spawned.BindingID, ExpectedRevision: spawned.Revision}}
	outcome := manager.Mutate(authorizedContext(), request)
	if outcome.Terminal != "succeeded" {
		binding, _ := state.Get(authorizedContext(), spawned.BindingID)
		journal, _, _ := state.Journal(authorizedContext(), request.CommandID)
		t.Fatalf("out=%+v binding=%+v journal=%+v runtime=%+v", outcome, binding, journal, runtime)
	}
	cleared := successfulProjection(t, outcome)
	if cleared.MemberID == nil || *cleared.MemberID != *spawned.MemberID || cleared.NativeConversationID == nil || *cleared.NativeConversationID == *spawned.NativeConversationID || runtime.launchedNew != 2 || runtime.launchedResume != 0 || runtime.launches[0].closed != 1 || runtime.launches[1].submits != 1 {
		t.Fatalf("clear=%+v runtime=%+v", cleared, runtime)
	}
	if replay := manager.Mutate(authorizedContext(), request); replay.Terminal != "succeeded" || runtime.launchedNew != 2 {
		t.Fatalf("replay=%+v new=%d", replay, runtime.launchedNew)
	}
	sessions, err := state.ConversationSessions(authorizedContext(), spawned.BindingID)
	if err != nil || len(sessions) != 1 || sessions[0] != *spawned.NativeConversationID {
		t.Fatalf("history sessions=%v error=%v", sessions, err)
	}
}

func TestQuotaClearStoppedDefersNewClaudeConversation(t *testing.T) {
	manager, state, runtime := claudeManagerFixture(t)
	spawned := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{CommandID: testCommand, InputDigest: testDigest("quota-spawn"), Input: operations.SpawnInput{HarnessID: "claude", ProfileID: "claude"}}))
	stopped := successfulProjection(t, manager.Mutate(authorizedContext(), MutationRequest{CommandID: "cmd_quota_stop", InputDigest: testDigest("quota-stop"), Operation: "controller.release", Input: operations.MutationInput{BindingID: spawned.BindingID, ExpectedRevision: spawned.Revision}}))
	cleared := successfulProjection(t, manager.Mutate(authorizedContext(), MutationRequest{CommandID: "cmd_quota_clear", InputDigest: testDigest("quota-clear"), Operation: "worker.clear", Input: operations.MutationInput{BindingID: spawned.BindingID, ExpectedRevision: stopped.Revision}}))
	if cleared.NativeConversationID != nil || runtime.launchedNew != 1 || cleared.ControllerState != "none" {
		t.Fatalf("clear=%+v", cleared)
	}
	compact := manager.Mutate(authorizedContext(), MutationRequest{CommandID: "cmd_quota_stopped_compact", InputDigest: testDigest("stopped-compact"), Operation: "worker.compact", Input: operations.MutationInput{BindingID: cleared.BindingID, ExpectedRevision: cleared.Revision}})
	if compact.Code != "unsupported_configuration" || runtime.launchedNew != 1 || runtime.launchedResume != 0 {
		t.Fatalf("stopped compact=%+v", compact)
	}
	unchanged, err := state.Get(authorizedContext(), cleared.BindingID)
	if err != nil || unchanged.Revision != cleared.Revision || unchanged.LastFailure != nil {
		t.Fatalf("stopped compact changed binding: %+v %v", unchanged, err)
	}
	acquired := successfulProjection(t, manager.Mutate(authorizedContext(), MutationRequest{CommandID: "cmd_quota_start", InputDigest: testDigest("quota-start"), Operation: "controller.acquire", Input: operations.MutationInput{BindingID: spawned.BindingID, ExpectedRevision: cleared.Revision}}))
	if acquired.NativeConversationID == nil || *acquired.NativeConversationID == *spawned.NativeConversationID || runtime.launchedNew != 2 || runtime.launchedResume != 0 {
		t.Fatalf("acquire=%+v", acquired)
	}
}

func TestQuotaClearCreatesFreshConversationAllOtherAdapters(t *testing.T) {
	t.Run("Codex", func(t *testing.T) {
		manager, _, runtime := nativeManagerFixture(t)
		spawned := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{CommandID: testCommand, InputDigest: testDigest("quota-spawn"), Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"}}))
		waitForCodexObserver(t, runtime.controllers[0])
		runtime.controllers = append(runtime.controllers, &fakeNativeController{threadID: nativeThread2})
		cleared := successfulProjection(t, manager.Mutate(authorizedContext(), MutationRequest{CommandID: "cmd_quota_clear", InputDigest: testDigest("quota-clear"), Operation: "worker.clear", Input: operations.MutationInput{BindingID: spawned.BindingID, ExpectedRevision: spawned.Revision}}))
		if cleared.NativeConversationID == nil || *cleared.NativeConversationID == *spawned.NativeConversationID || cleared.MemberID == nil || *cleared.MemberID != *spawned.MemberID || runtime.controllers[1].startCalls != 1 || runtime.controllers[1].resumeCalls != 0 || runtime.controllers[1].onboardingCalls != 1 {
			t.Fatalf("clear=%+v next=%+v", cleared, runtime.controllers[1])
		}
	})
	t.Run("Copilot", func(t *testing.T) {
		manager, _, runtime := copilotManagerFixture(t)
		spawned := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{CommandID: testCommand, InputDigest: testDigest("quota-spawn"), Input: operations.SpawnInput{HarnessID: "copilot", ProfileID: "copilot"}}))
		cleared := successfulProjection(t, manager.Mutate(authorizedContext(), MutationRequest{CommandID: "cmd_quota_clear", InputDigest: testDigest("quota-clear"), Operation: "worker.clear", Input: operations.MutationInput{BindingID: spawned.BindingID, ExpectedRevision: spawned.Revision}}))
		if cleared.NativeConversationID == nil || *cleared.NativeConversationID == *spawned.NativeConversationID || cleared.MemberID == nil || *cleared.MemberID != *spawned.MemberID || runtime.controllers[1].newCalls != 1 || len(runtime.controllers[1].loads) != 0 || runtime.controllers[1].prompts != 1 {
			t.Fatalf("clear=%+v next=%+v", cleared, runtime.controllers[1])
		}
	})
	t.Run("OpenCode", func(t *testing.T) {
		manager, _, runtime := openCodeManagerFixture(t)
		spawned := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{CommandID: testCommand, InputDigest: testDigest("quota-spawn"), Input: operations.SpawnInput{HarnessID: "opencode", ProfileID: "opencode"}}))
		launch := runtime.onLaunch
		runtime.onLaunch = func(value any) {
			launch(value)
			value.(*fakeOpenCodeController).createdSession = "ses_freshquotaconversation"
		}
		cleared := successfulProjection(t, manager.Mutate(authorizedContext(), MutationRequest{CommandID: "cmd_quota_clear", InputDigest: testDigest("quota-clear"), Operation: "worker.clear", Input: operations.MutationInput{BindingID: spawned.BindingID, ExpectedRevision: spawned.Revision}}))
		if cleared.NativeConversationID == nil || *cleared.NativeConversationID == *spawned.NativeConversationID || cleared.MemberID == nil || *cleared.MemberID != *spawned.MemberID || runtime.controllers[1].created != 1 || len(runtime.controllers[1].attached) != 1 {
			t.Fatalf("clear=%+v next=%+v", cleared, runtime.controllers[1])
		}
	})
}

func TestQuotaCompactClaudeSendsNativeCommandExactlyOnce(t *testing.T) {
	manager, _, runtime := claudeManagerFixture(t)
	spawned := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{CommandID: testCommand, InputDigest: testDigest("quota-spawn"), Input: operations.SpawnInput{HarnessID: "claude", ProfileID: "claude"}}))
	request := MutationRequest{CommandID: "cmd_quota_compact", InputDigest: testDigest("quota-compact"), Operation: "worker.compact", Input: operations.MutationInput{BindingID: spawned.BindingID, ExpectedRevision: spawned.Revision}}
	for i := 0; i < 2; i++ {
		out := manager.Mutate(authorizedContext(), request)
		if out.Terminal != "succeeded" {
			t.Fatalf("compact=%+v", out)
		}
	}
	if runtime.launches[0].text != "/compact" || runtime.launches[0].submits != 2 {
		t.Fatalf("controller=%+v", runtime.launches[0])
	}
}

func TestQuotaCompactLostNativeResultNeverRetries(t *testing.T) {
	manager, _, runtime := claudeManagerFixture(t)
	spawned := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{CommandID: testCommand, InputDigest: testDigest("quota-spawn"), Input: operations.SpawnInput{HarnessID: "claude", ProfileID: "claude"}}))
	runtime.launches[0].resultErr = &claude.ControllerError{Kind: claude.ErrorTransport, Operation: "wait-result", Message: "lost native result", OutcomeUnknown: true}
	request := MutationRequest{CommandID: "cmd_quota_compact", InputDigest: testDigest("quota-compact"), Operation: "worker.compact", Input: operations.MutationInput{BindingID: spawned.BindingID, ExpectedRevision: spawned.Revision}}
	for i := 0; i < 2; i++ {
		out := manager.Mutate(authorizedContext(), request)
		if out.Terminal != "outcome_unknown" {
			t.Fatalf("compact=%+v", out)
		}
	}
	if runtime.launches[0].submits != 2 {
		t.Fatalf("native operation repeated: %d", runtime.launches[0].submits)
	}
}

func TestQuotaRestartKeepsInterruptedNativeControlsUncertain(t *testing.T) {
	manager, _, _ := claudeManagerFixture(t)
	for _, journal := range []store.Journal{{Operation: "worker.clear", Phase: "reserved"}, {Operation: "worker.compact", Phase: "compact_requested"}} {
		evidence, _ := manager.restartDisposition(authorizedContext(), journal, store.Binding{})
		if evidence != store.EvidenceUnknown {
			t.Fatalf("%s inferred no native effect after restart: %s", journal.Operation, evidence)
		}
	}
}

func TestQuotaBusyAndUnsupportedAdapters(t *testing.T) {
	for _, op := range []string{"worker.clear", "worker.compact"} {
		t.Run(op, func(t *testing.T) {
			manager, state, runtime := claudeManagerFixture(t)
			spawned := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{CommandID: testCommand, InputDigest: testDigest("quota-spawn"), Input: operations.SpawnInput{HarnessID: "claude", ProfileID: "claude"}}))
			runtime.launches[0].active = true
			out := manager.Mutate(authorizedContext(), MutationRequest{CommandID: "cmd_quota_busy", InputDigest: testDigest("quota-busy"), Operation: op, Input: operations.MutationInput{BindingID: spawned.BindingID, ExpectedRevision: spawned.Revision}})
			if out.Code != "worker_busy" || runtime.launches[0].submits != 1 || runtime.launches[0].closed != 0 {
				t.Fatalf("out=%+v", out)
			}
			binding, _ := state.Get(authorizedContext(), spawned.BindingID)
			if binding.NativeLocator != *spawned.NativeConversationID {
				t.Fatal("busy clear replaced identity")
			}
		})
	}
	manager, _, _ := copilotManagerFixture(t)
	spawned := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{CommandID: testCommand, InputDigest: testDigest("quota-spawn"), Input: operations.SpawnInput{HarnessID: "copilot", ProfileID: "copilot"}}))
	out := manager.Mutate(authorizedContext(), MutationRequest{CommandID: "cmd_quota_compact", InputDigest: testDigest("quota-compact"), Operation: "worker.compact", Input: operations.MutationInput{BindingID: spawned.BindingID, ExpectedRevision: spawned.Revision}})
	if out.Code != "unsupported_configuration" || out.Summary != "Copilot can't compact a conversation. Use Clear instead." {
		t.Fatalf("out=%+v", out)
	}
}

func TestQuotaControlCoordinatorAuthorization(t *testing.T) {
	for _, op := range []string{"worker.spawn", "worker.enroll", "worker.remove", "worker.clear", "worker.compact"} {
		if !coordinatorOperation(op) {
			t.Fatalf("coordinator denied %s", op)
		}
		recorder := &mutationRecorder{}
		handler := Handler{Queries: queryStore{binding: store.Binding{}}, Mutator: recorder}
		cmd := command(op, true, `{}`)
		cmd.RequesterRole = "agent"
		out := handler.Handle(authorizedContext(), cmd)
		if out.Code != "forbidden" || len(recorder.mutate) != 0 || len(recorder.spawn) != 0 || len(recorder.removes) != 0 {
			t.Fatalf("%s refusal=%+v", op, out)
		}
	}
}
