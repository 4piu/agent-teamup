package teamup

type EffectAuthority struct {
	CommandID string `json:"command_id"`
	Epoch     int64  `json:"epoch"`
}

type ControlOwner struct {
	ControlMode        string `json:"control_mode"`
	ServiceID          string `json:"service_id"`
	EnablementRevision int64  `json:"enablement_revision"`
	BindingID          string `json:"binding_id"`
	AcquisitionID      string `json:"acquisition_id"`
	Revision           int64  `json:"revision"`
}

// ManagedContext is transient private connector bootstrap authority. It is
// never a profile, stored credential, prompt, or ordinary diagnostic payload.
type ManagedContext struct {
	SessionHandle    string              `json:"session_handle"`
	SubjectNamespace string              `json:"subject_namespace"`
	SubjectValue     string              `json:"subject_value"`
	Owner            ManagedContextOwner `json:"owner"`
}

// ManagedContextOwner is the exact claimed owner with the effect authority of
// the acquisition that claimed it. The core's bootstrap verifies the tuple
// against the persisted owner before it issues a managed session.
type ManagedContextOwner struct {
	ControlOwner
	EffectAuthority EffectAuthority `json:"effect_authority"`
}
