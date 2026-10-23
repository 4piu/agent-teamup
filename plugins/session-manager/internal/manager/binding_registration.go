package manager

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/service"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

// Registration is before native effects. Even an uncertain HTTP response
// cannot make this a native-effect uncertainty: the exact registration replays.
type registrationFailure struct{ cause error }

func (e *registrationFailure) Error() string { return e.cause.Error() }
func (e *registrationFailure) Unwrap() error { return e.cause }

type registrationStateError struct {
	cause error
	code  string
}

func (e *registrationStateError) Error() string { return e.cause.Error() }
func (e *registrationStateError) Unwrap() error { return e.cause }

func localRegistrationError(err error) error {
	return &registrationStateError{cause: err, code: "local_state_unavailable"}
}

func registrationOutcome(err error) service.Outcome {
	var state *registrationStateError
	if errors.As(err, &state) {
		return failure(state.code, "binding launch authority was not established: "+state.Error())
	}
	var response *teamup.ResponseError
	if errors.As(err, &response) && response.Status >= 400 && response.Status < 500 && response.Code != "" {
		return failure(response.Code, "binding registration or confirmation was refused before native launch")
	}
	return failure("registration_unavailable", "binding registration or confirmation was unavailable; no native launch was attempted")
}

type reservationReplay struct{ outcome service.Outcome }

func (r *reservationReplay) Error() string { return "pre-journal reservation already finished" }

func reservationOutcome(r store.BindingReservation) service.Outcome {
	terminal := "failed"
	if r.State == "launch_unresolved" {
		terminal = "outcome_unknown"
	}
	return service.Outcome{Terminal: terminal, Code: r.TerminalCode, Summary: r.TerminalSummary}
}

type BindingRegistrationClient interface {
	RegisterBinding(context.Context, teamup.BindingRegistration) (teamup.BindingRegistrationResult, error)
}

type launchLifetime struct{ ended atomic.Bool }

// RegisteredBinding is transient authority, never reconstructed from a binding
// ID or a persisted response. It is issued only after this lifetime confirms
// the exact registration. Runtime entries reject the zero or ended capability.
type RegisteredBinding struct {
	bindingID string
	lifetime  *launchLifetime
	scope     *registeredBindingScope
}

type registeredBindingScope struct {
	bindingID string
	manager   *NativeManager
	runtime   any
}

func (r RegisteredBinding) validate(runtime ...any) error {
	if r.bindingID == "" || r.lifetime == nil || r.lifetime.ended.Load() || r.scope == nil || r.scope.bindingID != r.bindingID ||
		(r.scope.manager != nil && r.scope.manager.launchLifetime != r.lifetime) ||
		(len(runtime) > 0 && r.scope.runtime != runtime[0]) {
		return errors.New("current registered binding authority is required")
	}
	return nil
}

func (manager *NativeManager) SetBindingRegistrationClient(client BindingRegistrationClient) {
	manager.registrationClient = client
}

func (a *nativeAcquisition) registerBinding(ctx context.Context, bindingID string) (err error) {
	defer func() {
		if err != nil {
			err = &registrationFailure{err}
		}
	}()
	a.bindingID = bindingID
	binding, err := a.manager.store.Get(ctx, bindingID)
	if err != nil {
		return localRegistrationError(err)
	}
	a.authority, err = a.manager.registerCreatedBinding(ctx, a.commandID, binding)
	return err
}

func (a *nativeAcquisition) ensureAuthority(ctx context.Context) error {
	if a.reservation != nil {
		return a.authority.validate()
	}
	if a.bindingID == "" {
		return errors.New("binding is required before worker launch")
	}
	return a.registerBinding(ctx, a.bindingID)
}

type commandFlight struct {
	lock sync.Mutex
	refs int
}

func (manager *NativeManager) singleCommand(id string) func() {
	manager.commandFlightMu.Lock()
	if manager.commandFlights == nil {
		manager.commandFlights = make(map[string]*commandFlight)
	}
	flight := manager.commandFlights[id]
	if flight == nil {
		flight = &commandFlight{}
		manager.commandFlights[id] = flight
	}
	flight.refs++ // Includes waiters, so nobody can replace their lock.
	manager.commandFlightMu.Unlock()
	flight.lock.Lock()
	return func() {
		flight.lock.Unlock()
		manager.commandFlightMu.Lock()
		flight.refs--
		if flight.refs == 0 {
			delete(manager.commandFlights, id)
		}
		manager.commandFlightMu.Unlock()
	}
}

