package codex

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
)

// SteerReceipt proves that Codex atomically accepted input for the exact
// active turn named by the caller. It does not mean that the turn has finished.
type SteerReceipt struct {
	ThreadID string
	TurnID   string
}

// InterruptReceipt proves that the exact turn reached Codex's interrupted
// terminal state. The empty RPC response alone is not this receipt.
type InterruptReceipt struct {
	ThreadID string
	TurnID   string
	Status   string
}

// Steer appends one complete text item to an exact currently active turn. The
// expected turn ID is an atomic provider precondition; no read-then-write busy
// check and no fallback operation is used.
func (c *Controller) Steer(ctx context.Context, threadID, expectedTurnID, correlation, text string) (SteerReceipt, error) {
	if !canonicalID.MatchString(threadID) || !canonicalID.MatchString(expectedTurnID) ||
		!validBounded(correlation, 256) || text == "" || strings.ContainsRune(text, '\x00') {
		return SteerReceipt{}, errors.New("steer requires exact thread/turn IDs, bounded correlation and nonempty text")
	}
	c.mu.Lock()
	_, owned := c.observed[threadID]
	c.mu.Unlock()
	if !owned {
		return SteerReceipt{}, errors.New("thread controls are not available")
	}
	var response struct {
		TurnID string `json:"turnId"`
	}
	if err := c.call(ctx, "turn/steer", map[string]any{
		"threadId":            threadID,
		"expectedTurnId":      expectedTurnID,
		"clientUserMessageId": correlation,
		"input":               []map[string]any{{"type": "text", "text": text}},
	}, &response, true); err != nil {
		return SteerReceipt{}, err
	}
	if response.TurnID != expectedTurnID {
		return SteerReceipt{}, &ControllerError{Kind: ErrorProtocol, Method: "turn/steer", Message: "steer response did not confirm the exact active turn", OutcomeUnknown: true}
	}
	return SteerReceipt{ThreadID: threadID, TurnID: response.TurnID}, nil
}

// Interrupt requests cancellation of one exact active turn, then waits for
// the correlated terminal notification. A response loss or missing/mismatched
// notification is outcome-unknown and is never retried here.
func (c *Controller) Interrupt(ctx context.Context, threadID, turnID string) (InterruptReceipt, error) {
	if !canonicalID.MatchString(threadID) || !canonicalID.MatchString(turnID) {
		return InterruptReceipt{}, errors.New("interrupt requires exact thread and turn IDs")
	}
	c.mu.Lock()
	_, owned := c.observed[threadID]
	cursor := c.notificationSequence
	c.mu.Unlock()
	if !owned {
		return InterruptReceipt{}, errors.New("thread controls are not available")
	}
	var response map[string]json.RawMessage
	if err := c.call(ctx, "turn/interrupt", map[string]any{"threadId": threadID, "turnId": turnID}, &response, true); err != nil {
		return InterruptReceipt{}, err
	}
	if response == nil || len(response) != 0 {
		return InterruptReceipt{}, &ControllerError{Kind: ErrorProtocol, Method: "turn/interrupt", Message: "invalid interrupt response", OutcomeUnknown: true}
	}
	if err := c.waitForInterruptedNotification(ctx, cursor, threadID, turnID); err != nil {
		return InterruptReceipt{}, err
	}
	return InterruptReceipt{ThreadID: threadID, TurnID: turnID, Status: "interrupted"}, nil
}

func (c *Controller) waitForInterruptedNotification(ctx context.Context, cursor uint64, threadID, turnID string) error {
	after := cursor
	for {
		c.mu.Lock()
		history := append([]Notification(nil), c.notificationHistory...)
		terminal := c.terminalErr
		notify := c.notify
		c.mu.Unlock()
		if len(history) > 0 && history[0].Sequence > after && history[0].Sequence-after > 1 {
			return &ControllerError{Kind: ErrorProtocol, Method: "turn/completed", Message: "interrupt notification history has an observation gap", OutcomeUnknown: true}
		}
		for _, event := range history {
			if event.Sequence <= after {
				continue
			}
			after = event.Sequence
			if event.Method != "turn/completed" {
				continue
			}
			var value struct {
				ThreadID string `json:"threadId"`
				Turn     Turn   `json:"turn"`
			}
			if json.Unmarshal(event.Params, &value) != nil || !canonicalID.MatchString(value.ThreadID) || validateTurn(value.Turn) != nil {
				return &ControllerError{Kind: ErrorProtocol, Method: "turn/completed", Message: "invalid interrupt terminal notification", OutcomeUnknown: true}
			}
			if value.ThreadID != threadID || value.Turn.ID != turnID {
				continue
			}
			if value.Turn.Status != "interrupted" {
				return &ControllerError{Kind: ErrorProtocol, Method: "turn/completed", Message: "the exact turn terminated without an interrupted receipt", OutcomeUnknown: true}
			}
			return nil
		}
		if terminal != nil {
			return &ControllerError{Kind: ErrorTransport, Method: "turn/completed", Message: "transport ended before the interrupted receipt", OutcomeUnknown: true, Cause: terminal}
		}
		select {
		case <-ctx.Done():
			return &ControllerError{Kind: ErrorTimeout, Method: "turn/completed", Message: ctx.Err().Error(), OutcomeUnknown: true, Cause: ctx.Err()}
		case <-notify:
		}
	}
}
