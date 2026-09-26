package httpapi

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/4piu/agent-teamup/internal/chat"
)

const (
	maxAdapterIDBytes        = 128
	maxAdapterVersionBytes   = 128
	maxSubjectNamespaceBytes = 128
)

// AgentAdapterPermission is a non-secret, exact-match authorization for one
// connector profile. Subject values are deliberately not configuration or
// credentials: the adapter owns and validates those values after bootstrap.
type AgentAdapterPermission struct {
	AdapterID        string `json:"adapter_id"`
	AdapterVersion   string `json:"adapter_version"`
	SubjectNamespace string `json:"subject_namespace"`
}

type agentAdapterKey struct {
	adapterID        string
	adapterVersion   string
	subjectNamespace string
}

// AgentBootstrapAllowlist authorizes only configured adapter triples. An empty
// allowlist is the production default-deny policy.
type AgentBootstrapAllowlist struct {
	allowed map[agentAdapterKey]struct{}
}

// NewAgentBootstrapAllowlist validates and copies a bounded list of exact
// adapter permissions. It rejects wildcard-like or otherwise malformed names
// rather than assigning prefix, glob, or normalization semantics to them.
func NewAgentBootstrapAllowlist(entries []AgentAdapterPermission) (*AgentBootstrapAllowlist, error) {
	allowed := make(map[agentAdapterKey]struct{}, len(entries))
	for index, entry := range entries {
		if err := validateAdapterName(entry.AdapterID, maxAdapterIDBytes, false); err != nil {
			return nil, fmt.Errorf("agent adapter %d adapter_id: %w", index, err)
		}
		if err := validateAdapterName(entry.AdapterVersion, maxAdapterVersionBytes, false); err != nil {
			return nil, fmt.Errorf("agent adapter %d adapter_version: %w", index, err)
		}
		if err := validateAdapterName(entry.SubjectNamespace, maxSubjectNamespaceBytes, true); err != nil {
			return nil, fmt.Errorf("agent adapter %d subject_namespace: %w", index, err)
		}
		key := agentAdapterKey{entry.AdapterID, entry.AdapterVersion, entry.SubjectNamespace}
		if _, exists := allowed[key]; exists {
			return nil, fmt.Errorf("duplicate agent adapter permission at index %d", index)
		}
		allowed[key] = struct{}{}
	}
	return &AgentBootstrapAllowlist{allowed: allowed}, nil
}

func validateAdapterName(value string, maximum int, allowSlash bool) error {
	if value == "" || len(value) > maximum || !utf8.ValidString(value) || value != strings.TrimSpace(value) {
		return errors.New("must be a non-empty bounded UTF-8 name without surrounding whitespace")
	}
	previousSeparator := false
	for index, character := range value {
		alphanumeric := character >= 'a' && character <= 'z' || character >= '0' && character <= '9'
		separator := character == '.' || character == '-' || character == '_' || allowSlash && character == '/'
		if !alphanumeric && !separator {
			return errors.New("must contain only lowercase ASCII letters, digits, '.', '-', '_' and permitted '/'")
		}
		if separator && (index == 0 || previousSeparator) {
			return errors.New("must use non-empty name segments")
		}
		previousSeparator = separator
	}
	if previousSeparator {
		return errors.New("must end with a letter or digit")
	}
	return nil
}

func (policy *AgentBootstrapAllowlist) AuthorizeAgentBootstrap(_ context.Context, request AgentBootstrapRequest) error {
	if policy == nil {
		return chat.ErrForbidden
	}
	key := agentAdapterKey{request.AdapterID, request.AdapterVersion, request.SubjectNamespace}
	if _, allowed := policy.allowed[key]; !allowed {
		return chat.ErrForbidden
	}
	return nil
}

func (policy *AgentBootstrapAllowlist) AdmitAgentBootstrap(ctx context.Context, request AgentBootstrapRequest, issue func() (chat.AgentAttachment, error)) (chat.AgentAttachment, error) {
	if err := policy.AuthorizeAgentBootstrap(ctx, request); err != nil {
		return chat.AgentAttachment{}, err
	}
	return issue()
}
