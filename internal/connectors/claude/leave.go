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
	ctx, resolveSettings := connectorchat.BindOperationSettings(ctx, room)
	value, err := connectorchat.ExecuteLeave(ctx, room, input)
	if err != nil {
		return nil, nil, err
	}
	connector.removeRecords()
	return connector.receiptResultWithSettings(ctx, request, room, value, resolveSettings)
}
