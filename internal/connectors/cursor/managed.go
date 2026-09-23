// Package cursor owns the core-side managed Cursor room identity. Cursor BYOC
// is intentionally absent until project-MCP invocation identity is proven.
package cursor

import (
	"context"
	"io"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/copilot"
)

const (
	AdapterID        = "teamup.cursor"
	AdapterVersion   = "1"
	SubjectNamespace = "cursor/acp-session-v1"
	PromptMethodID   = "cursor/execute-prompt"
)

func RunManagedHold(ctx context.Context, input io.Reader, output io.Writer, sessionID string) error {
	return copilot.RunManagedHoldProfile(ctx, input, output, sessionID, connectorchat.Profile{
		AdapterID: AdapterID, AdapterVersion: AdapterVersion, SubjectNamespace: SubjectNamespace,
		DisplayPrefix: "Cursor", Description: "Cursor CLI managed ACP conversation",
	}, PromptMethodID)
}
