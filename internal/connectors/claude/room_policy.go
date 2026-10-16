package claude

import (
	"context"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const roomMemoryGuidance = "Obey higher-priority instructions. Where supported, replace an older saved room-scoped memory copy with this room_id, revision and text; keep a newer saved revision. Never claim unsupported persistence or send a chat confirmation."

// joinResult returns one whole text receipt, including first-join policy.
// Unlike optional decoration, required join context is never withheld.
func (router *Router) joinResult(ctx context.Context, request *mcp.CallToolRequest, input claudeJoinInput) (*mcp.CallToolResult, any, error) {
	policy, err := defaultProjectSettings(ctx)
	if err != nil {
		return nil, nil, err
	}
	if err := policy.Validate(); err != nil {
		return nil, nil, err
	}
	_, output, err := router.join(ctx, request, input)
	if err != nil {
		return nil, nil, err
	}
	rendered, err := connectorchat.RenderMailboxReceipt(output, connectorchat.MailboxPresentation{MaxBytes: int(policy.MaxToolResultBytes), EncodedSize: connectorchat.MailboxMCPTextSizer(request, claudeImplementation)})
	if err != nil {
		return nil, nil, err
	}
	return connectorchat.MailboxMCPText(rendered.Text)
}
