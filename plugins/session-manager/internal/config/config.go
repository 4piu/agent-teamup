// Package config owns the session manager's plugin-private configuration.
// It deliberately has no dependency on Teamup implementation packages.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	FormatVersion          = 1
	CodexAdapterID         = "codex-app-server"
	CodexPinnedVersion     = "0.153.4"
	ClaudeAdapterID        = "claude-stream-json"
	ClaudePinnedVersion    = "2.1.278"
	CopilotAdapterID       = "copilot-acp"
	CopilotPinnedVersion   = "1.0.86"
	CursorAdapterID        = "cursor-acp"
	CursorPinnedVersion    = "2026.09.18-9a7762b"
	GrokAdapterID          = "grok-build-acp"
	GrokPinnedVersion      = "1.0.41"
	KimiAdapterID          = "kimi-code-acp"
	KimiPinnedVersion      = "2.0.2"
	QwenAdapterID          = "qwen-code-acp"
	QwenPinnedVersion      = "0.24.4"
	OpenCodeAdapterID      = "opencode-service"
	OpenCodePinnedVersion  = "2.0.10"
	DefaultStateFile       = "session-manager.sqlite3"
	MaximumConfigBytes     = 256 << 10
	MaximumProfiles        = 64
	MaximumTextBytes       = 16 << 10
	MaximumCommandBytes    = 4 << 10
	MaximumACPChoiceBytes  = 512
	MaximumAuthMethodBytes = 128
)

var profileIDPattern = regexp.MustCompile(`^[a-z][a-z0-9._-]{0,63}$`)

// Document is the complete versioned manager configuration. StatePath is
// resolved relative to the configuration file after decoding.
type Document struct {
	FormatVersion int                `json:"format_version"`
	StatePath     string             `json:"state_path,omitempty"`
	Profiles      map[string]Profile `json:"profiles"`
	// ReconciliationInitialBackoff and ReconciliationMaxBackoff pace the
	// observation of uncertain operations and the retry of unacknowledged
	// reports, as Go durations ("5s", "10m"). Empty means the default.
	ReconciliationInitialBackoff string `json:"reconciliation_initial_backoff,omitempty"`
	ReconciliationMaxBackoff     string `json:"reconciliation_max_backoff,omitempty"`
	// TurnLogMaxTurnsPerWorker bounds the finished turn records kept for each
	// worker; zero means the default. Open records are never pruned.
	TurnLogMaxTurnsPerWorker   int `json:"turn_log_max_turns_per_worker,omitempty"`
	ProcessScanIntervalSeconds int `json:"process_scan_interval_seconds,omitempty"`
	ProcessArgvPreviewBytes    int `json:"process_argv_preview_bytes,omitempty"`
	ProcessCWDPreviewBytes     int `json:"process_cwd_preview_bytes,omitempty"`
	// ManagedClaudeLaunchGapMs is the least time between two Claude worker launches, in milliseconds. Absent means the
	// default; zero means no gap.
	ManagedClaudeLaunchGapMs *int `json:"managed_claude_launch_gap_ms,omitempty"`
	// Workspace is derived from the canonical service config directory. It is
	// never accepted from plugin-private JSON.
	Workspace string `json:"-"`
}

// Profile is one immutable operation snapshot source. Authentication remains
// in Codex's normal user-owned store and is intentionally absent here.
type Profile struct {
	Adapter          string `json:"adapter"`
	SupportedVersion string `json:"supported_version"`
	// Workspace is assigned from the active room at runtime, never persisted
	// in a named profile or an operation snapshot.
	Workspace            string `json:"-"`
	CodexBinary          string `json:"codex_binary,omitempty"`
	ClaudeBinary         string `json:"claude_binary,omitempty"`
	CopilotBinary        string `json:"copilot_binary,omitempty"`
	CursorBinary         string `json:"cursor_binary,omitempty"`
	GrokBinary           string `json:"grok_binary,omitempty"`
	KimiBinary           string `json:"kimi_binary,omitempty"`
	QwenBinary           string `json:"qwen_binary,omitempty"`
	OpenCodeBinary       string `json:"opencode_binary,omitempty"`
	TeamupBinary         string `json:"teamup_binary,omitempty"`
	AuthenticationMethod string `json:"authentication_method,omitempty"`
	Model                string `json:"model,omitempty"`
	ReasoningEffort      string `json:"reasoning_effort,omitempty"`
	Sandbox              string `json:"sandbox"`
	ApprovalPolicy       string `json:"approval_policy"`
	BaseInstructions     string `json:"base_instructions,omitempty"`
	AllowExternalClients bool   `json:"allow_external_clients,omitempty"`
}

