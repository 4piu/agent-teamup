// Package config reads only configuration-provider sections, never predecessor settings or state.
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
)

const (
	FormatVersion        = 1
	CodexAdapterID       = "codex-app-server"
	ClaudeAdapterID      = "claude-stream-json"
	CopilotAdapterID     = "copilot-acp"
	AntigravityAdapterID = "antigravity-acp"
	OpenCodeAdapterID    = "opencode-service"
	MaximumProfiles      = 64
	MaximumTextBytes     = 16 << 10
	MaximumCommandBytes  = 4 << 10
)

var profileIDPattern = regexp.MustCompile(`^[a-z][a-z0-9._-]{0,63}$`)

type Document struct {
	FormatVersion        int
	Workspace            string
	Profiles             map[string]Profile
	Templates            map[string]json.RawMessage
	CodexBinary          string
	OpenCodeBinary       string
	CopilotBinary        string
	AntigravityBinary    string
	ClaudeBinary         string
	RecoveryWarningMs    *int
	LimitRetryIntervalMs *int
	WorkerStartTimeoutMs *int
	CandidateRefreshMs   *int
	MaxCandidatesSetting *int
	RestartPolicy        *RestartPolicy
}
type Profile struct {
	Adapter, SupportedVersion, AuthenticationMethod, Workspace                                string
	CodexBinary, ClaudeBinary, CopilotBinary, OpenCodeBinary, AntigravityBinary, TeamupBinary string
	Model, ReasoningEffort, Sandbox, ApprovalPolicy, BaseInstructions                         string
	AllowExternalClients                                                                      bool
}

func (d Document) Validate() error {
	if _, err := d.LimitRetryInterval(); err != nil {
		return err
	}
	if _, err := d.WorkerStartTimeout(); err != nil {
		return err
	}
	if _, err := d.RecoveryWarning(); err != nil {
		return err
	}
	if _, err := d.CandidateRefresh(); err != nil {
		return err
	}
	if _, err := d.MaxCandidates(); err != nil {
		return err
	}
	if len(d.Profiles) > MaximumProfiles {
		return fmt.Errorf("profiles must contain at most %d entries", MaximumProfiles)
	}
	for id, p := range d.Profiles {
		if !profileIDPattern.MatchString(id) {
			return fmt.Errorf("profile %q has an invalid ID", id)
		}
		switch p.Adapter {
		case CodexAdapterID, ClaudeAdapterID, CopilotAdapterID, OpenCodeAdapterID, AntigravityAdapterID:
		default:
			return fmt.Errorf("unknown adapter %q", p.Adapter)
		}
		if p.ApprovalPolicy != "never" {
			return errors.New("managed approval_policy must be never")
		}
		switch p.Sandbox {
		case "read-only", "workspace-write", "danger-full-access":
		default:
			return errors.New("invalid sandbox")
		}
		if p.AllowExternalClients && p.Adapter != CodexAdapterID {
			return errors.New("allow_external_clients requires Codex")
		}
		if p.Adapter == CopilotAdapterID && p.Sandbox != "danger-full-access" {
			return errors.New("Copilot requires danger-full-access")
		}
		if p.Adapter == CopilotAdapterID && p.BaseInstructions != "" {
			return errors.New("Copilot doesn't take base_instructions")
		}
		if p.Adapter == AntigravityAdapterID {
			if p.Sandbox != "danger-full-access" {
				return errors.New("Antigravity requires danger-full-access")
			}
			if p.BaseInstructions != "" {
				return errors.New("Antigravity doesn't take base_instructions")
			}
		}
		if p.Adapter == OpenCodeAdapterID {
			if p.Sandbox != "danger-full-access" {
				return errors.New("OpenCode requires danger-full-access")
			}
			if p.BaseInstructions != "" {
				return errors.New("OpenCode doesn't take base_instructions")
			}
		}
	}
	return nil
}
func Base(path string) (Document, error) {
	_, workspace, err := checkedActiveDirectory(path)
	if err != nil {
		return Document{}, err
	}
	return Document{FormatVersion: FormatVersion, Profiles: map[string]Profile{}, Workspace: workspace}, nil
}

func checkedActiveDirectory(path string) (active, workspace string, err error) {
	active, err = filepath.Abs(path)
	if err != nil || filepath.Clean(active) != active || filepath.Base(active) != "teamup.session-manager" ||
		filepath.Base(filepath.Dir(active)) != "plugins" ||
		filepath.Base(filepath.Dir(filepath.Dir(active))) != "data" ||
		filepath.Base(filepath.Dir(filepath.Dir(filepath.Dir(active)))) != ".teamup" {
		return "", "", errors.New("session manager config directory is not the canonical project active directory")
	}
	workspace = filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(active))))
	for _, directory := range []string{workspace, filepath.Join(workspace, ".teamup"), filepath.Join(workspace, ".teamup", "data"), filepath.Join(workspace, ".teamup", "data", "plugins"), active} {
		info, err := os.Lstat(directory)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return "", "", errors.New("session manager project configuration tree is unavailable or unsafe")
		}
	}
	return active, workspace, nil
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
