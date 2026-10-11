package hold

import (
	"bytes"
	"context"
	"encoding/json"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/runtime"
	"github.com/4piu/agent-teamup/internal/settings"
)

// mailboxToolRoom is what the hold's rendered tools need from a room.
type mailboxToolRoom interface {
	connectorchat.RenderedToolRoom
	Attachment() connectorchat.Attachment
}

// holdProjectSettings reads the project at the working directory, the same
// project the hold's room discovers.
var holdProjectSettings = func(ctx context.Context) (settings.Settings, error) {
	return runtime.ProjectSettings(ctx, "")
}

// encodeHoldJSON encodes like the hold stream: JSON without HTML escaping.
func encodeHoldJSON(value any) (json.RawMessage, error) {
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(encoded.Bytes(), []byte("\n")), nil
}

// toolResponseSize measures the tool_response frame line that carries result.
func toolResponseSize(id uint64, result any) (int, error) {
	encoded, err := encodeHoldJSON(result)
	if err != nil {
		return 0, err
	}
	frame, err := encodeHoldJSON(managedFrame{Kind: "tool_response", ID: id, Result: encoded})
	return len(frame) + 1, err
}

// executeMailboxTool runs a rendered tool through the shared renderers. The
// result is the rendered text as a JSON string, which plugins present
// verbatim, measured in the exact tool_response frame carrying it. It also
// returns the instruction bodies the result presented, including pending
// changes it carried where they fit, for the caller to consume once the
// result is delivered.
func executeMailboxTool(ctx context.Context, room mailboxToolRoom, id uint64, method string, raw []byte, pending []connectorchat.Instruction) (json.RawMessage, []connectorchat.Instruction, error) {
	if err := connectorchat.ValidateRenderedTool(method, raw); err != nil {
		return nil, nil, err
	}
	policy, err := holdProjectSettings(ctx)
	if err != nil {
		return nil, nil, err
	}
	// Acknowledging renders only its receipt, so it reads no names.
	snapshot := map[string]any{}
	if method != "acknowledge" {
		if snapshot, err = room.Snapshot(ctx); err != nil {
			return nil, nil, err
		}
	}
	presentation, err := connectorchat.MailboxPresentationFromSnapshot(room.Attachment().MemberID, snapshot, policy,
		func(text string) (int, error) { return toolResponseSize(id, text) })
	if err != nil {
		return nil, nil, err
	}
	rendered, err := connectorchat.ExecuteRenderedTool(ctx, room, method, raw, presentation)
	if err != nil {
		return nil, nil, err
	}
	if rendered, err = connectorchat.DecorateMailboxInstructions(rendered, pending, presentation); err != nil {
		return nil, nil, err
	}
	result, err := encodeHoldJSON(rendered.Text)
	return result, rendered.PresentedInstructions, err
}