func (manager *NativeManager) registerCreatedBinding(ctx context.Context, commandID string, binding store.Binding) (RegisteredBinding, error) {
	if manager.registrationClient == nil {
		return RegisteredBinding{}, errors.New("binding registration client is unavailable")
	}
	if claim := binding.PendingControlClaim; claim != nil {
		if claim.NativeExited {
			manager.reconcileBindingControlCleanup(ctx, binding)
			var err error
			binding, err = manager.store.Get(ctx, binding.ID)
			if err != nil {
				return RegisteredBinding{}, localRegistrationError(err)
			}
		}
		if binding.PendingControlClaim != nil {
			return RegisteredBinding{}, &registrationStateError{cause: errors.New("the exact prior ownership claim remains unresolved"), code: "claim_repair_pending"}
		}
	}
	r, err := manager.store.BindingRegistration(ctx, binding.ID)
	if err != nil {
		return RegisteredBinding{}, localRegistrationError(err)
	}
	if strings.HasPrefix(commandID, "cmd_manager_recovery_") {
		if err = manager.ensureRecoveryAuthority(ctx, commandID, binding, r); err != nil {
			return RegisteredBinding{}, err
		}
	}
	authority, err := manager.commandEffectAuthority(ctx, commandID)
	if err != nil {
		return RegisteredBinding{}, err
	}
	request := teamup.BindingRegistration{Mode: "confirm", BindingID: binding.ID, ExpectedOrigin: r.Origin, AllowLegacyAdoption: r.Origin == "legacy", EffectAuthority: authority}
	if r.MemberID != "" {
		member := r.MemberID
		request.MemberID = &member
	}
	if r.MemberEpoch != 0 {
		epoch := r.MemberEpoch
		request.ExpectedMemberEpoch = &epoch
	}
	if !r.Registered && r.Origin != "legacy" {
		request = teamup.BindingRegistration{Mode: "new", BindingID: binding.ID, Origin: r.Origin, CommandID: binding.OriginCommandID, EffectAuthority: authority}
		if r.Origin == "enroll" {
			request.Subject = &teamup.BindingSubject{Namespace: binding.SubjectNamespace, Value: binding.NativeLocator}
		}
	}
	result, err := manager.registrationClient.RegisterBinding(ctx, request)
	if err != nil {
		return RegisteredBinding{}, err
	}
	member, epoch := registrationLink(result)
	if err = manager.store.RecordBindingRegistration(ctx, binding.ID, result.Origin, member, epoch); err != nil {
		return RegisteredBinding{}, localRegistrationError(err)
	}
	// New-mode replies are immutable replay snapshots, not fresh authority.
	// Always confirm the just-persisted link before crossing an effect boundary.
	if request.Mode == "new" {
		return manager.registerCreatedBinding(ctx, commandID, binding)
	}
	return manager.launchAuthority(binding.ID, binding.AdapterID), nil
}

func (manager *NativeManager) launchAuthority(bindingID, adapter string) RegisteredBinding {
	var runtime any
	switch adapter {
	case "codex-app-server":
		runtime = manager.runtime
	case "claude-stream-json":
		runtime = manager.claudeRuntime
	case "copilot-acp":
		runtime = manager.copilotRuntime
	case "cursor-acp":
		runtime = manager.cursorRuntime
	case "opencode-service":
		runtime = manager.openCodeRuntime
	default:
		runtime = manager.candidateRuntimes[adapter]
	}
	return RegisteredBinding{bindingID: bindingID, lifetime: manager.launchLifetime, scope: &registeredBindingScope{bindingID: bindingID, manager: manager, runtime: runtime}}
}

