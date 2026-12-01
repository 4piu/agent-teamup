package connectorchat

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// HideHookTools leaves hook handlers registered for tools/call while filtering
// their entries from every tools/list response.
func HideHookTools(server *mcp.Server) {
	server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, request mcp.Request) (mcp.Result, error) {
			result, err := next(ctx, method, request)
			listed, ok := result.(*mcp.ListToolsResult)
			if err != nil || !ok {
				return result, err
			}

			visible := *listed
			visible.Tools = make([]*mcp.Tool, 0, len(listed.Tools))
			for _, tool := range listed.Tools {
				switch tool.Name {
				case "attach", "session_check", "session_event":
					continue
				}
				visible.Tools = append(visible.Tools, tool)
			}
			return &visible, nil
		}
	})
}
