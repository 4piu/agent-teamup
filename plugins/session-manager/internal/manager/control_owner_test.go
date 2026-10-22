package manager

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claude"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	managedopencode "github.com/4piu/agent-teamup/plugins/session-manager/internal/opencode"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

type fakeControlOwnerClient struct {
	registrations        map[string]teamup.BindingRegistrationResult
	initialRegistrations map[string]teamup.BindingRegistrationResult
	mu                   sync.Mutex
	owners               map[string]teamup.ControlOwnerResult
	claimErr             error
	releaseErr           error
	claimCalls           int
	releaseCalls         int
	claimRequests        []teamup.ClaimControlOwnerRequest
	beforeClaim          func(teamup.ClaimControlOwnerRequest)
	claimNoCommit        bool
	registerRequests     []teamup.BindingRegistration
	recoveryRequests     []teamup.RecoveryAuthorityRequest
	recoveryErr          error
	recoveryEpoch        int64
}

// RegisterRecoveryAuthority records the registration and issues the epoch the
// test chose (default 5).
func (client *fakeControlOwnerClient) RegisterRecoveryAuthority(_ context.Context, request teamup.RecoveryAuthorityRequest) (teamup.EffectAuthority, error) {
	client.mu.Lock()
	defer client.mu.Unlock()
	client.recoveryRequests = append(client.recoveryRequests, request)
	if client.recoveryErr != nil {
		return teamup.EffectAuthority{}, client.recoveryErr
	}
	epoch := client.recoveryEpoch
	if epoch == 0 {
		epoch = 5
	}
	return teamup.EffectAuthority{CommandID: request.CommandID, Epoch: epoch}, nil
}

func newFakeControlOwnerClient() *fakeControlOwnerClient {
	return &fakeControlOwnerClient{owners: make(map[string]teamup.ControlOwnerResult), registrations: make(map[string]teamup.BindingRegistrationResult), initialRegistrations: make(map[string]teamup.BindingRegistrationResult)}
}

func (client *fakeControlOwnerClient) RegisterBinding(_ context.Context, request teamup.BindingRegistration) (teamup.BindingRegistrationResult, error) {
	client.mu.Lock()
	defer client.mu.Unlock()
	client.registerRequests = append(client.registerRequests, request)
	r, found := client.registrations[request.BindingID]
	if request.Mode == "new" {
		if found {
			r = client.initialRegistrations[request.BindingID]
			r.Replayed = true
			return r, nil
		}
		r = teamup.BindingRegistrationResult{BindingID: request.BindingID, Origin: request.Origin}
		if request.Subject != nil {
			current := client.owners[ownerSubject(request.Subject.Namespace, request.Subject.Value)]
			if current.MemberID != "" {
				epoch := int64(1)
				if current.MemberEpoch != nil {
					epoch = *current.MemberEpoch
				}
				r.Linked = true
				member := current.MemberID
				r.MemberID = &member
				r.MemberEpoch = &epoch
			}
		}
		client.registrations[request.BindingID] = r
		client.initialRegistrations[request.BindingID] = r
		return r, nil
	}
	if !found {
		if !request.AllowLegacyAdoption {
			return r, &teamup.ResponseError{Status: 409, Code: "binding_not_registered"}
		}
		r = teamup.BindingRegistrationResult{BindingID: request.BindingID, Origin: "legacy", MemberID: request.MemberID, MemberEpoch: request.ExpectedMemberEpoch, Linked: request.MemberID != nil}
		if r.Linked && r.MemberEpoch == nil {
			epoch := int64(1)
			r.MemberEpoch = &epoch
		}
		client.registrations[request.BindingID] = r
	}
	if !sameMember(request.MemberID, r.MemberID) {
		return r, &teamup.ResponseError{Status: 409, Code: "binding_conflict"}
	}
	return r, nil
}

func sameMember(a, b *string) bool { return a == nil && b == nil || a != nil && b != nil && *a == *b }

func (client *fakeControlOwnerClient) setReleaseFailure(err error) {
	client.mu.Lock()
	defer client.mu.Unlock()
	client.releaseErr = err
}

