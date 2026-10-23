package claude

import (
	"context"
	"errors"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/settings"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const roomMemoryGuidance = connectorchat.RoomPolicyGuidance

func claudeRoomInstructionsSchema() *jsonschema.Schema {
	schema := connectorchat.ReadInstructionsToolSchema()
	schema.Properties["session_id"] = &jsonschema.Schema{Type: "string", Description: "your Claude session ID from the latest Teamup session_id context line"}
	schema.Required = append(schema.Required, "session_id")
	return schema
}

// joinResult returns one whole text receipt, including first-join policy.
// Unlike optional decoration, required join context is never withheld.
func (router *Router) joinResult(ctx context.Context, request *mcp.CallToolRequest, input claudeJoinInput) (*mcp.CallToolResult, any, error) {
	_, output, err := router.join(ctx, request, input)
	if err != nil {
		return nil, nil, err
	}
	var policy settings.Settings
	if output.Outcome == "joined_ready" {
		router.mu.Lock()
		connector := router.active
		if router.current != input.SessionID {
			connector = nil
		}
		router.mu.Unlock()
		if connector == nil {
			return nil, nil, errors.New("joined Teamup room is no longer attached")
		}
		room, roomErr := connector.boundRoom()
		if roomErr != nil {
			return nil, nil, roomErr
		}
		policy, err = room.PresentationSettings(ctx)
	} else {
		policy, err = defaultProjectSettings(ctx)
	}
	if err != nil {
		return nil, nil, err
	}
	if err := policy.Validate(); err != nil {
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
