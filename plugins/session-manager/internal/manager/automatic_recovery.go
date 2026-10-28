package manager

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/service"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

const recoveryInterval = 500 * time.Millisecond

func (manager *NativeManager) SetServiceContextClient(client ServiceContextClient) {
	manager.serviceMu.Lock()
	manager.serviceContexts = client
	manager.serviceMu.Unlock()
}

// InitializeServiceContext records the authority used by subsequent successful
// core commands. It also suppresses intent inherited across an intentional
// service stop or a different enabled generation before recovery can reserve.
//
// In a session the server start launched under the on setting, it then
// promotes every eligible binding to running intent, once; recovery resumes
// them. It never runs in refreshServiceContext, which recovery passes call
// repeatedly, so a binding the owner stops afterwards stays stopped.
func (manager *NativeManager) InitializeServiceContext(ctx context.Context) error {
	current, err := manager.refreshServiceContext(ctx)
	if err != nil {
		return err
	}
	if current.LaunchPurpose != launchServerStart {
		return nil
	}
	switch manager.config.RestartDefault() {
	case "on":
		_, err = manager.store.PromoteForServerStart(ctx, store.ServiceContext{ServiceID: current.ServiceID, EnablementRevision: current.EnablementRevision, IntentionalStopCount: current.IntentionalStopCount})
	case "off":
		_, err = manager.store.ClearForServerStart(ctx, store.ServiceContext{ServiceID: current.ServiceID, EnablementRevision: current.EnablementRevision, IntentionalStopCount: current.IntentionalStopCount})
	}

	return err
}

// The core's service-context values that allow promotion.
const (
	launchServerStart = "server_start"
)

func (manager *NativeManager) refreshServiceContext(ctx context.Context) (teamup.ServiceContext, error) {
	manager.serviceMu.RLock()
	client := manager.serviceContexts
	manager.serviceMu.RUnlock()
	if client == nil {
		return teamup.ServiceContext{}, errors.New("service context client is unavailable")
	}
	current, err := client.ServiceContext(ctx)
	if err != nil {
		return teamup.ServiceContext{}, err
	}
	baseline := store.ServiceContext{ServiceID: current.ServiceID, EnablementRevision: current.EnablementRevision, IntentionalStopCount: current.IntentionalStopCount}
	if err := manager.store.SuppressMismatchedRecovery(ctx, baseline); err != nil {
		return teamup.ServiceContext{}, err
	}
	manager.serviceMu.Lock()
	manager.serviceContext = current
	manager.hasServiceContext = true
	manager.serviceMu.Unlock()
	return current, nil
}

func (manager *NativeManager) currentStoreServiceContext() *store.ServiceContext {
	manager.serviceMu.RLock()
	defer manager.serviceMu.RUnlock()
	if !manager.hasServiceContext {
		return nil
	}
	return &store.ServiceContext{
		ServiceID: manager.serviceContext.ServiceID, EnablementRevision: manager.serviceContext.EnablementRevision,
		IntentionalStopCount: manager.serviceContext.IntentionalStopCount,
	}
}

func (manager *NativeManager) reserveMutation(ctx context.Context, request MutationRequest) (store.Binding, store.Journal, bool, error) {
	if request.continueClear {
		binding, err := manager.store.Get(ctx, request.Input.BindingID)
		if err != nil {
			return binding, store.Journal{}, false, err
		}
		journal, found, err := manager.store.Journal(ctx, request.CommandID)
		if err != nil || !found || journal.Operation != "worker.clear" || journal.Terminal != "" || journal.Phase != "reserved" || binding.ActiveCommandID != request.CommandID {
			return binding, journal, false, store.ErrPhase
		}
		return binding, journal, false, nil
	}
	origin := request.origin
	if origin == "" {
		origin = store.JournalOriginCoreCommand
	}
	serviceContext := request.service
	if serviceContext == nil {
		serviceContext = manager.currentTeamupServiceContext()
	}
	var baseline *store.ServiceContext
	if serviceContext != nil {
		baseline = &store.ServiceContext{ServiceID: serviceContext.ServiceID, EnablementRevision: serviceContext.EnablementRevision, IntentionalStopCount: serviceContext.IntentionalStopCount}
	}
	return manager.store.Reserve(ctx, store.MutationRequest{
		CommandID: request.CommandID, InputDigest: request.InputDigest, BindingID: request.Input.BindingID,
		Operation: request.Operation, ExpectedRevision: request.Input.ExpectedRevision,
		Origin: origin, SourceAcquisitionID: request.source, ServiceContext: baseline,
	})
}

func (manager *NativeManager) currentTeamupServiceContext() *teamup.ServiceContext {
	manager.serviceMu.RLock()
	defer manager.serviceMu.RUnlock()
	if !manager.hasServiceContext {
		return nil
	}
	copy := manager.serviceContext
	return &copy
}

// RunRecoveryReconciler is independent from Pause reconciliation. Native
// startups for distinct bindings run concurrently, while each source attempt
// is consumed by the store's first reservation before any adapter effect.
func (manager *NativeManager) RunRecoveryReconciler(ctx context.Context) {
	ticker := time.NewTicker(recoveryInterval)
	defer ticker.Stop()
	defer manager.recoveryWait.Wait()
	for {
		manager.runRecoveryPass(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (manager *NativeManager) runRecoveryPass(ctx context.Context) {
	// Claim and release repair completes asynchronously; sweep each pass.
	defer manager.sweepQuietly()
	if ctx.Err() != nil {
		return
	}
	manager.reconcileControlCleanup(ctx)
	manager.reconcileNativeProcesses(ctx)
	candidates, err := manager.store.ListRecoveryCandidates(ctx)
	if err != nil {
		return
	}
	if len(candidates) == 0 {
		return
	}
	current, err := manager.refreshServiceContext(ctx)
	if err != nil {
		return
	}
	for _, candidate := range candidates {
		candidate := candidate
		manager.recoveryMu.Lock()
		if manager.recoveryInFlight[candidate.ID] {
			manager.recoveryMu.Unlock()
			continue
		}
		manager.recoveryInFlight[candidate.ID] = true
		manager.recoveryMu.Unlock()
		manager.recoveryWait.Add(1)
		go func() {
			defer func() {
				manager.recoveryWait.Done()
				manager.recoveryMu.Lock()
				delete(manager.recoveryInFlight, candidate.ID)
				manager.recoveryMu.Unlock()
			}()
			manager.recoverBinding(ctx, candidate, current)
		}()
	}
}

func (manager *NativeManager) recoverBinding(ctx context.Context, binding store.Binding, current teamup.ServiceContext) {
	commandID, digest := recoveryIdentity(binding.ID, binding.DesiredSourceAcquisitionID)
	request := MutationRequest{
		CommandID: commandID, InputDigest: digest, Operation: "controller.acquire",
		Input:  operations.MutationInput{BindingID: binding.ID, ExpectedRevision: binding.Revision},
		origin: store.JournalOriginManagerRecovery, source: binding.DesiredSourceAcquisitionID, service: &current,
	}
	// Tracked like ordinary work, so a cleanup control preempts it.
	_ = manager.runTracked(ctx, commandID, func(ctx context.Context) service.Outcome { return manager.mutateController(ctx, request) })
}

func recoveryIdentity(bindingID, source string) (string, string) {
	sum := sha256.Sum256([]byte("manager-recovery\x00" + bindingID + "\x00" + source))
	encoded := hex.EncodeToString(sum[:])
	return "cmd_manager_recovery_" + encoded[:32], encoded
}
