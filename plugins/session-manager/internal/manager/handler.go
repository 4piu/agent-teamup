// Package manager composes the public operation contract with plugin-owned
// state and native mutation orchestration.
package manager

import (
	"context"
	"errors"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/service"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

type SpawnRequest struct {
	CommandID   string
	InputDigest string
	Input       operations.SpawnInput
}

type EnrollRequest struct {
	CommandID   string
	InputDigest string
	Input       operations.EnrollInput
}

type MutationRequest struct {
	CommandID   string
	InputDigest string
	Operation   string
	Input       operations.MutationInput
	origin      string
	source      string
	service     *teamup.ServiceContext
}

type ConfigureOptionsRequest struct {
	Input operations.ConfigureOptionsInput
}

type SpawnOptionsRequest struct {
	Input operations.SpawnOptionsInput
}

type EnrollCandidatesRequest struct {
	Input operations.EnrollCandidatesInput
}

type ConfigureRequest struct {
	CommandID   string
	InputDigest string
	Input       operations.ConfigureInput
}

// Mutator owns all provider effects. It returns an already-classified R6
// terminal outcome because only the native adapter can distinguish definite
// rejection from uncertain effect.
type Mutator interface {
	SpawnOptions(context.Context, SpawnOptionsRequest) service.Outcome
	Spawn(context.Context, SpawnRequest) service.Outcome
	Enroll(context.Context, EnrollRequest) service.Outcome
	EnrollCandidates(context.Context, EnrollCandidatesRequest) service.Outcome
	Mutate(context.Context, MutationRequest) service.Outcome
	ConfigureOptions(context.Context, ConfigureOptionsRequest) service.Outcome
	Configure(context.Context, ConfigureRequest) service.Outcome
	Cancel(context.Context, CancelRequest) service.Outcome
	CloseUnresolved(context.Context, CloseUnresolvedRequest) service.Outcome
	Remove(context.Context, RemoveRequest) service.Outcome
}

// RemoveRequest is an operator's worker.remove v2 (P3b B4).
type RemoveRequest struct {
	CommandID, InputDigest string
	Input                  operations.RemoveInput
}

// CancelRequest is an operator's worker.cancel of an unfinished spawn.
type CancelRequest struct {
	CommandID, InputDigest string
	Input                  operations.CancelInput
}

// CloseUnresolvedRequest is an operator's worker.close-unresolved (P3b D9).
type CloseUnresolvedRequest struct {
	CommandID, InputDigest string
	Input                  operations.CloseUnresolvedInput
}

type Handler struct {
	Queries operations.QueryStore
	Mutator Mutator
}

func (handler Handler) Handle(ctx context.Context, command teamup.Command) service.Outcome {
	if handler.Queries == nil || handler.Mutator == nil {
		return failure("internal_error", "session manager is not initialized")
	}
	if command.RequesterRole != "operator" {
		return failure("forbidden", "the operation requires an operator")
	}
	if !operations.ValidCommandID(command.ID) {
		return failure("invalid_command", "the command identity is invalid")
	}
	// Exactly the published versions (service catalog and manifest): spawn 3
	// and enroll 4 carry optional member details (2026-10-14).
	wantVersion := 1
	if command.OperationID == "worker.spawn" {
		wantVersion = 3
	}
	if command.OperationID == "worker.enroll" {
		wantVersion = 4
	}
	if command.OperationID == "worker.remove" {
		wantVersion = 2
	}
	if command.OperationVersion != wantVersion {
		return failure("unsupported_operation", "the requested operation version is not supported")
	}
	expectedDestructive, known := destructiveOperation(command.OperationID)
	if !known {
		return failure("unsupported_operation", "the requested operation is not supported")
	}
	if command.Destructive != expectedDestructive {
		return failure("invalid_command", "the command safety classification is invalid")
	}
	// The core issues effect authority for exactly the commands that create a
	// room effect. Without it such a command could not register, confirm or
	// claim, so it is refused before anything is reserved.
	creates := command.OperationID == "worker.spawn" || command.OperationID == "worker.enroll" || command.OperationID == "controller.acquire"
	if authority := command.EffectAuthority; authority != nil {
		// The command's journal records the core effect epoch it was
		// dispatched with.
		if !creates || authority.CommandID != command.ID || authority.Epoch < 1 {
			return failure("invalid_command", "the command's effect authority is invalid")
		}
		ctx = store.WithCoreAuthority(ctx, authority.Epoch)
	} else if creates {
		return failure("invalid_command", "the command carries no effect authority")
	}

	switch command.OperationID {
	case "worker.spawn-options":
		input, _, err := operations.DecodeSpawnOptions(command.Arguments)
		if err != nil {
			return invalidArguments()
		}
		return validateMutationOutcome(handler.Mutator.SpawnOptions(ctx, SpawnOptionsRequest{Input: input}))
	case "worker.list":
		input, _, err := operations.DecodeList(command.Arguments)
		if err != nil {
			return invalidArguments()
		}
		result, err := operations.List(ctx, handler.Queries, input)
		return queryOutcome(result, err)
	case "worker.inspect":
		input, _, err := operations.DecodeInspect(command.Arguments)
		if err != nil {
			return invalidArguments()
		}
		result, err := operations.Inspect(ctx, handler.Queries, input)
		return queryOutcome(result, err)
	case "worker.configure-options":
		input, _, err := operations.DecodeConfigureOptions(command.Arguments)
		if err != nil {
			return invalidArguments()
		}
		return validateMutationOutcome(handler.Mutator.ConfigureOptions(ctx, ConfigureOptionsRequest{Input: input}))
	case "worker.spawn":
		input, digest, err := operations.DecodeSpawn(command.Arguments)
		if err != nil {
			return invalidArguments()
		}
		return validateMutationOutcome(handler.Mutator.Spawn(ctx, SpawnRequest{CommandID: command.ID, InputDigest: digest, Input: input}))
	case "worker.enroll":
		input, digest, err := operations.DecodeEnroll(command.Arguments)
		if err != nil {
			return invalidArguments()
		}
		return validateMutationOutcome(handler.Mutator.Enroll(ctx, EnrollRequest{CommandID: command.ID, InputDigest: digest, Input: input}))
	case "worker.enroll-candidates":
		input, _, err := operations.DecodeEnrollCandidates(command.Arguments)
		if err != nil {
			return invalidArguments()
		}
		return validateMutationOutcome(handler.Mutator.EnrollCandidates(ctx, EnrollCandidatesRequest{Input: input}))
	case "worker.configure":
		input, digest, err := operations.DecodeConfigure(command.Arguments)
		if err != nil {
			return invalidArguments()
		}
		return validateMutationOutcome(handler.Mutator.Configure(ctx, ConfigureRequest{CommandID: command.ID, InputDigest: digest, Input: input}))
	case "worker.cancel":
		input, digest, err := operations.DecodeCancel(command.Arguments)
		if err != nil {
			return invalidArguments()
		}
		return validateMutationOutcome(handler.Mutator.Cancel(ctx, CancelRequest{CommandID: command.ID, InputDigest: digest, Input: input}))
	case "worker.close-unresolved":
		input, digest, err := operations.DecodeCloseUnresolved(command.Arguments)
		if err != nil {
			return invalidArguments()
		}
		return validateMutationOutcome(handler.Mutator.CloseUnresolved(ctx, CloseUnresolvedRequest{CommandID: command.ID, InputDigest: digest, Input: input}))
	case "worker.remove":
		input, digest, err := operations.DecodeRemove(command.Arguments)
		if err != nil {
			return invalidArguments()
		}
		return validateMutationOutcome(handler.Mutator.Remove(ctx, RemoveRequest{CommandID: command.ID, InputDigest: digest, Input: input}))
	case "controller.acquire", "controller.release", "controller.pause", "controller.stop-task":
		input, digest, err := operations.DecodeMutation(command.Arguments)
		if err != nil {
			return invalidArguments()
		}
		return validateMutationOutcome(handler.Mutator.Mutate(ctx, MutationRequest{CommandID: command.ID, InputDigest: digest, Operation: command.OperationID, Input: input}))
	default:
		return failure("unsupported_operation", "the requested operation is not supported")
	}
}

func destructiveOperation(operation string) (bool, bool) {
	switch operation {
	case "worker.spawn", "worker.enroll", "worker.configure", "controller.acquire", "controller.release", "controller.pause", "controller.stop-task", "worker.remove",
		"worker.cancel", "worker.close-unresolved":
		return true, true
	case "worker.list", "worker.inspect", "worker.configure-options", "worker.spawn-options", "worker.enroll-candidates":
		return false, true
	default:
		return false, false
	}
}

func queryOutcome(result any, err error) service.Outcome {
	if err == nil {
		return service.Outcome{Terminal: "succeeded", Result: result}
	}
	if errors.Is(err, store.ErrNotFound) {
		return failure("binding_not_found", "the requested binding does not exist")
	}
	return failure("internal_error", "the stored binding could not be read")
}

func validateMutationOutcome(outcome service.Outcome) service.Outcome {
	if outcome.Fatal != nil {
		if outcome.Terminal == "" && outcome.Result == nil && outcome.Code == "" && outcome.Summary == "" {
			return outcome
		}
		return service.Outcome{Fatal: errors.Join(errors.New("native adapter returned a malformed fatal outcome"), outcome.Fatal)}
	}
	switch outcome.Terminal {
	case "succeeded":
		if outcome.Result != nil && outcome.Code == "" && outcome.Summary == "" {
			return outcome
		}
	case "failed", "outcome_unknown":
		if outcome.Result == nil && outcome.Code != "" && outcome.Summary != "" {
			return outcome
		}
	}
	return failure("internal_error", "native adapter returned an invalid outcome")
}

func invalidArguments() service.Outcome {
	return failure("invalid_arguments", "the operation arguments are invalid")
}

func failure(code, summary string) service.Outcome {
	return service.Outcome{Terminal: "failed", Code: code, Summary: summary}
}
