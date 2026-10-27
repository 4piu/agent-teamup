// Package manager composes the public operation contract with plugin-owned
// state and native mutation orchestration.
package manager

import (
	"context"
	"errors"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/conversation"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/history"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/processfacts"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/service"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

type SpawnRequest struct {
	// CreationSequence is the room event sequence at which the command was
	// created; the configuration in force must cover it.
	CreationSequence int64
	CommandID        string
	InputDigest      string
	Input            operations.SpawnInput
}

type EnrollRequest struct {
	CreationSequence int64
	CommandID        string
	InputDigest      string
	Input            operations.EnrollInput
}

type MutationRequest struct {
	CommandID     string
	InputDigest   string
	Operation     string
	Input         operations.MutationInput
	origin        string
	source        string
	service       *teamup.ServiceContext
	continueClear bool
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

// ConversationReader answers the read operations over a worker's turn log and
// native history.
type ConversationReader interface {
	Turns(ctx context.Context, bindingID string, limit int, cursor string) (conversation.TurnsPage, error)
	Conversation(ctx context.Context, bindingID string, limit int, cursor string) (conversation.ConversationPage, error)
	Item(ctx context.Context, bindingID, turnKey, itemID string) (history.Item, error)
}

type Handler struct {
	Queries operations.QueryStore
	Mutator Mutator
	// Conversations serves worker.turns, worker.conversation and
	// worker.conversation-item; without it they are unsupported.
	Conversations ConversationReader
	// Messages serves the direct-message operations; without it they are
	// unsupported.
	Messages  DirectMessenger
	Processes interface {
		Processes(context.Context, string, bool, int, string) (processfacts.Page, error)
		Summary(store.Binding) (processfacts.Summary, bool)
	}
}

func (handler Handler) Handle(ctx context.Context, command teamup.Command) service.Outcome {
	if handler.Queries == nil || handler.Mutator == nil {
		return failure("internal_error", "session manager is not initialized")
	}
	// The conversation reads admit a coordinator the core resolved; every other
	// operation is the operator's alone. The role is the core's resolution and
	// is not re-derived here.
	if command.RequesterRole != "operator" && !(command.RequesterRole == "coordinator" && coordinatorOperation(command.OperationID)) {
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
	creates := command.OperationID == "worker.spawn" || command.OperationID == "worker.enroll" || command.OperationID == "controller.acquire" || command.OperationID == "worker.clear"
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
		if err == nil && handler.Processes != nil {
			for i := range result.Bindings {
				binding, e := handler.Queries.Get(ctx, result.Bindings[i].BindingID)
				if e == nil {
					if summary, ok := handler.Processes.Summary(binding); ok {
						result.Bindings[i].ProcessSummary = &summary
					}
				}
			}
		}
		return queryOutcome(result, err)
	case "worker.processes":
		if handler.Processes == nil {
			return failure("unsupported_operation", "process observation is unavailable")
		}
		input, _, err := operations.DecodeProcesses(command.Arguments)
		if err != nil {
			return invalidArguments()
		}
		cursor := ""
		if input.Cursor != nil {
			cursor = *input.Cursor
		}
		result, err := handler.Processes.Processes(ctx, input.BindingID, input.Fresh, input.Limit, cursor)
		if err != nil {
			if errors.Is(err, processfacts.ErrInvalidCursor) {
				return invalidArguments()
			}
			if errors.Is(err, processfacts.ErrScanChanged) {
				return failure("scan_changed", "the process snapshot changed; restart paging")
			}
			if errors.Is(err, ErrProcessSnapshotUnavailable) {
				return failure("process_snapshot_unavailable", "process facts are unavailable for the worker's current state")
			}
			if err.Error() == "os_unsupported" {
				return failure("os_unsupported", "process facts are unavailable on this operating system")
			}
		}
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
		return validateMutationOutcome(handler.Mutator.Spawn(ctx, SpawnRequest{CreationSequence: command.CreationSequence, CommandID: command.ID, InputDigest: digest, Input: input}))
	case "worker.enroll":
		input, digest, err := operations.DecodeEnroll(command.Arguments)
		if err != nil {
			return invalidArguments()
		}
		return validateMutationOutcome(handler.Mutator.Enroll(ctx, EnrollRequest{CreationSequence: command.CreationSequence, CommandID: command.ID, InputDigest: digest, Input: input}))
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
	case "worker.turns", "worker.conversation", "worker.conversation-item":
		return handler.conversation(ctx, command)
	case "worker.message", "worker.message-cancel", "worker.message-discard", "worker.message-resend", "worker.message-steer":
		return handler.message(ctx, command)
	case "controller.acquire", "controller.release", "controller.pause", "controller.stop-task", "worker.clear", "worker.compact":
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
		"worker.cancel", "worker.close-unresolved", "worker.clear", "worker.compact":
		return true, true
	case "worker.list", "worker.processes", "worker.inspect", "worker.configure-options", "worker.spawn-options", "worker.enroll-candidates",
		"worker.turns", "worker.conversation", "worker.conversation-item":
		return false, true
	case "worker.message", "worker.message-cancel", "worker.message-discard", "worker.message-resend", "worker.message-steer":
		return true, true
	default:
		return false, false
	}
}

func conversationOperation(id string) bool {
	return id == "worker.turns" || id == "worker.conversation" || id == "worker.conversation-item"
}

func messageOperation(id string) bool {
	switch id {
	case "worker.message", "worker.message-cancel", "worker.message-discard", "worker.message-resend", "worker.message-steer":
		return true
	}
	return false
}

// coordinatorOperation: the operations a coordinator the core resolved may call.
func coordinatorOperation(id string) bool {
	return conversationOperation(id) || messageOperation(id) || id == "worker.processes" || id == "worker.spawn" || id == "worker.enroll" || id == "worker.remove" || id == "worker.clear" || id == "worker.compact"
}

// conversation serves the three read operations. A history that cannot be read
// is a result that says so, never an empty conversation.
func (handler Handler) conversation(ctx context.Context, command teamup.Command) service.Outcome {
	if handler.Conversations == nil {
		return failure("unsupported_operation", "the requested operation is not supported")
	}
	switch command.OperationID {
	case "worker.turns":
		input, _, err := operations.DecodeTurns(command.Arguments)
		if err != nil {
			return invalidArguments()
		}
		cursor := ""
		if input.Cursor != nil {
			cursor = *input.Cursor
		}
		result, err := handler.Conversations.Turns(ctx, input.BindingID, operations.PageLimit(input.Limit), cursor)
		return conversationOutcome(result, err)
	case "worker.conversation":
		input, _, err := operations.DecodeConversation(command.Arguments)
		if err != nil {
			return invalidArguments()
		}
		cursor := ""
		if input.Cursor != nil {
			cursor = *input.Cursor
		}
		result, err := handler.Conversations.Conversation(ctx, input.BindingID, operations.PageLimit(input.Limit), cursor)
		return conversationOutcome(result, err)
	default:
		input, _, err := operations.DecodeConversationItem(command.Arguments)
		if err != nil {
			return invalidArguments()
		}
		item, err := handler.Conversations.Item(ctx, input.BindingID, input.TurnKey, input.ItemID)
		result := ItemResult{BindingID: input.BindingID, TurnKey: input.TurnKey}
		var tooLarge history.ItemTooLarge
		var unavailable history.UnavailableError
		switch {
		case err == nil:
			result.Item = &item
		case errors.As(err, &tooLarge):
			result.TooLarge = &TooLarge{Bytes: tooLarge.Bytes, Budget: tooLarge.Budget}
		case errors.As(err, &unavailable):
			result.Unavailable = &unavailable.Unavailable
		case errors.Is(err, history.ErrItemNotFound):
			return failure("item_not_found", "the item is not in the native history")
		default:
			return conversationOutcome(nil, err)
		}
		return service.Outcome{Terminal: "succeeded", Result: result}
	}
}

// ItemResult is one item read whole; exactly one of Item, TooLarge and
// Unavailable is set.
type ItemResult struct {
	BindingID   string               `json:"binding_id"`
	TurnKey     string               `json:"turn_key"`
	Item        *history.Item        `json:"item"`
	TooLarge    *TooLarge            `json:"too_large"`
	Unavailable *history.Unavailable `json:"unavailable"`
}

// TooLarge says an item exceeds the response budget, and by how much.
type TooLarge struct {
	Bytes  int64 `json:"bytes"`
	Budget int64 `json:"budget"`
}

// message serves the direct-message operations for the operator or the
// coordinator the core resolved. The requester's member ID is the author.
func (handler Handler) message(ctx context.Context, command teamup.Command) service.Outcome {
	if handler.Messages == nil {
		return failure("unsupported_operation", "the requested operation is not supported")
	}
	who := Requester{Role: command.RequesterRole, MemberID: command.RequesterMember}
	var result MessageResult
	var err error
	switch command.OperationID {
	case "worker.message":
		input, _, decodeErr := operations.DecodeMessage(command.Arguments, handler.Messages.MessageLimit())
		if decodeErr != nil {
			return invalidArguments()
		}
		result, err = handler.Messages.SendMessage(ctx, who, input)
	case "worker.message-cancel":
		input, _, decodeErr := operations.DecodeMessageTurn(command.Arguments)
		if decodeErr != nil {
			return invalidArguments()
		}
		result, err = handler.Messages.CancelMessage(ctx, who, input)
	case "worker.message-discard":
		input, _, decodeErr := operations.DecodeMessageTurn(command.Arguments)
		if decodeErr != nil {
			return invalidArguments()
		}
		result, err = handler.Messages.DiscardMessage(ctx, who, input)
	case "worker.message-steer":
		input, _, decodeErr := operations.DecodeMessageSteer(command.Arguments)
		if decodeErr != nil {
			return invalidArguments()
		}
		result, err = handler.Messages.SteerMessage(ctx, who, input)
	default:
		input, _, decodeErr := operations.DecodeMessageResend(command.Arguments)
		if decodeErr != nil {
			return invalidArguments()
		}
		result, err = handler.Messages.ResendMessage(ctx, who, input)
	}
	switch {
	case err == nil:
		return service.Outcome{Terminal: "succeeded", Result: result}
	case errors.Is(err, store.ErrNotFound):
		return failure("not_found", "the binding or message does not exist")
	case errors.Is(err, ErrMessageUnsupported):
		return failure("unsupported_operation", "this harness takes no direct message")
	case errors.Is(err, ErrMessageNotManaged), errors.Is(err, store.ErrUnsafeState):
		return failure("conversation_unavailable", "the worker has no managed conversation to message")
	case errors.Is(err, store.ErrWorkerRemoving):
		return failure("worker_removing", "the worker is being removed")
	case errors.Is(err, store.ErrCommandConflict):
		return failure("idempotency_conflict", "the idempotency key was used for a different request")
	case errors.Is(err, ErrSteerNotOffered):
		return failure("steer_not_offered", "steer is not offered for this worker")
	case errors.Is(err, ErrSteerDelivering):
		return failure("delivering", "the message is already being delivered")
	case errors.As(err, new(NotSteerableError)):
		var target NotSteerableError
		_ = errors.As(err, &target)
		return service.Outcome{Terminal: "failed", Code: "not_steerable", Summary: target.Reason, Result: map[string]any{"reason": target.Reason}}
	case errors.As(err, new(SteerMissedError)):
		return service.Outcome{Terminal: "failed", Code: "steer_missed", Summary: "The turn ended first; it will run next",
			Result: map[string]any{"notice": "The turn ended first; it will run next"}}
	case errors.Is(err, store.ErrNotAuthorized):
		return failure("forbidden", "only the author or an operator may change this message")
	case errors.Is(err, store.ErrDirectNotCancellable):
		return failure("not_cancellable", "only a message that is still waiting can be cancelled")
	case errors.Is(err, store.ErrPhase):
		return failure("state_conflict", "the message is not in a state this operation applies to")
	default:
		return failure("internal_error", "the direct message could not be handled")
	}
}

func conversationOutcome(result any, err error) service.Outcome {
	switch {
	case err == nil:
		return service.Outcome{Terminal: "succeeded", Result: result}
	case errors.Is(err, store.ErrNotFound):
		return failure("binding_not_found", "the requested binding does not exist")
	case errors.Is(err, conversation.ErrInvalidCursor):
		return invalidArguments()
	case errors.Is(err, conversation.ErrNoReader):
		return failure("unsupported_operation", "this harness has no readable history")
	default:
		return failure("internal_error", "the conversation could not be read")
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
