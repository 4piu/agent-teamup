package codex

import (
	"context"
	"encoding/json"
	"errors"
)

// UpdateSettings changes only the future-turn model defaults of an exact,
// currently loaded thread. It deliberately permits an active turn: Codex
// applies these settings to subsequent turns and does not alter accepted work.
//
// Success requires three independent pieces of post-request evidence: the RPC
// response, a matching notification newer than the pre-call cursor, and a
// thread/read projection carrying the complete pair. Any loss or mismatch
// after request submission is outcome-unknown and is never retried here.
func (c *Controller) UpdateSettings(ctx context.Context, threadID, model, reasoningEffort string) (SettingsObservation, error) {
	if !canonicalID.MatchString(threadID) {
		return SettingsObservation{}, errors.New("settings update requires exact thread ID")
	}
	if !validBounded(model, 128) || !validBounded(reasoningEffort, 64) {
		return SettingsObservation{}, errors.New("settings update requires an explicit bounded model and reasoning effort")
	}

	c.mu.Lock()
	_, owned := c.observed[threadID]
	c.mu.Unlock()
	if !owned {
		return SettingsObservation{}, errors.New("thread controls are not available")
	}

	models, err := c.ListModels(ctx)
	if err != nil {
		return SettingsObservation{}, definiteSettingsNoEffect(err)
	}
	if !catalogSupports(models, model, reasoningEffort) {
		return SettingsObservation{}, &ControllerError{Kind: ErrorProtocol, Method: "model/list", Message: "requested model and reasoning effort are unavailable", DefiniteNoEffect: true}
	}

	c.mu.Lock()
	cursor := c.notificationSequence
	c.mu.Unlock()
	var response map[string]json.RawMessage
	if err = c.call(ctx, "thread/settings/update", map[string]any{
		"threadId": threadID,
		"model":    model,
		"effort":   reasoningEffort,
	}, &response, true); err != nil {
		return SettingsObservation{}, err
	}
	if response == nil || len(response) != 0 {
		return SettingsObservation{}, &ControllerError{Kind: ErrorProtocol, Method: "thread/settings/update", Message: "invalid settings update response", OutcomeUnknown: true}
	}

	if err = c.waitForSettingsNotification(ctx, cursor, threadID, model, reasoningEffort); err != nil {
		return SettingsObservation{}, err
	}
	thread, err := c.Read(ctx, threadID, false)
	if err != nil {
		return SettingsObservation{}, settingsEvidenceError("thread/read confirmation failed", err)
	}
	if thread.Model == nil || *thread.Model != model || thread.ReasoningEffort == nil || *thread.ReasoningEffort != reasoningEffort {
		return SettingsObservation{}, &ControllerError{Kind: ErrorProtocol, Method: "thread/read", Message: "thread settings confirmation mismatched", OutcomeUnknown: true}
	}

	c.mu.Lock()
	observation, stillOwned := c.observed[threadID]
	if stillOwned {
		observation.Thread = thread
		observation.Model = model
		observation.ReasoningEffort = stringPointer(reasoningEffort)
		c.observed[threadID] = observation
	}
	c.mu.Unlock()
	if !stillOwned {
		return SettingsObservation{}, &ControllerError{Kind: ErrorProtocol, Method: "thread/settings/update", Message: "thread ownership disappeared during confirmation", OutcomeUnknown: true}
	}
	return SettingsObservation{ThreadID: threadID, Model: model, ReasoningEffort: reasoningEffort}, nil
}

func catalogSupports(models []ModelOption, wantedModel, wantedEffort string) bool {
	for _, model := range models {
		if model.Model != wantedModel {
			continue
		}
		for _, effort := range model.ReasoningEfforts {
			if effort == wantedEffort {
				return true
			}
		}
	}
	return false
}

func (c *Controller) waitForSettingsNotification(ctx context.Context, cursor uint64, threadID, model, effort string) error {
	after := cursor
	for {
		c.mu.Lock()
		history := append([]Notification(nil), c.notificationHistory...)
		terminal := c.terminalErr
		notify := c.notify
		c.mu.Unlock()
		if len(history) > 0 && history[0].Sequence > after && history[0].Sequence-after > 1 {
			return &ControllerError{Kind: ErrorProtocol, Method: "thread/settings/updated", Message: "settings notification history has an observation gap", OutcomeUnknown: true}
		}
		for _, event := range history {
			if event.Sequence <= after {
				continue
			}
			after = event.Sequence
			if event.Method != "thread/settings/updated" {
				continue
			}
			var value struct {
				ThreadID       string `json:"threadId"`
				ThreadSettings struct {
					Model  string  `json:"model"`
					Effort *string `json:"effort"`
				} `json:"threadSettings"`
			}
			if json.Unmarshal(event.Params, &value) != nil || !canonicalID.MatchString(value.ThreadID) {
				return &ControllerError{Kind: ErrorProtocol, Method: "thread/settings/updated", Message: "invalid settings notification", OutcomeUnknown: true}
			}
			if value.ThreadID != threadID {
				continue
			}
			if value.ThreadSettings.Model != model || value.ThreadSettings.Effort == nil || *value.ThreadSettings.Effort != effort {
				return &ControllerError{Kind: ErrorProtocol, Method: "thread/settings/updated", Message: "settings notification mismatched", OutcomeUnknown: true}
			}
			return nil
		}
		if terminal != nil {
			return &ControllerError{Kind: ErrorTransport, Method: "thread/settings/updated", Message: "transport ended before settings notification", OutcomeUnknown: true, Cause: terminal}
		}
		select {
		case <-ctx.Done():
			return &ControllerError{Kind: ErrorTimeout, Method: "thread/settings/updated", Message: ctx.Err().Error(), OutcomeUnknown: true, Cause: ctx.Err()}
		case <-notify:
		}
	}
}

func settingsEvidenceError(message string, err error) error {
	var native *ControllerError
	if errors.As(err, &native) {
		copy := *native
		copy.DefiniteNoEffect = false
		copy.OutcomeUnknown = true
		copy.Message = message + ": " + native.Message
		return &copy
	}
	return &ControllerError{Kind: ErrorProtocol, Method: "thread/read", Message: message, OutcomeUnknown: true, Cause: err}
}

func definiteSettingsNoEffect(err error) error {
	var native *ControllerError
	if errors.As(err, &native) {
		copy := *native
		copy.DefiniteNoEffect = true
		copy.OutcomeUnknown = false
		return &copy
	}
	return &ControllerError{Kind: ErrorProtocol, Method: "model/list", Message: "settings preflight failed", DefiniteNoEffect: true, Cause: err}
}

func stringPointer(value string) *string { return &value }