// Load strictly decodes one bounded configuration document and validates
// pinned adapter profile contracts. It performs no provider operation.
func Load(path string) (Document, error) {
	if path == "" {
		return Document{}, errors.New("configuration path is required")
	}
	info, statErr := os.Lstat(path)
	if statErr == nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
		return loadActiveDirectory(path)
	}
	if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return Document{}, fmt.Errorf("inspect configuration: %w", statErr)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Document{}, fmt.Errorf("read configuration: %w", err)
	}
	if len(data) == 0 || len(data) > MaximumConfigBytes {
		return Document{}, fmt.Errorf("configuration must contain 1 to %d bytes", MaximumConfigBytes)
	}
	if err := rejectDuplicateNames(data); err != nil {
		return Document{}, fmt.Errorf("decode configuration: %w", err)
	}
	var document Document
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&document); err != nil {
		return Document{}, fmt.Errorf("decode configuration: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return Document{}, errors.New("decode configuration: trailing JSON data")
	}
	absoluteConfig, err := filepath.Abs(path)
	if err != nil {
		return Document{}, fmt.Errorf("resolve configuration path: %w", err)
	}
	if filepath.IsAbs(document.StatePath) {
		return Document{}, errors.New("state_path must be relative to the session manager settings")
	}
	if document.StatePath == "" {
		document.StatePath = filepath.Join(filepath.Dir(absoluteConfig), DefaultStateFile)
	} else if !filepath.IsAbs(document.StatePath) {
		document.StatePath = filepath.Join(filepath.Dir(absoluteConfig), document.StatePath)
	}
	document.StatePath = filepath.Clean(document.StatePath)
	for id, profile := range document.Profiles {
		if profile.Sandbox == "" {
			profile.Sandbox = "danger-full-access"
		}
		if profile.ApprovalPolicy == "" {
			profile.ApprovalPolicy = "never"
		}
		document.Profiles[id] = profile
	}
	if err := document.Validate(); err != nil {
		return Document{}, err
	}
	return document, nil
}

func loadActiveDirectory(path string) (Document, error) {
	active, workspace, err := checkedActiveDirectory(path)
	if err != nil {
		return Document{}, err
	}
	configPath := filepath.Join(active, "session-manager.json")
	if configInfo, err := os.Lstat(configPath); err == nil {
		if !configInfo.Mode().IsRegular() || configInfo.Mode()&os.ModeSymlink != 0 {
			return Document{}, errors.New("session manager settings must be a regular file")
		}
		document, err := Load(configPath)
		if err != nil {
			return Document{}, err
		}
		for id, profile := range document.Profiles {
			profile.Workspace = workspace
			document.Profiles[id] = profile
		}
		relativeState, err := filepath.Rel(active, document.StatePath)
		if err != nil || relativeState == "." || relativeState == ".." || strings.HasPrefix(relativeState, ".."+string(filepath.Separator)) {
			return Document{}, errors.New("session manager state must remain in its project active directory")
		}
		document.Workspace = workspace
		if err := document.Validate(); err != nil {
			return Document{}, err
		}
		return document, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return Document{}, fmt.Errorf("inspect session manager settings: %w", err)
	}
	return Document{FormatVersion: FormatVersion, StatePath: filepath.Join(active, DefaultStateFile), Profiles: map[string]Profile{}, Workspace: workspace}, nil
}

// Base is the document the service starts from: the workspace and the default
// state location of the canonical project active directory, with no profiles.
// Everything else comes from the room's configuration sections
// (WithSections); the old session-manager.json is not read.
func Base(path string) (Document, error) {
	active, workspace, err := checkedActiveDirectory(path)
	if err != nil {
		return Document{}, err
	}
	return Document{FormatVersion: FormatVersion, StatePath: filepath.Join(active, DefaultStateFile), Profiles: map[string]Profile{}, Workspace: workspace}, nil
}