func (client *fakeControlOwnerClient) setClaimFailure(err error, noCommit bool) {
	client.mu.Lock()
	defer client.mu.Unlock()
	client.claimErr, client.claimNoCommit = err, noCommit
}

func (client *fakeControlOwnerClient) setBeforeClaim(callback func(teamup.ClaimControlOwnerRequest)) {
	client.mu.Lock()
	defer client.mu.Unlock()
	client.beforeClaim = callback
}

func (client *fakeControlOwnerClient) releaseCount() int {
	client.mu.Lock()
	defer client.mu.Unlock()
	return client.releaseCalls
}
func ownerSubject(namespace, subject string) string { return namespace + "\x00" + subject }
func (client *fakeControlOwnerClient) InspectControlOwner(_ context.Context, namespace, subject string) (teamup.ControlOwnerResult, error) {
	client.mu.Lock()
	defer client.mu.Unlock()
	result := client.owners[ownerSubject(namespace, subject)]
	if result.Owner != nil {
		copied := *result.Owner
		result.Owner = &copied
	}
	return result, nil
}
func (client *fakeControlOwnerClient) ClaimControlOwner(_ context.Context, request teamup.ClaimControlOwnerRequest) (teamup.ControlOwnerResult, error) {
	client.mu.Lock()
	defer client.mu.Unlock()
	client.claimCalls++
	client.claimRequests = append(client.claimRequests, request)
	if client.beforeClaim != nil {
		client.beforeClaim(request)
	}
	if client.claimNoCommit {
		return teamup.ControlOwnerResult{}, client.claimErr
	}
	key := ownerSubject(request.SubjectNamespace, request.SubjectValue)
	current := client.owners[key]
	registration := client.registrations[request.BindingID]
	if current.Owner == nil && registration.Linked && registration.MemberID != nil {
		for _, prior := range client.owners {
			if prior.MemberID == *registration.MemberID && prior.Owner != nil && prior.Owner.BindingID == request.BindingID && prior.Owner.ControlMode == "byoc" {
				current = prior
				break
			}
		}
	}
	var revision int64
	if current.Owner != nil {
		revision = current.Owner.Revision
		if current.Owner.ControlMode == "managed" {
			if current.Owner.BindingID == request.BindingID && current.Owner.AcquisitionID == request.AcquisitionID {
				return current, client.claimErr
			}
			return teamup.ControlOwnerResult{}, &teamup.ResponseError{Status: 409, Code: "native_control_busy"}
		}
	}
	if revision != request.ExpectedRevision {
		return teamup.ControlOwnerResult{}, &teamup.ResponseError{Status: 409, Code: "revision_conflict"}
	}
	member := nativeMember
	if request.SubjectValue == nativeThread2 || request.SubjectValue == copilotFixtureSessionTwo || request.SubjectValue == cursorFixtureSessionTwo {
		member = nativeMember2
	}
	if registration.Linked && registration.MemberID != nil {
		member = *registration.MemberID
	}
	owner := teamup.ControlOwner{ControlMode: "managed", ServiceID: "svc_00000000000000000000000000", EnablementRevision: 1, BindingID: request.BindingID, AcquisitionID: request.AcquisitionID, Revision: revision + 1}
	epoch := int64(1)
	current = teamup.ControlOwnerResult{MemberID: member, MemberEpoch: &epoch, Owner: &owner}
	registration.Linked = true
	registration.MemberID = &member
	registration.MemberEpoch = &epoch
	client.registrations[request.BindingID] = registration
	client.owners[key] = current
	return current, client.claimErr
}
func (client *fakeControlOwnerClient) ReleaseControlOwner(_ context.Context, member string, captured teamup.ControlOwner) (teamup.ControlOwnerResult, error) {
	client.mu.Lock()
	defer client.mu.Unlock()
	client.releaseCalls++
	if client.releaseErr != nil {
		return teamup.ControlOwnerResult{}, client.releaseErr
	}
	for key, current := range client.owners {
		if current.MemberID != member || current.Owner == nil {
			continue
		}
		owner := *current.Owner
		owner.ControlMode = captured.ControlMode
		if owner != captured {
			continue
		}
		owner.ControlMode = "byoc"
		current.Owner = &owner
		client.owners[key] = current
		return current, nil
	}
	return teamup.ControlOwnerResult{}, &teamup.ResponseError{Status: 409, Code: "revision_conflict"}
}
func (client *fakeControlOwnerClient) ManagedContext(namespace, subject string, owner teamup.ControlOwner, authority teamup.EffectAuthority) teamup.ManagedContext {
	return teamup.ManagedContext{SessionHandle: "fixture-service-session", SubjectNamespace: namespace, SubjectValue: subject,
		Owner: teamup.ManagedContextOwner{ControlOwner: owner, EffectAuthority: authority}}
}