func (a *nativeAcquisition) beforeLaunch(ctx context.Context, inspection bool) error {
	if err := a.authority.validate(); err != nil {
		return err
	}
	if a.reservation != nil {
		return nil
	} // Its attempt is already write-ahead.
	if a.launchAttempt != nil {
		return errors.New("worker launch already attempted")
	}
	purpose := "worker"
	if inspection {
		purpose = "inspection"
	}
	attempt, owner, err := a.manager.store.BeginWorkerLaunch(ctx, a.bindingID, a.commandID, purpose)
	if err != nil {
		return err
	}
	a.launchAttempt, a.launchOwner = &attempt, owner
	// The hold is launch authority. Without it no process starts, so the
	// attempt closes now with never-started proof.
	if holdErr := a.manager.openHold(ctx, launchHoldID(attempt.ID)); holdErr != nil {
		persist, cancel := persistenceContext(context.Background())
		defer cancel()
		if finishErr := a.manager.store.FinishWorkerLaunchNotStarted(persist, attempt.ID, owner, notStartedBecause(holdErr)); finishErr == nil {
			a.launchAttempt.State = "closed"
		} else {
			holdErr = errors.Join(holdErr, finishErr)
		}
		a.manager.sweepQuietly()
		return holdErr
	}
	return nil
}

func (a *nativeAcquisition) finishLaunchAttempt() (result error) {
	if a.launchAttempt == nil || a.launchAttempt.State != "attempted" {
		return nil
	}
	defer a.manager.sweepQuietly()
	if err := a.captureFailedLaunch(); err != nil {
		return err
	}
	if nativeprocess.NeverStarted(a.launchError) {
		ctx, cancel := persistenceContext(context.Background())
		defer cancel()
		err := a.manager.store.FinishWorkerLaunchNotStarted(ctx, a.launchAttempt.ID, a.launchOwner, a.launchError)
		if err == nil {
			a.launchAttempt.State = "closed"
		}
		return err
	}
	a.exit.mu.Lock()
	var absent = a.launchAttempt.ProcessEvidence
	if !a.exit.verified || absent == nil || *absent != a.exit.processIdentity {
		absent = nil
	}
	a.exit.mu.Unlock()
	ctx, cancel := persistenceContext(context.Background())
	defer cancel()
	err := a.manager.store.FinishWorkerLaunch(ctx, a.launchAttempt.ID, a.launchOwner, absent)
	if err == nil {
		a.launchAttempt.State = "unresolved"
		if absent != nil {
			a.launchAttempt.State = "closed"
		}
	}
	return err
}

func registrationLink(r teamup.BindingRegistrationResult) (string, int64) {
	if r.MemberID == nil || r.MemberEpoch == nil {
		return "", 0
	}
	return *r.MemberID, *r.MemberEpoch
}

type reservationLaunch struct {
	reservation store.BindingReservation
	attempt     store.ReservationAttempt
}

func (a *nativeAcquisition) beginReservation(ctx context.Context, request store.BindingReservationRequest) (err error) {
	m := a.manager
	if m.registrationClient == nil {
		return &registrationFailure{errors.New("binding registration client is unavailable")}
	}
	r, _, err := m.store.ReserveBinding(ctx, request)
	if err != nil {
		return err
	}
	a.reservation = &reservationLaunch{reservation: r}
	if r.State == "failed" || r.State == "launch_unresolved" {
		return &reservationReplay{reservationOutcome(r)}
	}
	if r.State == "reserved" {
		authority, err := reservationEffectAuthority(r)
		if err != nil {
			return &registrationFailure{err}
		}
		wire := teamup.BindingRegistration{Mode: "new", BindingID: r.BindingID, Origin: "spawn", CommandID: r.CommandID, EffectAuthority: authority}
		if r.Operation == "worker.enroll" {
			wire.Origin = "enroll"
			wire.Subject = &teamup.BindingSubject{Namespace: r.SubjectNamespace, Value: r.NativeLocator}
		}
		response, err := m.registrationClient.RegisterBinding(ctx, wire)
		if err != nil {
			return &registrationFailure{err}
		}
		member, epoch := registrationLink(response)
		persist, cancel := persistenceContext(ctx)
		err = m.store.RegisterReservation(persist, r.CommandID, member, epoch)
		cancel()
		if err != nil {
			return err
		}
		r, _, err = m.store.BindingReservation(ctx, r.CommandID)
		if err != nil {
			return err
		}
		a.reservation.reservation = r
	}
	confirmation, err := reservationConfirmation(r)
	if err != nil {
		return err
	}
	if confirmation.EffectAuthority, err = reservationEffectAuthority(r); err != nil {
		return &registrationFailure{err}
	}
	if _, err = m.registrationClient.RegisterBinding(ctx, confirmation); err != nil {
		return &registrationFailure{err}
	}
	a.authority = m.launchAuthority(r.BindingID, r.AdapterID)
	// The hold is launch authority: without it nothing starts, and the
	// unattempted reservation settles as failed.
	if err := m.openHold(ctx, reservationHoldID(r.CommandID)); err != nil {
		return err
	}
	persist, cancel := persistenceContext(ctx)
	defer cancel()
	a.reservation.attempt, err = m.store.AttemptReservation(persist, r.CommandID)
	return err
}

