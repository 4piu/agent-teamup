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
	presentation, err := connector.receiptPresentation(ctx, request)
	if err != nil {
		return nil, nil, err
	}
	room, err := connector.boundChatRoom(request, false)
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
	value, err := router.call(ctx, request, func(ctx context.Context, room pushRoom) (map[string]any, error) {
		return connectorchat.ExecuteLeave(ctx, room, input)
	})
	return nil, value, err
}
