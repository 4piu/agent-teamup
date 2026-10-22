package connectorchat

import (
	"encoding/json"
	"errors"
)

type WorkerAddInput struct {
	HarnessID            string  `json:"harness_id"`
	Model                *string `json:"model,omitempty"`
	ReasoningEffort      *string `json:"reasoning_effort,omitempty"`
	ProfileID            string  `json:"profile_id,omitempty"`
	NativeConversationID string  `json:"native_conversation_id,omitempty"`
	DisplayName          *string `json:"display_name,omitempty"`
	Description          *string `json:"description,omitempty"`
	IdempotencyKey       string  `json:"idempotency_key"`
}
type WorkerControlInput struct {
	BindingID        string `json:"binding_id"`
	ExpectedRevision int64  `json:"expected_revision"`
	IdempotencyKey   string `json:"idempotency_key"`
}
type WorkerRemoveInput struct {
	BindingID        string                    `json:"binding_id"`
	ExpectedRevision int64                     `json:"expected_revision"`
	Conversation     string                    `json:"conversation"`
	Confirm          string                    `json:"confirm,omitempty"`
	ConfirmUpgrade   *WorkerRemoveUpgradeInput `json:"confirm_upgrade,omitempty"`
	IdempotencyKey   string                    `json:"idempotency_key"`
}
type WorkerRemoveUpgradeInput struct {
	ControlID              string `json:"control_id"`
	Revision               int64  `json:"revision"`
	OwnershipRevision      int64  `json:"ownership_revision"`
	AcknowledgeExternalUse bool   `json:"acknowledge_external_use"`
}

func encodeWorkerControl(tool string, raw []byte) (WorkerCall, error) {
	var key, operation string
	var input any
	switch tool {
	case ToolWorkerAdd:
		var value WorkerAddInput
		if err := decodeRoomAdmin(raw, &value); err != nil {
			return WorkerCall{}, err
		}
		key = value.IdempotencyKey
		operation = "worker.spawn"
		if value.NativeConversationID != "" {
			operation = "worker.enroll"
		}
		if value.HarnessID == "" {
			return WorkerCall{}, errors.New("harness_id is required")
		}
		input = value
	case ToolWorkerRemove:
		var value WorkerRemoveInput
		if err := decodeRoomAdmin(raw, &value); err != nil {
			return WorkerCall{}, err
		}
		key = value.IdempotencyKey
		operation = "worker.remove"
		input = value
		if err := workerBinding(value.BindingID); err != nil {
			return WorkerCall{}, err
		}
		if value.ExpectedRevision < 1 {
			return WorkerCall{}, errors.New("expected_revision must be positive")
		}
	case ToolWorkerClear, ToolWorkerCompact:
		var value WorkerControlInput
		if err := decodeRoomAdmin(raw, &value); err != nil {
			return WorkerCall{}, err
		}
		key = value.IdempotencyKey
		operation = "worker.clear"
		if tool == ToolWorkerCompact {
			operation = "worker.compact"
		}
		input = value
		if err := workerBinding(value.BindingID); err != nil {
			return WorkerCall{}, err
		}
		if value.ExpectedRevision < 1 {
			return WorkerCall{}, errors.New("expected_revision must be positive")
		}
	}
	if err := ValidateJoinKey(key); err != nil {
		return WorkerCall{}, err
	}
	body, err := json.Marshal(input)
	if err != nil {
		return WorkerCall{}, err
	}
	var arguments map[string]json.RawMessage
	if err = json.Unmarshal(body, &arguments); err != nil {
		return WorkerCall{}, err
	}
	delete(arguments, "idempotency_key")
	body, err = json.Marshal(arguments)
	return WorkerCall{Operation: operation, Arguments: body, Key: key, Changes: true}, err
}
