package claude

import (
	"context"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func (connector *Connector) leave(ctx context.Context, request *mcp.CallToolRequest, input connectorchat.LeaveInput) (*mcp.CallToolResult, any, error) {
	if err := connectorchat.ValidateJoinKey(input.IdempotencyKey); err != nil {
		return nil, nil, err
	}
	room, err := connector.roomForTool()
	if err != nil {
		return nil, nil, err
	}
	value, err := connectorchat.ExecuteLeave(ctx, room, input)
	if err != nil {
		return nil, nil, err
	}
	return connector.receiptResult(ctx, request, nil, value)
}
