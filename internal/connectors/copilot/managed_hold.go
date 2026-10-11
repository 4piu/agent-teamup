package copilot

import (
	"context"
	"io"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/hold"
)

// PromptMethodID is Copilot's managed ACP prompt method.
const PromptMethodID = "copilot/execute-prompt"

// RunManagedHold keeps the exact managed Copilot member present, executes
// bounded tool calls, and relays mailbox wake-ups as ACP prompts over one
// private multiplexed stdio stream, through the shared hold.
func RunManagedHold(ctx context.Context, input io.Reader, output io.Writer, sessionID string) error {
	return hold.RunManagedHoldProfile(ctx, input, output, sessionID, managedBootstrapProfile(), PromptMethodID)
}

func managedBootstrapProfile() connectorchat.Profile {
	return connectorchat.Profile{
		AdapterID: "copilot-acp", AdapterVersion: AdapterVersion, SubjectNamespace: SubjectNamespace,
		DisplayPrefix: "Copilot", Description: "GitHub Copilot CLI managed ACP conversation",
	}
}