// checkedActiveDirectory verifies the canonical, unlinked project tree around
// a session manager active directory and returns it with its workspace.
func checkedActiveDirectory(path string) (active, workspace string, err error) {
	active, err = filepath.Abs(path)
	if err != nil || filepath.Clean(active) != active || filepath.Base(active) != "active" ||
		filepath.Base(filepath.Dir(active)) != "teamup.session-manager" ||
		filepath.Base(filepath.Dir(filepath.Dir(active))) != "plugin-config" ||
		filepath.Base(filepath.Dir(filepath.Dir(filepath.Dir(active)))) != ".teamup" {
		return "", "", errors.New("session manager config directory is not the canonical project active directory")
	}
	workspace = filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(active))))
	for _, directory := range []string{workspace, filepath.Join(workspace, ".teamup"), filepath.Join(workspace, ".teamup", "plugin-config"), filepath.Join(workspace, ".teamup", "plugin-config", "teamup.session-manager"), active} {
		info, err := os.Lstat(directory)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return "", "", errors.New("session manager project configuration tree is unavailable or unsafe")
		}
	}
	return active, workspace, nil
}

// Validate checks only deterministic local configuration invariants. Harness,
// account, hook, model, and workspace availability belong to adapter preflight.
func (document Document) Validate() error {
	if document.FormatVersion != FormatVersion {
		return fmt.Errorf("unsupported format_version %d", document.FormatVersion)
	}
	if !filepath.IsAbs(document.StatePath) || filepath.Clean(document.StatePath) != document.StatePath {
		return errors.New("state_path must resolve to a canonical absolute path")
	}
	if len(document.Profiles) > MaximumProfiles {
		return fmt.Errorf("profiles must contain at most %d entries", MaximumProfiles)
	}
	if document.Workspace != "" && (!filepath.IsAbs(document.Workspace) || filepath.Clean(document.Workspace) != document.Workspace) {
		return errors.New("workspace must be canonical and absolute")
	}
	if _, err := document.TurnLogRetention(); err != nil {
		return err
	}
	if _, _, err := document.ReconciliationBackoff(); err != nil {
		return err
	}
	if document.ProcessScanIntervalSeconds < 0 || document.ProcessScanIntervalSeconds > 3600 || document.ProcessArgvPreviewBytes < 0 || document.ProcessArgvPreviewBytes > 16384 || document.ProcessCWDPreviewBytes < 0 || document.ProcessCWDPreviewBytes > 16384 {
		return errors.New("process observation settings are outside supported bounds")
	}
	if _, err := document.ClaudeLaunchGap(); err != nil {
		return err
	}
	for id, profile := range document.Profiles {
		if !profileIDPattern.MatchString(id) {
			return fmt.Errorf("profile %q has an invalid ID", id)
		}
		if err := profile.validate(); err != nil {
			return fmt.Errorf("profile %q: %w", id, err)
		}
	}
	return nil
}

func (document Document) ProcessObservationSettings() (time.Duration, int, int) {
	seconds := document.ProcessScanIntervalSeconds
	if seconds == 0 {
		seconds = 30
	}
	argv := document.ProcessArgvPreviewBytes
	if argv == 0 {
		argv = 1024
	}
	cwd := document.ProcessCWDPreviewBytes
	if cwd == 0 {
		cwd = 1024
	}
	return time.Duration(seconds) * time.Second, argv, cwd
}