// settleReservation runs after controller cleanup and changes only pre-journal
// attempts. A consumed attempt belongs to its journal from then on.
func (a *nativeAcquisition) settleReservation(ctx context.Context, outcome service.Outcome) service.Outcome {
	if a.reservation == nil {
		return outcome
	}
	defer a.manager.sweepQuietly()
	persist, cancel := persistenceContext(ctx)
	defer cancel()
	r, found, err := a.manager.store.BindingReservation(persist, a.commandID)
	if err != nil || !found {
		return service.Outcome{Terminal: "outcome_unknown", Code: "state_unknown", Summary: "the pre-journal launch outcome could not be recorded"}
	}
	if r.State == "consumed" {
		return outcome
	}
	if r.State == "failed" || r.State == "launch_unresolved" {
		return reservationOutcome(r)
	}
	if err := a.captureFailedLaunch(); err != nil {
		return service.Outcome{Terminal: "outcome_unknown", Code: "state_unknown", Summary: "failed launch evidence could not be persisted"}
	}
	r, _, err = a.manager.store.BindingReservation(persist, a.commandID)
	if err != nil {
		return service.Outcome{Terminal: "outcome_unknown", Code: "state_unknown", Summary: "failed launch evidence could not be read"}
	}
	code, summary := outcome.Code, outcome.Summary
	if code == "" {
		code = "state_unknown"
	}
	if summary == "" {
		summary = "the pre-journal launch did not finish"
	}
	a.exit.mu.Lock()
	identity, verified := a.exit.processIdentity, a.exit.verified
	a.exit.mu.Unlock()
	var absent = r.ProcessEvidence
	if !verified || absent == nil || *absent != identity {
		absent = nil
	}
	if nativeprocess.NeverStarted(a.launchError) {
		err = a.manager.store.FinishReservationNotStarted(persist, a.commandID, a.reservation.attempt, a.launchError, code, summary)
	} else {
		err = a.manager.store.FinishReservation(persist, a.commandID, a.reservation.attempt, code, summary, absent)
	}
	if err != nil {
		return service.Outcome{Terminal: "outcome_unknown", Code: "state_unknown", Summary: "the pre-journal launch outcome could not be recorded"}
	}
	r, _, err = a.manager.store.BindingReservation(persist, a.commandID)
	if err != nil {
		return service.Outcome{Terminal: "outcome_unknown", Code: "state_unknown", Summary: "the pre-journal launch outcome could not be read"}
	}
	if r.State == "launch_unresolved" {
		return service.Outcome{Terminal: "outcome_unknown", Code: r.TerminalCode, Summary: r.TerminalSummary}
	}
	return service.Outcome{Terminal: "failed", Code: r.TerminalCode, Summary: r.TerminalSummary}
}

// A runtime can fail after starting and cleaning its controller, so it must
// preserve the exact pre-cleanup identity on the error rather than losing it
// with a nil handle. Observation of that identity never invokes a new effect.
func (a *nativeAcquisition) captureFailedLaunch() error {
	identity, ok := nativeprocess.FailedLaunchIdentity(a.launchError)
	if !ok {
		return nil
	}
	a.exit.mu.Lock()
	defer a.exit.mu.Unlock()
	if a.exit.processCaptureAttempted {
		return a.exit.processCaptureError
	}
	ctx, cancel := persistenceContext(context.Background())
	defer cancel()
	var err error
	if a.reservation != nil {
		err = a.manager.store.RecordReservationProcess(ctx, a.commandID, a.reservation.attempt, identity)
	}
	if err == nil && a.launchAttempt != nil {
		err = a.manager.store.RecordWorkerLaunchProcess(ctx, a.launchAttempt.ID, a.launchOwner, identity)
		if err == nil {
			a.launchAttempt.ProcessEvidence = &identity
		}
	}
	a.exit.processCaptureAttempted, a.exit.processIdentity, a.exit.processCaptureError = true, identity, err
	if err != nil {
		return err
	}
	// Failure of observation leaves the persisted creator unresolved.
	if gone, observeErr := a.manager.processObserver.Absent(identity); observeErr == nil && gone {
		a.exit.verified = true
	}
	return nil
}

