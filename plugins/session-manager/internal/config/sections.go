package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
)

// pluginSection is the session manager's own file in the room's configuration
// folder: its machine keys. Worker templates are a separate section.
type RestartPolicy struct {
	Default string `json:"default"`
}

func (d Document) RestartDefault() string {
	if d.RestartPolicy == nil || d.RestartPolicy.Default == "" {
		return "last_state"
	}
	return d.RestartPolicy.Default
}

type pluginSection struct {
	RecoveryWarningMs            *int           `json:"recovery_warning_ms"`
	WorkerStartTimeoutMs         *int           `json:"worker_start_timeout_ms"`
	RestartPolicy                *RestartPolicy `json:"restart_policy"`
	ReconciliationInitialBackoff string         `json:"reconciliation_initial_backoff"`
	ReconciliationMaxBackoff     string         `json:"reconciliation_max_backoff"`
	TurnLogMaxTurnsPerWorker     int            `json:"turn_log_max_turns_per_worker"`
	ProcessScanIntervalSeconds   int            `json:"process_scan_interval_seconds"`
	ProcessArgvPreviewBytes      int            `json:"process_argv_preview_bytes"`
	ProcessCWDPreviewBytes       int            `json:"process_cwd_preview_bytes"`
	ManagedClaudeLaunchGapMs     *int           `json:"managed_claude_launch_gap_ms"`
	CodexBinary                  string         `json:"codex_binary"`
	ClaudeBinary                 string         `json:"claude_binary"`
	CopilotBinary                string         `json:"copilot_binary"`
	OpenCodeBinary               string         `json:"opencode_binary"`
	TeamupBinary                 string         `json:"teamup_binary"`
}

// template is one entry of the room's templates.json: today's profile fields
// without the machine keys.
type template struct {
	Adapter              string  `json:"adapter"`
	SupportedVersion     string  `json:"supported_version"`
	AuthenticationMethod string  `json:"authentication_method"`
	Model                string  `json:"model"`
	ReasoningEffort      *string `json:"reasoning_effort"`
	Sandbox              string  `json:"sandbox"`
	ApprovalPolicy       string  `json:"approval_policy"`
	BaseInstructions     string  `json:"base_instructions"`
	AllowExternalClients bool    `json:"allow_external_clients"`
}

// WithSections returns the document the room's two sections describe: the
// plugin file's machine keys and one profile per template. The receiver is the
// Base document and is never changed; any problem returns an error and an empty
// document, so the caller keeps what it had. Absent sections mean defaults and
// no named profiles.
func (document Document) WithSections(templates, plugin json.RawMessage) (Document, error) {
	var section pluginSection
	if len(bytes.TrimSpace(plugin)) > 0 {
		if err := strictDecode(plugin, &section); err != nil {
			return Document{}, fmt.Errorf("plugin settings: %w", err)
		}
	}
	var entries map[string]template
	if len(bytes.TrimSpace(templates)) > 0 {
		if err := strictDecode(templates, &entries); err != nil {
			return Document{}, fmt.Errorf("worker templates: %w", err)
		}
	}
	result := document
	result.RecoveryWarningMs = section.RecoveryWarningMs
	result.WorkerStartTimeoutMs = section.WorkerStartTimeoutMs
	result.RestartPolicy = section.RestartPolicy
	if section.RestartPolicy != nil && section.RestartPolicy.Default == "" {
		return Document{}, errors.New("restart_policy.default is required")
	}
	switch result.RestartDefault() {
	case "off", "on", "last_state":
	default:
		return Document{}, errors.New("restart_policy.default must be off, last_state or on")
	}
	result.Profiles = make(map[string]Profile, len(entries))
	result.ReconciliationInitialBackoff = section.ReconciliationInitialBackoff
	result.ReconciliationMaxBackoff = section.ReconciliationMaxBackoff
	result.TurnLogMaxTurnsPerWorker = section.TurnLogMaxTurnsPerWorker
	result.ProcessScanIntervalSeconds = section.ProcessScanIntervalSeconds
	result.ProcessArgvPreviewBytes = section.ProcessArgvPreviewBytes
	result.ProcessCWDPreviewBytes = section.ProcessCWDPreviewBytes
	result.ManagedClaudeLaunchGapMs = section.ManagedClaudeLaunchGapMs
	ids := make([]string, 0, len(entries))
	for id := range entries {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		entry := entries[id]
		profile := Profile{
			Adapter: entry.Adapter, SupportedVersion: entry.SupportedVersion, AuthenticationMethod: entry.AuthenticationMethod,
			Model: entry.Model, Sandbox: entry.Sandbox, ApprovalPolicy: entry.ApprovalPolicy,
			BaseInstructions: entry.BaseInstructions, AllowExternalClients: entry.AllowExternalClients,
			Workspace: document.Workspace,
		}
		if entry.ReasoningEffort != nil {
			profile.ReasoningEffort = *entry.ReasoningEffort
		}
		if profile.Sandbox == "" {
			profile.Sandbox = "danger-full-access"
		}
		if profile.ApprovalPolicy == "" {
			profile.ApprovalPolicy = "never"
		}
		switch profile.Adapter {
		case CodexAdapterID:
			profile.CodexBinary = section.CodexBinary
		case ClaudeAdapterID:
			profile.ClaudeBinary = section.ClaudeBinary
		case CopilotAdapterID:
			profile.CopilotBinary = section.CopilotBinary
		case OpenCodeAdapterID:
			profile.OpenCodeBinary = section.OpenCodeBinary
		}
		profile.TeamupBinary = section.TeamupBinary
		result.Profiles[id] = profile
	}
	// The binaries are checked even when no template uses them.
	for name, value := range map[string]string{"codex_binary": section.CodexBinary, "claude_binary": section.ClaudeBinary,
		"copilot_binary": section.CopilotBinary, "opencode_binary": section.OpenCodeBinary, "teamup_binary": section.TeamupBinary} {
		if err := validateOptionalCommand(value); err != nil {
			return Document{}, fmt.Errorf("plugin settings: %s: %w", name, err)
		}
	}
	if err := result.Validate(); err != nil {
		return Document{}, err
	}
	return result, nil
}

// strictDecode decodes one JSON value, refusing duplicate and unknown names
// and trailing data.
func strictDecode(data []byte, target any) error {
	if trimmed := bytes.TrimSpace(data); len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("must be a JSON object")
	}
	if err := rejectDuplicateNames(data); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	return nil
}