func (profile Profile) validate() error {
	switch profile.Adapter {
	case CodexAdapterID, ClaudeAdapterID, CopilotAdapterID, CursorAdapterID, GrokAdapterID, KimiAdapterID:
	case QwenAdapterID:
		if err := validateRequiredText(profile.AuthenticationMethod, MaximumAuthMethodBytes); err != nil {
			return fmt.Errorf("authentication_method: %w", err)
		}
	case OpenCodeAdapterID:
	default:
		return fmt.Errorf("adapter must be one of the built-in adapters")
	}
	if err := validateOptionalText(profile.SupportedVersion, 128); err != nil {
		return fmt.Errorf("supported_version diagnostic: %w", err)
	}
	if err := profile.validateAdapterBinary(); err != nil {
		return err
	}
	if profile.Adapter != QwenAdapterID && profile.AuthenticationMethod != "" {
		return errors.New("authentication_method is valid only for a Qwen profile")
	}
	if profile.AllowExternalClients && profile.Adapter != CodexAdapterID {
		return errors.New("allow_external_clients is valid only for a Codex profile")
	}
	if profile.Workspace != "" && (!filepath.IsAbs(profile.Workspace) || filepath.Clean(profile.Workspace) != profile.Workspace) {
		return errors.New("workspace must be a canonical absolute path")
	}
	switch profile.Sandbox {
	case "read-only", "workspace-write", "danger-full-access":
	default:
		return errors.New("sandbox must be read-only, workspace-write, or danger-full-access")
	}
	if profile.ApprovalPolicy != "never" {
		return errors.New("managed approval_policy must be \"never\"")
	}
	if profile.Adapter == CopilotAdapterID {
		if err := profile.ValidateCopilotLaunch(); err != nil {
			return err
		}
	}
	// Model/effort are optional creation intent. A profile can supply only
	// non-model policy for enrollment; each native operation validates any
	// explicit choices against its own supported surface before an effect.
	if err := validateOptionalText(profile.Model, MaximumTextBytes); err != nil {
		return fmt.Errorf("model: %w", err)
	}
	if profile.Adapter == GrokAdapterID || profile.Adapter == KimiAdapterID || profile.Adapter == QwenAdapterID {
		if err := validateOptionalText(profile.Model, MaximumACPChoiceBytes); err != nil {
			return fmt.Errorf("model: %w", err)
		}
		if err := validateOptionalText(profile.ReasoningEffort, MaximumACPChoiceBytes); err != nil {
			return fmt.Errorf("reasoning_effort: %w", err)
		}
	}
	if profile.Adapter == OpenCodeAdapterID {
		if err := validateOptionalText(profile.ReasoningEffort, MaximumTextBytes); err != nil {
			return fmt.Errorf("reasoning_effort: %w", err)
		}
	} else if err := validateOptionalText(profile.ReasoningEffort, MaximumTextBytes); err != nil {
		return fmt.Errorf("reasoning_effort: %w", err)
	}
	for name, value := range map[string]string{"base_instructions": profile.BaseInstructions} {
		if err := validateOptionalText(value, MaximumTextBytes); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	for name, value := range map[string]string{
		"codex_binary": profile.CodexBinary, "claude_binary": profile.ClaudeBinary, "copilot_binary": profile.CopilotBinary,
		"cursor_binary": profile.CursorBinary, "grok_binary": profile.GrokBinary, "kimi_binary": profile.KimiBinary,
		"qwen_binary": profile.QwenBinary, "opencode_binary": profile.OpenCodeBinary, "teamup_binary": profile.TeamupBinary,
	} {
		if err := validateOptionalCommand(value); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	return nil
}

// ValidateCopilotLaunch checks deterministic policy and paired native choices.
// Native model availability is not a configuration-file validation rule.
func (profile Profile) ValidateCopilotLaunch() error {
	if profile.Adapter != CopilotAdapterID {
		return errors.New("Copilot profile is required")
	}
	if profile.Sandbox != "danger-full-access" || profile.ApprovalPolicy != "never" {
		return errors.New("Copilot requires sandbox danger-full-access and approval_policy never")
	}
	if (profile.Model == "") != (profile.ReasoningEffort == "") {
		return errors.New("Copilot model and reasoning_effort must both be specified or both omitted")
	}
	return nil
}

func (profile Profile) validateAdapterBinary() error {
	values := map[string]string{
		CodexAdapterID: profile.CodexBinary, ClaudeAdapterID: profile.ClaudeBinary,
		CopilotAdapterID: profile.CopilotBinary, CursorAdapterID: profile.CursorBinary,
		GrokAdapterID: profile.GrokBinary, KimiAdapterID: profile.KimiBinary,
		QwenAdapterID: profile.QwenBinary, OpenCodeAdapterID: profile.OpenCodeBinary,
	}
	for adapter, value := range values {
		if adapter != profile.Adapter && value != "" {
			return fmt.Errorf("binary for adapter %q is not valid for a %q profile", adapter, profile.Adapter)
		}
	}
	return nil
}

func validateRequiredText(value string, maximum int) error {
	if value == "" {
		return errors.New("is required")
	}
	return validateOptionalText(value, maximum)
}

func validateOptionalText(value string, maximum int) error {
	if value == "" {
		return nil
	}
	if len(value) > maximum || value != strings.TrimSpace(value) || strings.IndexByte(value, 0) >= 0 {
		return fmt.Errorf("must be trimmed, NUL-free text of at most %d bytes", maximum)
	}
	return nil
}

func validateOptionalCommand(value string) error {
	if err := validateOptionalText(value, MaximumCommandBytes); err != nil {
		return err
	}
	if strings.ContainsAny(value, "\r\n") {
		return errors.New("must name one executable, not a shell command")
	}
	return nil
}

// rejectDuplicateNames rejects duplicates at every object depth before typed
// decoding. encoding/json otherwise silently accepts the last occurrence.
func rejectDuplicateNames(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := scanJSONValue(decoder); err != nil {
		return err
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return errors.New("trailing JSON data")
	}
	return nil
}

func scanJSONValue(decoder *json.Decoder) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	delimiter, composite := token.(json.Delim)
	if !composite {
		return nil
	}
	switch delimiter {
	case '{':
		seen := make(map[string]struct{})
		for decoder.More() {
			nameToken, err := decoder.Token()
			if err != nil {
				return err
			}
			name, ok := nameToken.(string)
			if !ok {
				return errors.New("object field name is not a string")
			}
			if _, duplicate := seen[name]; duplicate {
				return fmt.Errorf("duplicate field %q", name)
			}
			seen[name] = struct{}{}
			if err := scanJSONValue(decoder); err != nil {
				return err
			}
		}
		closing, err := decoder.Token()
		if err != nil || closing != json.Delim('}') {
			return errors.New("unterminated object")
		}
	case '[':
		for decoder.More() {
			if err := scanJSONValue(decoder); err != nil {
				return err
			}
		}
		closing, err := decoder.Token()
		if err != nil || closing != json.Delim(']') {
			return errors.New("unterminated array")
		}
	default:
		return fmt.Errorf("unexpected delimiter %q", delimiter)
	}
	return nil
}

// Reconciliation backoff defaults: 5s covers a transient endpoint or
// app-server restart without a noticeable delay; 10m bounds an endpoint that
// stays down to six inspection launches an hour per uncertain operation.
const (
	DefaultReconciliationInitialBackoff = 5 * time.Second
	DefaultReconciliationMaxBackoff     = 10 * time.Minute
)

// ReconciliationBackoff returns the configured backoff, or the defaults.
// The initial delay must be positive and the maximum at least the initial.
func (document Document) ReconciliationBackoff() (time.Duration, time.Duration, error) {
	initial, maximum := DefaultReconciliationInitialBackoff, DefaultReconciliationMaxBackoff
	var err error
	if document.ReconciliationInitialBackoff != "" {
		if initial, err = time.ParseDuration(document.ReconciliationInitialBackoff); err != nil {
			return 0, 0, fmt.Errorf("reconciliation_initial_backoff: %w", err)
		}
	}
	if document.ReconciliationMaxBackoff != "" {
		if maximum, err = time.ParseDuration(document.ReconciliationMaxBackoff); err != nil {
			return 0, 0, fmt.Errorf("reconciliation_max_backoff: %w", err)
		}
	}
	if initial <= 0 {
		return 0, 0, errors.New("reconciliation_initial_backoff must be positive")
	}
	if maximum < initial {
		return 0, 0, errors.New("reconciliation_max_backoff must be at least reconciliation_initial_backoff")
	}
	return initial, maximum, nil
}

// Claude launch spacing: several workers resumed together all ask the same account to refresh its session at once, and
// the refresh fails for some of them. A few seconds apart avoids that.
const (
	DefaultClaudeLaunchGap = 3 * time.Second
	MaximumClaudeLaunchGap = 60 * time.Second
)

// ClaudeLaunchGap returns the configured least time between two Claude launches, or the default. Zero means no gap.
func (document Document) ClaudeLaunchGap() (time.Duration, error) {
	if document.ManagedClaudeLaunchGapMs == nil {
		return DefaultClaudeLaunchGap, nil
	}
	// The integer is checked before it becomes a duration, so a huge value cannot overflow past the bound.
	if value := *document.ManagedClaudeLaunchGapMs; value < 0 || value > int(MaximumClaudeLaunchGap/time.Millisecond) {
		return 0, errors.New("managed_claude_launch_gap_ms must be between 0 and 60000")
	}
	return time.Duration(*document.ManagedClaudeLaunchGapMs) * time.Millisecond, nil
}

// DefaultTurnLogMaxTurnsPerWorker keeps about a week of busy-worker history
// without making the manager's private store grow without limit.
const DefaultTurnLogMaxTurnsPerWorker = 2000

// TurnLogRetention returns the finished turn records kept per worker.
func (document Document) TurnLogRetention() (int, error) {
	if document.TurnLogMaxTurnsPerWorker < 0 {
		return 0, errors.New("turn_log_max_turns_per_worker must be positive")
	}
	if document.TurnLogMaxTurnsPerWorker == 0 {
		return DefaultTurnLogMaxTurnsPerWorker, nil
	}
	return document.TurnLogMaxTurnsPerWorker, nil
}
