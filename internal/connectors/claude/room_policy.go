package claude

import (
	"context"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const roomMemoryGuidance = connectorchat.RoomPolicyGuidance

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
	result, structured, err := connectorchat.MailboxMCPText(rendered.Text)
	if err == nil && output.RoomInstructions != nil {
		router.mu.Lock()
		current := router.active
		if router.current != input.SessionID {
			current = nil
		}
		router.mu.Unlock()
		if current != nil {
			current.presentMu.Lock()
			room, boundErr := current.boundRoom()
			if boundErr == nil {
				if pending := room.PendingRoomInstructions(); pending != nil && pending.Instructions.Equal(*output.RoomInstructions) {
					room.ConsumePresentedRoomInstructions(pending)
				}
			}
			current.presentMu.Unlock()
		}
	}
	return result, structured, err
}
