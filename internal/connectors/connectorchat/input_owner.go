package connectorchat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"
)

type InputTransport interface {
	StartInput(context.Context, string, StartInputRequest) (StartedInput, error)
	InputMessages(context.Context, string, int64, int) (InputMessagePage, error)
	FinishInput(context.Context, string, FinishInputRequest) (FinishedInput, error)
}

// ResponseError identifies an actual server rejection, not a lost response.
// Implement it on connector API errors so rejected starts need no recovery.
type ResponseError interface{ APIErrorCode() string }
type NativeInputFunc func(context.Context, DeliveryInput, []InputMessage) FinishInputRequest
type ownedInput struct {
	request       StartInputRequest
	transport     InputTransport
	input         *DeliveryInput
	proof         *FinishInputRequest
	result        *FinishedInput
	noInput       bool
	invoking      bool
	startAttempts int
}

// InputOwner serializes native execution for one logical recipient session.
// Keep this owner and operation key alive across lost HTTP responses. A new
// owner must never reconstruct native invocation permission from an old key.
type InputOwner struct {
	mu         sync.Mutex
	operations map[string]*ownedInput
}

func (owner *InputOwner) Execute(ctx context.Context, transport InputTransport, key string, start StartInputRequest, native NativeInputFunc) (FinishedInput, error) {
	owner.mu.Lock()
	defer owner.mu.Unlock()
	if transport == nil || native == nil || !ValidIdempotencyKey(key) {
		return FinishedInput{}, errors.New("input transport, native callback and stable key required")
	}
	if owner.operations == nil {
		owner.operations = make(map[string]*ownedInput)
	}
	operation := owner.operations[key]
	if operation == nil {
		operation = &ownedInput{request: start, transport: transport}
		owner.operations[key] = operation
	} else if operation.request != start {
		return FinishedInput{}, errors.New("input key reused with a different start request")
	}
	if operation.result != nil {
		return *operation.result, nil
	}
	if operation.noInput {
		return FinishedInput{}, nil
	}
	if operation.input == nil {
		operation.startAttempts++
		started, err := operation.transport.StartInput(ctx, key, start)
		if err != nil {
			var response ResponseError
			if errors.As(err, &response) && InputStartDefinitelyRejected(response.APIErrorCode()) {
				delete(owner.operations, key)
			}
			return FinishedInput{}, err
		}
		if started.Input == nil {
			operation.noInput = true
			return FinishedInput{}, nil
		}
		operation.input = started.Input
		if started.Input.State == "finished" && started.Input.Receipt != nil {
			result := FinishedInput{Input: *started.Input, IdempotencyReplayed: true}
			operation.result = &result
			return result, nil
		}
		if started.IdempotencyReplayed && operation.startAttempts == 1 {
			operation.invoking = true
			return FinishedInput{}, errors.New("input start predates this local owner; retire logical session rather than repeat native input")
		}
		if started.Input.State != "executing" {
			return FinishedInput{}, errors.New("recovered input is not executable")
		}
	}
	if operation.proof == nil {
		if operation.invoking {
			return FinishedInput{}, errors.New("native invocation knowledge is incomplete; retire logical session")
		}
		messages, err := ReadInputMessages(ctx, operation.transport, *operation.input)
		if err != nil {
			operation.noInput = consumedInputError(err)
			return FinishedInput{}, err
		}
		operation.invoking = true
		proof := native(ctx, *operation.input, messages)
		proof.ExpectedRevision = operation.input.Revision
		// Freeze the exact completion assertion before any report can be lost.
		raw, err := json.Marshal(proof)
		if err != nil {
			return FinishedInput{}, err
		}
		var immutable FinishInputRequest
		if err = json.Unmarshal(raw, &immutable); err != nil {
			return FinishedInput{}, err
		}
		operation.proof = &immutable
	}
	// Receipt ownership survives caller cancellation. This short transport budget
	// does not cancel, expire, or repeat the native operation.
	reportCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	result, err := operation.transport.FinishInput(reportCtx, operation.input.ID, *operation.proof)
	if err != nil {
		operation.noInput = consumedInputError(err)
		return FinishedInput{}, err
	}
	if result.Input.ID != operation.input.ID || result.Input.State != "finished" || result.Input.Receipt == nil {
		return FinishedInput{}, errors.New("incomplete native input receipt")
	}
	operation.result = &result
	return result, nil
}

// InputStartDefinitelyRejected reports server responses that establish no
// native input was acquired by this start operation. Custom async owners use
// the same rule as InputOwner when retiring a pre-commit operation key.
func InputStartDefinitelyRejected(code string) bool {
	switch code {
	case "invalid_request", "forbidden", "unauthenticated", "stale_session", "member_dismissed", "not_found", "revision_conflict", "idempotency_conflict", "input_busy", "input_not_ready", "input_consumed", "input_not_executable", "server_stopping", "rate_limited", "recipient_paused", "channel_busy", "delivery_already_started", "resource_limit":
		return true
	default:
		return false
	}
}

func consumedInputError(err error) bool {
	var response ResponseError
	return errors.As(err, &response) && response.APIErrorCode() == "input_consumed"
}

// PendingReport identifies an exact proof that still needs transport delivery.
// It never grants permission to call the native callback a second time.
func (owner *InputOwner) PendingReport() (string, StartInputRequest, bool) {
	owner.mu.Lock()
	defer owner.mu.Unlock()
	for key, operation := range owner.operations {
		if operation.proof != nil && operation.result == nil && !operation.noInput {
			return key, operation.request, true
		}
	}
	return "", StartInputRequest{}, false
}

// PendingOperation recovers lost start replies, incomplete page reads, and
// unacknowledged proofs before another discovery pass. The same key/request
// must be retried through this owner, which remembers native invocation.
func (owner *InputOwner) PendingOperation() (string, StartInputRequest, bool) {
	owner.mu.Lock()
	defer owner.mu.Unlock()
	for key, operation := range owner.operations {
		if operation.result == nil && !operation.noInput {
			return key, operation.request, true
		}
	}
	return "", StartInputRequest{}, false
}

// ReadInputMessages fetches the complete captured snapshot, not the current
// pending queue. There is no artificial total message or payload-size limit.
func ReadInputMessages(ctx context.Context, transport InputTransport, input DeliveryInput) ([]InputMessage, error) {
	if input.ID == "" || input.DeliveryCount < 1 || input.State != "executing" {
		return nil, errors.New("input is not executable")
	}
	messages := make([]InputMessage, 0, input.DeliveryCount)
	var after int64
	for {
		page, err := transport.InputMessages(ctx, input.ID, after, 100)
		if err != nil {
			return nil, err
		}
		if page.InputID != input.ID {
			return nil, errors.New("input page belongs to a different snapshot")
		}
		for _, item := range page.Messages {
			if item.Index != int64(len(messages)+1) || item.DeliveryID == "" {
				return nil, errors.New("input page has missing or reordered message")
			}
			messages = append(messages, item)
		}
		if len(messages) > input.DeliveryCount {
			return nil, errors.New("input page exceeds captured count")
		}
		if page.NextAfterIndex == nil {
			break
		}
		if len(page.Messages) == 0 || *page.NextAfterIndex != int64(len(messages)) || *page.NextAfterIndex <= after {
			return nil, errors.New("input page cursor does not advance")
		}
		after = *page.NextAfterIndex
	}
	if len(messages) != input.DeliveryCount {
		return nil, fmt.Errorf("input snapshot incomplete: got %d of %d", len(messages), input.DeliveryCount)
	}
	return messages, nil
}
