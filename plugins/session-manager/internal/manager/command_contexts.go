package manager

import (
	"context"
	"encoding/json"
	"errors"
	"sync"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/service"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

// commandContexts maps a running command to the cancel of its context. It is
// only an accelerator: a cut-off command is refused by the store's epoch
// checks whether or not its context is cancelled, and a restart finds the
// durable cutoff without this registry.
type commandContexts struct {
	mu      sync.Mutex
	cancels map[string]context.CancelCauseFunc
}

// errCommandCutOff is the cancellation cause of a cut-off command's context.
var errCommandCutOff = errors.New("a cleanup control cut this command off")

func (contexts *commandContexts) track(ctx context.Context, commandID string) (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(ctx)
	contexts.mu.Lock()
	if contexts.cancels == nil {
		contexts.cancels = make(map[string]context.CancelCauseFunc)
	}
	contexts.cancels[commandID] = cancel
	contexts.mu.Unlock()
	return ctx, func() {
		contexts.mu.Lock()
		delete(contexts.cancels, commandID)
		contexts.mu.Unlock()
		cancel(nil)
	}
}

// cancel cancels the named commands' contexts, if they are running here.
func (contexts *commandContexts) cancel(commandIDs ...string) {
	contexts.mu.Lock()
	defer contexts.mu.Unlock()
	for _, id := range commandIDs {
		if cancel := contexts.cancels[id]; cancel != nil {
			cancel(errCommandCutOff)
		}
	}
}

// runTracked runs one command with a cancellable context. When a control cut
// the command off, its journal is ended as outcome_unknown (code cut_off)
// if the command left it open, and the command reports that instead of
// whatever its interrupted path returned: its native effects belong to the
// cleanup obligation now, never to an ordinary success.
func (manager *NativeManager) runTracked(ctx context.Context, commandID string, run func(context.Context) service.Outcome) service.Outcome {
	tracked, done := manager.commandContexts.track(ctx, commandID)
	outcome := run(tracked)
	done()
	cut, err := manager.store.CommandCutOff(ctx, commandID)
	if err != nil || !cut {
		return outcome
	}
	journal, found, err := manager.store.Journal(ctx, commandID)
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

// stopLateProcess handles a process a cut-off command left running after
// every control on its binding finished: nothing else will stop it, so it is
// registered as a late creator (fenced, with late evidence when no
// obligation still covers its command) and stopped by exact identity. While
// a control on the binding is open, its removal pass stops the process.
func (manager *NativeManager) stopLateProcess(ctx context.Context, journal store.Journal) {
	record, recorded, err := manager.store.NativeProcess(ctx, journal.BindingID)
	if err != nil || !recorded || record.Exited || record.CommandID != journal.CommandID {
		return
	}
	controls, err := manager.store.OpenBindingControls(ctx)
	if err != nil {
		return
	}
	for _, control := range controls {
		if control.BindingID == journal.BindingID && control.State == "pending" {
			return
		}
	}
	identity, err := json.Marshal(record.Identity)
	if err != nil {
		return
	}
	if _, err := manager.store.RegisterLateCreator(ctx, journal.CommandID, store.ResourceProcess, string(identity), store.ActionStop, identity); err != nil {
		return
	}
	if err := manager.terminateRecorded(record.Identity); err != nil {
		return
	}
	_ = manager.store.MarkNativeProcessExited(ctx, journal.BindingID, record.AcquisitionID)
}
