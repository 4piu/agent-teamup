package claude

import (
	"context"
	"encoding/json"
	"fmt"
	"io"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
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

type claudePolicyWakeSource interface {
	WaitRoomInstructionsChange(context.Context) (*connectorchat.PresentedRoomInstructions, error)
	IsCurrentRoomInstructions(*connectorchat.PresentedRoomInstructions) bool
	Snapshot(context.Context) (map[string]any, error)
	Attachment() connectorchat.Attachment
}

type claudePolicyHints struct {
	last *connectorchat.PresentedRoomInstructions // owned by the single submit loop
}

// A policy signal is spent once, without consuming its body. Busy, paused or
// offline members get the whole update on their next ordinary interaction.
// This runs on the same submission loop as mailbox wakes, never concurrently.
func (hints *claudePolicyHints) submit(ctx context.Context, room claudePolicyWakeSource, target WakeTarget, shown *connectorchat.PresentedRoomInstructions, diagnostics io.Writer) {
	if !room.IsCurrentRoomInstructions(shown) {
		return
	}
	if last := hints.last; last != nil && last.SessionGeneration == shown.SessionGeneration && last.Instructions.RoomID == shown.Instructions.RoomID && last.Instructions.Revision == shown.Instructions.Revision {
		return
	}
	snapshot, err := room.Snapshot(connectorchat.Passive(ctx))
	if err != nil {
		return
	}
	data, err := json.Marshal(snapshot)
	if err != nil {
		return
	}
	var current connectorchat.ContextSnapshot
	if json.Unmarshal(data, &current) != nil {
		return
	}
	allowed := false
	attachment := room.Attachment()
	count := 0
	for _, member := range current.Members {
		if member.ID == attachment.MemberID {
			count++
			allowed = member.AuthorityEpoch == attachment.AuthorityEpoch && member.Kind == "agent" && member.Membership == "active" && member.Presence == "online" && !member.DeliveryPaused && member.Activity != nil && !member.Activity.Historical && member.Activity.Status == "idle" && member.Activity.ObservedAt != nil && !member.Activity.ObservedAt.IsZero()
		}
	}
	if count != 1 || !allowed || ctx.Err() != nil || !room.IsCurrentRoomInstructions(shown) {
		return
	}
	hints.last = shown.Clone() // spend the attempt even if its outcome is unknown
	if err := target.Wake(ctx, `Teamup room instructions changed; call read_instructions with {"room":true}.`); err != nil && diagnostics != nil && ctx.Err() == nil {
		_, _ = fmt.Fprintln(diagnostics, "teamup: room instruction hint was not confirmed; the policy remains pending")
	}
}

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
