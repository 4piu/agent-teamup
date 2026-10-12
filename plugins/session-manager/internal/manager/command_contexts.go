package manager

import (
	"context"
	"encoding/json"
	"errors"
	"sync"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/service"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

// commandContexts maps a running command to the cancels of its flights: a
// replay may run beside the original, and a cancel reaches every one. It is
// only an accelerator: a cut-off command is refused by the store's epoch
// checks whether or not its context is cancelled, and a restart finds the
// durable cutoff without this registry.
type commandContexts struct {
	mu      sync.Mutex
	next    uint64
	flights map[string]map[uint64]context.CancelCauseFunc
}

// errCommandCutOff is the cancellation cause of a cut-off command's context.
var errCommandCutOff = errors.New("a cleanup control cut this command off")

func (contexts *commandContexts) track(ctx context.Context, commandID string) (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(ctx)
	contexts.mu.Lock()
	if contexts.flights == nil {
		contexts.flights = make(map[string]map[uint64]context.CancelCauseFunc)
	}
	if contexts.flights[commandID] == nil {
		contexts.flights[commandID] = make(map[uint64]context.CancelCauseFunc)
	}
	contexts.next++
	flight := contexts.next
	contexts.flights[commandID][flight] = cancel
	contexts.mu.Unlock()
	return ctx, func() {
		// Only this flight's registration ends; another flight of the same
		// command stays cancellable.
		contexts.mu.Lock()
		delete(contexts.flights[commandID], flight)
		if len(contexts.flights[commandID]) == 0 {
			delete(contexts.flights, commandID)
		}
		contexts.mu.Unlock()
		cancel(nil)
	}
}

// cancel cancels the named commands' contexts, if they are running here.
func (contexts *commandContexts) cancel(commandIDs ...string) {
	contexts.mu.Lock()
	defer contexts.mu.Unlock()
	for _, id := range commandIDs {
		for _, cancel := range contexts.flights[id] {
			cancel(errCommandCutOff)
		}
	}
}

// runTracked runs one command with a cancellable context. When a control cut
// the command off, its journal is ended as outcome_unknown (code cut_off)
// if the command left it open, and the command reports that instead of
// whatever its interrupted path returned: its native effects belong to the
// cleanup obligation now, never to an ordinary success. A success or
// definite failure committed before the cutoff stays, and so does its exact
// replay; for an abandon the core's forced outcome already wins over it.
func (manager *NativeManager) runTracked(ctx context.Context, commandID string, run func(context.Context) service.Outcome) service.Outcome {
	tracked, done := manager.commandContexts.track(ctx, commandID)
	outcome := run(tracked)
	done()
	// The terminal may have written a report tuple or a reconciliation.
	defer manager.wakeReconciler()
	cut, err := manager.store.CommandCutOff(ctx, commandID)
	if err != nil || !cut {
		return outcome
	}
	journal, found, err := manager.store.Journal(ctx, commandID)
	if err == nil && found && (journal.Terminal == "succeeded" || journal.Terminal == "failed") {
		// The final result stays, but a final result never proves its
		// process gone: a live recorded process is still handed off.
		manager.stopLateProcess(ctx, journal)
		return outcome
	}
	if err == nil && found && journal.Terminal == "" {
		_, _ = manager.store.Complete(ctx, commandID, "outcome_unknown", store.Patch{FailureCode: "cut_off",
			FailureSummary: "a cleanup control cut this operation off; its native effects are owned by that cleanup"})
	}
	if err == nil && found {
		manager.stopLateProcess(ctx, journal)
	}
	return service.Outcome{Terminal: "outcome_unknown", Code: "cut_off",
		Summary: "a cleanup control cut this operation off; its native effects are owned by that cleanup"}
}

func (manager *NativeManager) Spawn(ctx context.Context, request SpawnRequest) service.Outcome {
	return manager.runTracked(ctx, request.CommandID, func(ctx context.Context) service.Outcome { return manager.spawn(ctx, request) })
}

func (manager *NativeManager) Enroll(ctx context.Context, request EnrollRequest) service.Outcome {
	return manager.runTracked(ctx, request.CommandID, func(ctx context.Context) service.Outcome { return manager.enroll(ctx, request) })
}

func (manager *NativeManager) Configure(ctx context.Context, request ConfigureRequest) service.Outcome {
	return manager.runTracked(ctx, request.CommandID, func(ctx context.Context) service.Outcome { return manager.configure(ctx, request) })
}

func (manager *NativeManager) Mutate(ctx context.Context, request MutationRequest) service.Outcome {
	return manager.runTracked(ctx, request.CommandID, func(ctx context.Context) service.Outcome { return manager.mutate(ctx, request) })
}

// stopLateProcess hands a process a cut-off command left running to the
// cleanup coordinator as a late creator: linked to every open obligation
// that still covers its command (their passes stop it), or, when none does,
// fenced with late evidence and stopped by exact identity under its own new
// hold. A failed stop is retried by every removal pass.
func (manager *NativeManager) stopLateProcess(ctx context.Context, journal store.Journal) {
	record, recorded, err := manager.store.NativeProcess(ctx, journal.BindingID)
	if err != nil || !recorded || record.Exited || record.CommandID != journal.CommandID {
		return
	}
	key, err := processResourceKey(record.Identity)
	if err != nil {
		return
	}
	late, err := manager.store.RegisterLateCreator(ctx, journal.CommandID, store.ResourceProcess, key, store.ActionStop, json.RawMessage(key))
	if err != nil || !late.Recorded {
		return
	}
	if err := manager.stopLateResource(ctx, store.LateResource{ResourceID: late.ResourceID, Kind: store.ResourceProcess,
		Identity: key, Action: store.ActionStop}, nil); err != nil {
		return
	}
	_ = manager.store.MarkNativeProcessExited(ctx, journal.BindingID, record.AcquisitionID)
}
