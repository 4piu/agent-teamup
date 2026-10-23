package codex

import (
	"context"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func (connector *Connector) leave(ctx context.Context, request *mcp.CallToolRequest, input connectorchat.LeaveInput) (*mcp.CallToolResult, any, error) {
	if err := connectorchat.ValidateJoinKey(input.IdempotencyKey); err != nil {
		return nil, nil, err
	}
	room, err := connector.boundChatRoom(request, false)
	if err != nil {
		return nil, nil, err
	}
	ctx, presentation, err := connector.boundReceiptPresentation(ctx, request, room)
	if err != nil {
		return nil, nil, err
	}
	value, err := connectorchat.ExecuteLeave(ctx, room, input)
	if err != nil {
		return nil, nil, err
	}
	return connector.receiptResult(room, value, presentation)
}

func (router *byocRouter) leave(ctx context.Context, request *mcp.CallToolRequest, input connectorchat.LeaveInput) (*mcp.CallToolResult, any, error) {
	if err := connectorchat.ValidateJoinKey(input.IdempotencyKey); err != nil {
		return nil, nil, err
	}
	return router.receipt(ctx, request, func(ctx context.Context, room pushRoom) (map[string]any, error) {
		return connectorchat.ExecuteLeave(ctx, room, input)
	})
}
