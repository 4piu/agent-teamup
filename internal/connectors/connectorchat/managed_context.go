package connectorchat

import (
	"encoding/json"
	"errors"
	"os"
)

const ManagedContextEnvironment = "TEAMUP_MANAGED_CONTEXT"

// A shared hold protocol also serves native BYOC plugins. Only a manager-owned
// launch supplies this context; malformed supplied context never becomes BYOC.
func ManagedContextFromEnvironment(namespace, subject string) (*ManagedContext, error) {
	data := os.Getenv(ManagedContextEnvironment)
	if data == "" {
		return nil, nil
	}
	var value ManagedContext
	if err := json.Unmarshal([]byte(data), &value); err != nil {
		return nil, errors.New("invalid private managed bootstrap context")
	}
	if err := value.Validate(namespace, subject); err != nil {
		return nil, err
	}
	return &value, nil
}

// ManagedContext is private launch context carrying the existing manager
// service authority. It is never a member identity or model-facing payload.
type ManagedContext struct {
	SessionHandle    string              `json:"session_handle"`
	SubjectNamespace string              `json:"subject_namespace"`
	SubjectValue     string              `json:"subject_value"`
	Owner            ManagedControlOwner `json:"owner"`
}

type ManagedControlOwner struct {
	ControlMode        string          `json:"control_mode"`
	ServiceID          string          `json:"service_id"`
	EnablementRevision int64           `json:"enablement_revision"`
	BindingID          string          `json:"binding_id"`
	AcquisitionID      string          `json:"acquisition_id"`
	Revision           int64           `json:"revision"`
	EffectAuthority    EffectAuthority `json:"effect_authority"`
}

type EffectAuthority struct {
	CommandID string `json:"command_id"`
	Epoch     int64  `json:"epoch"`
}

func (value ManagedContext) Validate(namespace, subject string) error {
	if value.SessionHandle == "" || value.SubjectNamespace != namespace || value.SubjectValue != subject || value.Owner.ControlMode != "managed" || value.Owner.ServiceID == "" || value.Owner.EnablementRevision < 1 || value.Owner.BindingID == "" || value.Owner.AcquisitionID == "" || value.Owner.Revision < 1 || value.Owner.EffectAuthority.CommandID == "" || value.Owner.EffectAuthority.Epoch < 1 {
		return errors.New("managed connector bootstrap context is unavailable or belongs to another acquisition")
	}
	return nil
}