func (a *nativeAcquisition) finishLaunchFailure(ctx context.Context, summary string) service.Outcome {
	if err := a.finishLaunchAttempt(); err != nil {
		return a.manager.finishFailure(ctx, a.commandID, "outcome_unknown", "state_unknown", "failed launch ownership could not be settled")
	}
	a.exit.mu.Lock()
	gone := a.exit.verified
	a.exit.mu.Unlock()
	var settings *claudeSettingsRefusal
	if nativeprocess.NeverStarted(a.launchError) && errors.As(a.launchError, &settings) {
		return a.manager.finishFailure(ctx, a.commandID, "failed", "unsupported_configuration", settings.Error())
	}
	if nativeprocess.NeverStarted(a.launchError) || gone {
		return a.manager.finishFailure(ctx, a.commandID, "failed", "provider_unavailable", summary)
	}
	return a.manager.finishFailure(ctx, a.commandID, "outcome_unknown", "state_unknown", summary+"; native process absence is unproved")
}

// reservationEffectAuthority is the authority the reservation captured when
// its command was dispatched, before any journal exists.
func reservationEffectAuthority(r store.BindingReservation) (teamup.EffectAuthority, error) {
	if r.CoreAuthorityEpoch < 1 {
		return teamup.EffectAuthority{}, &registrationStateError{cause: errors.New("the reservation has no core effect authority"), code: "effect_authority_missing"}
	}
	return teamup.EffectAuthority{CommandID: r.CommandID, Epoch: r.CoreAuthorityEpoch}, nil
}

// RecoveryAuthorityClient registers an automatic recovery as an effect creator.
type RecoveryAuthorityClient interface {
	RegisterRecoveryAuthority(context.Context, teamup.RecoveryAuthorityRequest) (teamup.EffectAuthority, error)
}

func (manager *NativeManager) SetRecoveryAuthorityClient(client RecoveryAuthorityClient) {
	manager.recoveryAuthorities = client
}

// ensureRecoveryAuthority registers the recovery journal with the core before
// any native or room effect. The journal and its reservation hold are
// committed first; a lost reply is retried with the same journal and body,
// never with a fresh creator.
func (manager *NativeManager) ensureRecoveryAuthority(ctx context.Context, commandID string, binding store.Binding, registration store.BindingRegistration) error {
	if _, found, err := manager.store.CoreAuthorityEpoch(ctx, commandID); err != nil {
		return localRegistrationError(err)
	} else if found {
		return nil
	}
	if manager.recoveryAuthorities == nil {
		return &registrationStateError{cause: errors.New("the recovery authority client is unavailable"), code: "registration_unavailable"}
	}
	journal, found, err := manager.store.Journal(ctx, commandID)
	if err != nil || !found || journal.Origin != store.JournalOriginManagerRecovery || !journal.HasServiceContext {
		return localRegistrationError(errors.Join(errors.New("the recovery journal has no recorded service context"), err))
	}
	source := binding.ControlOwner
	if source == nil || source.ControlMode != "byoc" || registration.MemberID == "" || registration.MemberEpoch < 1 {
		return &registrationStateError{cause: errors.New("the recovery source owner or member incarnation is not recorded"), code: "local_state_unavailable"}
	}
	holdID := reservationHoldID(commandID)
	if err = manager.openHold(ctx, holdID); err != nil {
		return err
	}
	authority, err := manager.recoveryAuthorities.RegisterRecoveryAuthority(ctx, teamup.RecoveryAuthorityRequest{
		CommandID: commandID, BindingID: binding.ID, BindingRevision: journal.TargetRevision,
		MemberID: registration.MemberID, MemberEpoch: registration.MemberEpoch, SourceOwner: wireOwner(*source),
		ServiceContext: teamup.RecoveryServiceContext{ServiceID: journal.ServiceID, EnablementRevision: journal.EnablementRevision, IntentionalStopCount: journal.IntentionalStopCount},
		HoldID:         holdID,
	})
	if err != nil {
		return err
	}
	if err = manager.store.RecordRecoveryAuthority(ctx, commandID, authority.Epoch); err != nil {
		return localRegistrationError(err)
	}
	return nil
}
