// Package plugins owns Teamup's generic plugin manifest and host contracts.
package plugins

import "encoding/json"

const (
	ManifestVersion              = 2
	PluginProtocolVersion        = 2
	MaxManifestBytes             = 256 << 10
	MaxEntrypointArguments       = 32
	MaxEntrypointArgsBytes       = 16 << 10
	MaxManagedAdapters           = 32
	MaxOperations                = 64
	MaxPublishedResourceTypes    = 16
	MaxOperationDescriptionBytes = 1 << 10
	MaxOperationSchemaBytes      = 64 << 10

	MaxPluginIDBytes      = 128
	MaxDisplayNameBytes   = 256
	MaxPluginVersionBytes = 128
	MaxOperationIDBytes   = 128
)

// ComponentKind identifies the kind of one manifest component.
type ComponentKind string

const (
	ComponentService   ComponentKind = "service"
	ComponentConnector ComponentKind = "connector"
	ComponentClient    ComponentKind = "client"
)

// ManagedAdapter describes a harness adapter a service can operate. It is not
// a separate authorization grant or a wildcard over harness versions.
type ManagedAdapter struct {
	AdapterID        string `json:"adapter_id"`
	AdapterVersion   string `json:"adapter_version"`
	SubjectNamespace string `json:"subject_namespace"`
}

// CallerRole is a role permitted to invoke a service operation.
type CallerRole string

const (
	CallerOperator CallerRole = "operator"
	CallerAgent    CallerRole = "agent"
	// CallerCoordinator is an agent whose member has the coordinator
	// profile. Core resolves it after the ordinary agent-session checks; a
	// session never claims it.
	CallerCoordinator CallerRole = "coordinator"
)

// actsAsAgent reports whether a resolved caller is an agent of any profile.
func (role CallerRole) actsAsAgent() bool {
	return role == CallerAgent || role == CallerCoordinator
}

// permittedBy reports whether an operation that lists allowed accepts a caller
// resolved as role. A coordinator is an agent, so an operation open to agents
// accepts it; one that lists coordinator accepts only a resolved coordinator.
func (role CallerRole) permittedBy(allowed CallerRole) bool {
	return allowed == role || allowed == CallerAgent && role == CallerCoordinator
}

// ProtocolRange is the inclusive Teamup plugin protocol compatibility range.
type ProtocolRange struct {
	Min int `json:"min"`
	Max int `json:"max"`
}

// Entrypoint describes a literal executable and fixed arguments. LoadManifest
// replaces Executable with its canonical absolute path. Arguments are never
// interpreted by a shell.
type Entrypoint struct {
	Executable string   `json:"executable"`
	Arguments  []string `json:"arguments"`
}

// Operation is the maximum contract a service may publish at runtime.
type Operation struct {
	ID             string          `json:"id"`
	Version        int             `json:"version"`
	Description    string          `json:"description"`
	Destructive    bool            `json:"destructive"`
	AllowedCallers []CallerRole    `json:"allowed_callers"`
	InputSchema    json.RawMessage `json:"input_schema"`
	ResultSchema   json.RawMessage `json:"result_schema"`
}

type PublishedResourceReadOperation struct {
	OperationID      string `json:"operation_id"`
	OperationVersion int    `json:"operation_version"`
	IDField          string `json:"id_field"`
}

type PublishedResource struct {
	Type          string                         `json:"type"`
	IDPattern     string                         `json:"id_pattern"`
	MaxActive     int                            `json:"max_active"`
	ReadOperation PublishedResourceReadOperation `json:"read_operation"`
}

// Manifest is one validated plugin component. Path is populated by
// LoadManifest and is not part of the JSON document.
type Manifest struct {
	ConfigSchemas       map[string]string   `json:"config_schemas,omitempty"`
	Path                string              `json:"-"`
	ManifestVersion     int                 `json:"manifest_version"`
	PluginID            string              `json:"plugin_id"`
	ComponentKind       ComponentKind       `json:"component_kind"`
	DisplayName         string              `json:"display_name"`
	PluginVersion       string              `json:"plugin_version"`
	Protocol            ProtocolRange       `json:"protocol"`
	Entrypoint          Entrypoint          `json:"entrypoint"`
	ManagedAdapters     []ManagedAdapter    `json:"managed_adapters,omitempty"`
	Operations          []Operation         `json:"operations"`
	PublishedResources  []PublishedResource `json:"published_resources,omitempty"`
	ResourceDisclosures json.RawMessage     `json:"resource_disclosures,omitempty"`
}

// ValidatePluginID validates the public plugin identity grammar without
// reading a registry or manifest.
func ValidatePluginID(pluginID string) error {
	return validateIdentifier(pluginID, MaxPluginIDBytes)
}