func (plane *fakeControlPlane) SetManagedContext(managed teamup.ManagedContext) error {
	if managed.Owner.BindingID == "" {
		return errors.New("managed claim required")
	}
	plane.managed = &managed
	return nil
}
func (plane *fakeClaudePlane) SetManagedContext(managed teamup.ManagedContext) error {
	if managed.Owner.BindingID == "" {
		return errors.New("managed claim required")
	}
	plane.managed = &managed
	return nil
}
func (bridge *fakeCopilotBridge) SetManagedContext(managed teamup.ManagedContext) error {
	if managed.Owner.BindingID == "" {
		return errors.New("managed claim required")
	}
	bridge.managed = &managed
	return nil
}
func (controller *fakeOpenCodeController) AttachManaged(ctx context.Context, session string, managed teamup.ManagedContext) (managedopencode.Attachment, error) {
	if managed.SubjectValue != session || managed.Owner.BindingID == "" {
		return managedopencode.Attachment{}, errors.New("managed claim required")
	}
	return controller.Attach(ctx, session)
}

func TestControlOwnerClaimIsDurableBeforeNativeAttachment(t *testing.T) {
	manager, state, runtime := nativeManagerFixture(t)
	owners := manager.owners.(*fakeControlOwnerClient)
	runtime.lifecycles = []*fakeEvidence{{waitErr: errors.New("MCP never connected")}}
	owners.setBeforeClaim(func(request teamup.ClaimControlOwnerRequest) {
		binding, err := state.Get(authorizedContext(), request.BindingID)
		if err != nil || binding.NativeLocator != nativeThread || binding.PendingControlClaim == nil || binding.PendingControlClaim.AcquisitionID != request.AcquisitionID || binding.PendingControlClaim.ExpectedRevision != request.ExpectedRevision || request.AcquisitionID != testCommand+"/1" {
			t.Fatalf("claim was not reserved before POST: %+v request=%+v err=%v", binding, request, err)
		}
		if len(runtime.planes) != 1 || runtime.planes[0].bound != nil || runtime.controllers[0].onboardingCalls != 0 {
			t.Fatal("native attachment or onboarding preceded claim")
		}
	})
	outcome := manager.Spawn(authorizedContext(), SpawnRequest{CommandID: testCommand, InputDigest: testDigest("owner-before-mcp"), Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"}})
	if outcome.Terminal != "failed" {
		t.Fatalf("outcome=%+v", outcome)
	}
	binding, err := state.GetByOrigin(authorizedContext(), testCommand)
	if err != nil || binding.ControlOwner == nil || binding.ControlOwner.ControlMode != "byoc" || binding.MemberID != nativeMember || binding.AttachmentState == "online" || binding.PendingOwnerRelease != nil || owners.claimCalls != 1 || owners.releaseCalls != 1 {
		t.Fatalf("claim/verified exit without MCP: %+v claims=%d releases=%d err=%v", binding, owners.claimCalls, owners.releaseCalls, err)
	}
}

func TestUncertainClaimSurvivesAbsentInspectAndReplaysExactBodyAfterExit(t *testing.T) {
	for _, commit := range []bool{false, true} {
		t.Run(map[bool]string{false: "request_lost", true: "reply_lost"}[commit], func(t *testing.T) {
			manager, state, runtime := nativeManagerFixture(t)
			owners := manager.owners.(*fakeControlOwnerClient)
			owners.setClaimFailure(errors.New("claim receipt lost"), !commit)
			outcome := manager.Spawn(store.WithCoreAuthority(context.Background(), 4), SpawnRequest{CommandID: testCommand, InputDigest: testDigest("lost-owner-claim"), Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"}})
			binding, err := state.GetByOrigin(authorizedContext(), testCommand)
			if outcome.Terminal != "outcome_unknown" || err != nil || binding.PendingControlClaim == nil || !binding.PendingControlClaim.NativeExited || runtime.controllers[0].onboardingCalls != 0 || runtime.planes[0].bound != nil || owners.releaseCalls != 0 {
				t.Fatalf("uncertainty erased or native invoked: outcome=%+v binding=%+v err=%v", outcome, binding, err)
			}
			original := owners.claimRequests[0]
			owners.setClaimFailure(nil, false)
			manager.reconcileControlCleanup(authorizedContext())
			binding, err = state.Get(authorizedContext(), binding.ID)
			if err != nil || binding.PendingControlClaim != nil || binding.PendingOwnerRelease != nil || binding.ControlOwner == nil || binding.ControlOwner.ControlMode != "byoc" || binding.ControlOwner.Revision != 1 || owners.releaseCalls != 1 {
				t.Fatalf("claim replay/handback did not settle: %+v err=%v", binding, err)
			}
			if original.EffectAuthority != (teamup.EffectAuthority{CommandID: testCommand, Epoch: 4}) {
				t.Fatalf("the first claim lost its authority: %+v", original)
			}
			for _, replay := range owners.claimRequests {
				if replay != original {
					t.Fatalf("claim body changed: %+v != %+v", replay, original)
				}
			}
		})
	}
}

func TestVerifiedReleasePersistsPendingHandbackAndOldCallbackCannotReleaseNewOwner(t *testing.T) {
	manager, state, _ := nativeManagerFixture(t)
	owners := manager.owners.(*fakeControlOwnerClient)
	created := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{CommandID: testCommand, InputDigest: testDigest("pending-handback"), Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"}}))
	manager.mu.Lock()
	old := *manager.controls[created.BindingID].owner
	manager.mu.Unlock()
	owners.setReleaseFailure(errors.New("core offline"))
	released := successfulProjection(t, manager.Mutate(authorizedContext(), MutationRequest{CommandID: "cmd_owner_release", InputDigest: testDigest("owner-release"), Operation: "controller.release", Input: operations.MutationInput{BindingID: created.BindingID, ExpectedRevision: created.Revision}}))
	binding, err := state.Get(authorizedContext(), created.BindingID)
	if err != nil || binding.ControllerState != "none" || binding.PendingOwnerRelease == nil || *binding.PendingOwnerRelease != old || binding.ControlOwner == nil || binding.ControlOwner.ControlMode != "managed" {
		t.Fatalf("native exit fabricated core handback: %+v err=%v", binding, err)
	}
	owners.setReleaseFailure(nil)
	manager.reconcileControlCleanup(authorizedContext())
	acquired := successfulProjection(t, manager.Mutate(authorizedContext(), MutationRequest{CommandID: "cmd_owner_reacquire", InputDigest: testDigest("owner-reacquire"), Operation: "controller.acquire", Input: operations.MutationInput{BindingID: created.BindingID, ExpectedRevision: released.Revision}}))
	before := owners.releaseCount()
	manager.ownershipAfterVerifiedExit(created.BindingID, "", &old)
	current, err := owners.InspectControlOwner(authorizedContext(), "codex", nativeThread)
	if err != nil || current.Owner == nil || current.Owner.ControlMode != "managed" || current.Owner.AcquisitionID == old.Owner.AcquisitionID || current.Owner.Revision != old.Owner.Revision+1 || owners.releaseCount() != before || acquired.MemberID == nil || *acquired.MemberID != old.MemberID {
		t.Fatalf("old callback crossed new acquisition: %+v releases=%d err=%v", current, owners.releaseCount(), err)
	}
}

type uncertainExitController struct {
	done     chan struct{}
	closeErr error
}

func (controller *uncertainExitController) Close(context.Context) error { return controller.closeErr }
func (controller *uncertainExitController) Done() <-chan struct{}       { return controller.done }

func TestDoneOrCloseErrorCannotProveNativeOwnerHandback(t *testing.T) {
	manager, state, _ := nativeManagerFixture(t)
	owners := manager.owners.(*fakeControlOwnerClient)
	created := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{CommandID: testCommand, InputDigest: testDigest("uncertain-exit"), Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"}}))
	binding, err := state.Get(authorizedContext(), created.BindingID)
	if err != nil {
		t.Fatal(err)
	}
	captured := store.ControlRelease{MemberID: binding.MemberID, Owner: *binding.ControlOwner}
	for _, closed := range []bool{false, true} {
		controller := &uncertainExitController{done: make(chan struct{})}
		if closed {
			close(controller.done)
			controller.closeErr = errors.New("process wait unconfirmed")
		}
		if err := manager.closeCapturedNative(authorizedContext(), controller, &captured, &nativeExitProof{}); err == nil {
			t.Fatal("unconfirmed exit accepted")
		}
	}
	binding, err = state.Get(authorizedContext(), created.BindingID)
	if err != nil || binding.ControlOwner.ControlMode != "managed" || binding.PendingOwnerRelease != nil || owners.releaseCalls != 0 {
		t.Fatalf("handback without native proof: %+v err=%v", binding, err)
	}
}

func TestFailedClaudeOnboardingWithUncertainTeardownKeepsClaim(t *testing.T) {
	manager, state, runtime := claudeManagerFixture(t)
	owners := manager.owners.(*fakeControlOwnerClient)
	runtime.nextSubmitErr = &claude.ControllerError{Kind: claude.ErrorTransport, Operation: "submit", OutcomeUnknown: true}
	owners.setBeforeClaim(func(teamup.ClaimControlOwnerRequest) {
		runtime.launches[0].closeErr = errors.New("native exit unconfirmed")
	})
	outcome := manager.Spawn(authorizedContext(), SpawnRequest{CommandID: testCommand, InputDigest: testDigest("claude-unknown-teardown"), Input: operations.SpawnInput{HarnessID: "claude", ProfileID: "claude"}})
	binding, err := state.GetByOrigin(authorizedContext(), testCommand)
	if err != nil || outcome.Terminal != "outcome_unknown" || binding.ControlOwner == nil || binding.ControlOwner.ControlMode != "managed" || binding.PendingOwnerRelease != nil || owners.releaseCalls != 0 || binding.AttachmentState == "online" {
		t.Fatalf("uncertain onboarding/exit released native owner: outcome=%+v binding=%+v err=%v", outcome, binding, err)
	}
}

func TestControlOwnerFakeSynchronizesFailureChangesWithCallbacks(t *testing.T) {
	owners := newFakeControlOwnerClient()
	start := make(chan struct{})
	var tasks sync.WaitGroup
	for _, action := range []func(){
		func() {
			owners.setReleaseFailure(errors.New("offline"))
			owners.setClaimFailure(errors.New("claim lost"), true)
			owners.setBeforeClaim(func(teamup.ClaimControlOwnerRequest) {})
			owners.setReleaseFailure(nil)
			owners.setClaimFailure(nil, false)
			owners.setBeforeClaim(nil)
		},
		func() {
			_, _ = owners.ReleaseControlOwner(authorizedContext(), nativeMember, teamup.ControlOwner{})
			_ = owners.releaseCount()
		},
		func() {
			_, _ = owners.ClaimControlOwner(authorizedContext(), teamup.ClaimControlOwnerRequest{SubjectNamespace: "codex", SubjectValue: nativeThread})
		},
	} {
		tasks.Add(1)
		go func(action func()) {
			defer tasks.Done()
			<-start
			for range 100 {
				action()
			}
		}(action)
	}
	close(start)
	tasks.Wait()
	if got := owners.releaseCount(); got != 100 {
		t.Fatalf("release calls = %d", got)
	}
}

type uncertainClaudeResumeRuntime struct{ *fakeClaudeRuntime }

func (runtime *uncertainClaudeResumeRuntime) LaunchResume(context.Context, RegisteredBinding, config.Profile, string, string) (ClaudeController, error) {
	runtime.launchedResume++
	return nil, errors.New("launch receipt lost; process outcome unavailable")
}

func TestClaudeResumeWithoutExitHandleKeepsExactNewClaim(t *testing.T) {
	manager, state, runtime := claudeManagerFixture(t)
	created := successfulProjection(t, manager.Spawn(authorizedContext(), SpawnRequest{CommandID: testCommand, InputDigest: testDigest("claude-no-handle-spawn"), Input: operations.SpawnInput{HarnessID: "claude", ProfileID: "claude"}}))
	released := successfulProjection(t, manager.Mutate(authorizedContext(), MutationRequest{CommandID: "cmd_claude_old_release", InputDigest: testDigest("claude-no-handle-release"), Operation: "controller.release", Input: operations.MutationInput{BindingID: created.BindingID, ExpectedRevision: created.Revision}}))
	manager.claudeRuntime = &uncertainClaudeResumeRuntime{runtime}
	outcome := manager.Mutate(authorizedContext(), MutationRequest{CommandID: "cmd_claude_uncertain_resume", InputDigest: testDigest("claude-no-handle-resume"), Operation: "controller.acquire", Input: operations.MutationInput{BindingID: created.BindingID, ExpectedRevision: released.Revision}})
	binding, err := state.Get(authorizedContext(), created.BindingID)
	owners := manager.owners.(*fakeControlOwnerClient)
	if err != nil || outcome.Terminal != "outcome_unknown" || runtime.launchedResume != 1 || binding.ControlOwner == nil || binding.ControlOwner.ControlMode != "managed" || binding.ControlOwner.Revision != 2 || binding.ControlOwner.AcquisitionID == testCommand+"/1" || binding.PendingOwnerRelease != nil || owners.releaseCalls != 1 {
		t.Fatalf("missing exit handle fabricated handback: outcome=%+v binding=%+v err=%v", outcome, binding, err)
	}
}

func TestRestartCannotReleaseClaimOrInventExitFromReservedJournal(t *testing.T) {
	manager, state, runtime := nativeManagerFixture(t)
	profile := manager.config.Profiles["default"]
	snapshot, err := encodeProfileSnapshot(profile, nativeAccount)
	if err != nil {
		t.Fatal(err)
	}
	binding, _, _, err := state.CreateEnroll(authorizedContext(), store.EnrollRequest{CommandID: testCommand, InputDigest: testDigest("restart-claimed-reservation"), ProfileID: "default", AdapterID: config.CodexAdapterID, AdapterVersion: "1", SubjectNamespace: "codex", ProfileSnapshot: snapshot, NativeLocator: nativeThread, RequestedSettings: requestedSettings(profile, nativeAccount)})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := manager.claimControl(authorizedContext(), testCommand, binding.ID, "Exact reserved worker"); err != nil {
		t.Fatal(err)
	}
	if err := manager.ReconcileRestart(authorizedContext()); err != nil {
		t.Fatal(err)
	}
	binding, err = state.Get(authorizedContext(), binding.ID)
	journal, found, journalErr := state.Journal(authorizedContext(), testCommand)
	owners := manager.owners.(*fakeControlOwnerClient)
	if err != nil || journalErr != nil || !found || journal.Terminal != "outcome_unknown" || binding.ControlOwner == nil || binding.ControlOwner.ControlMode != "managed" || runtime.launched != 0 || owners.releaseCalls != 0 || binding.ControllerState != "unknown" {
		t.Fatalf("restart inferred native exit: %+v %+v err=%v %v", binding, journal, err, journalErr)
	}
}

func TestManagedDisplayNameDistinguishesSharedPreset(t *testing.T) {
	first := managedDisplayName("mini", "codex", "6b3624ae-2b92-46f0-8d6f-3f50c5f201a5")
	second := managedDisplayName("mini", "codex", "e53460c9-9e12-47db-8789-4ebd5fadd8b4")
	if first != "mini 6b3624ae" || second != "mini e53460c9" {
		t.Fatalf("display names = %q, %q", first, second)
	}
	if got := managedDisplayName("mini", "codex", "abc"); got != "mini abc" {
		t.Fatalf("short locator name = %q", got)
	}
	if got := managedDisplayName("mini", "codex", ""); got != "mini" {
		t.Fatalf("missing locator name = %q", got)
	}
}

func TestManagedDisplayNameUsesTheAppWithoutAPreset(t *testing.T) {
	for _, item := range []struct{ namespace, want string }{
		{"codex", "Codex 019a3f12"}, {"claude", "Claude 019a3f12"}, {"copilot", "Copilot 019a3f12"},
		{"opencode", "OpenCode 019a3f12"}, {"antigravity/conversation-v1", "antigravity 019a3f12"},
	} {
		if got := managedDisplayName(directProfileID, item.namespace, "019a3f12-77aa"); got != item.want {
			t.Fatalf("%s: display name = %q, want %q", item.namespace, got, item.want)
		}
	}
}

// A name and description given with a spawn create the member with them, in
// the claim itself (owner, 2026-10-14; review: closing the dialog must not
// lose them). The prepared claim persists them, so a replay after a lost
// reply carries the same details.
func TestSpawnMemberDetailsSeedTheClaimAndSurviveItsReplay(t *testing.T) {
	manager, state, _ := nativeManagerFixture(t)
	owners := manager.owners.(*fakeControlOwnerClient)
	owners.setClaimFailure(errors.New("claim receipt lost"), false)
	name, description := "Reviewer — UI", "Reviews landed Web UI batches"
	outcome := manager.Spawn(authorizedContext(), SpawnRequest{CommandID: testCommand, InputDigest: testDigest("member-details"),
		Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default", MemberDetails: operations.MemberDetails{DisplayName: &name, Description: &description}}})
	if outcome.Terminal != "outcome_unknown" || len(owners.claimRequests) == 0 {
		t.Fatalf("outcome=%+v claims=%d", outcome, len(owners.claimRequests))
	}
	during := len(owners.claimRequests)
	if _, held := manager.memberDetails.Load(testCommand); held {
		t.Fatal("member details outlived their command")
	}
	owners.setClaimFailure(nil, false)
	manager.reconcileControlCleanup(authorizedContext())
	if len(owners.claimRequests) <= during {
		t.Fatalf("claim was not replayed after the command: %d", len(owners.claimRequests))
	}
	// Every claim, in the command and in the later reconciliation replay
	// from the persisted claim, carries the requested details.
	for _, claim := range owners.claimRequests {
		if claim.DisplayName != name || claim.Description == nil || *claim.Description != description {
			t.Fatalf("a claim lost the member details: %+v", claim)
		}
	}
	if binding, err := state.GetByOrigin(authorizedContext(), testCommand); err != nil || binding.PendingControlClaim != nil {
		t.Fatalf("claim did not settle: %+v err=%v", binding, err)
	}
}

func TestSpawnWithoutMemberDetailsKeepsTheDefaultName(t *testing.T) {
	manager, _, _ := nativeManagerFixture(t)
	owners := manager.owners.(*fakeControlOwnerClient)
	_ = manager.Spawn(authorizedContext(), SpawnRequest{CommandID: testCommand, InputDigest: testDigest("no-member-details"), Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"}})
	if len(owners.claimRequests) == 0 || owners.claimRequests[0].Description != nil || !strings.HasPrefix(owners.claimRequests[0].DisplayName, "default ") {
		t.Fatalf("default claim = %+v", owners.claimRequests)
	}
}
