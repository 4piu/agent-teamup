package hold

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"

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

// holdResult is one undecorated model-facing result and the presentation
// that measures it in its tool_response frame.
type holdResult struct {
	rendered     connectorchat.RenderedMailbox
	presentation connectorchat.MailboxPresentation
}

// framePresentation measures text in the tool_response frame for id.
func framePresentation(ctx context.Context, id uint64) (connectorchat.MailboxPresentation, error) {
	policy, err := holdProjectSettings(ctx)
	if err != nil {
		return connectorchat.MailboxPresentation{}, err
	}
	return connectorchat.MailboxPresentation{MaxBytes: int(policy.MaxToolResultBytes),
		EncodedSize: func(text string) (int, error) { return toolResponseSize(id, text) }}, nil
}

// executeMailboxTool runs a rendered tool through the shared renderers,
// measured in the exact tool_response frame that will carry it.
func executeMailboxTool(ctx context.Context, room mailboxToolRoom, id uint64, method string, raw []byte) (holdResult, error) {
	if err := connectorchat.ValidateRenderedTool(method, raw); err != nil {
		return holdResult{}, err
	}
	base, err := framePresentation(ctx, id)
	if err != nil {
		return holdResult{}, err
	}
	// Acknowledging renders only its receipt, so it reads no names.
	snapshot := map[string]any{}
	if method != "acknowledge" {
		if snapshot, err = room.Snapshot(ctx); err != nil {
			return holdResult{}, err
		}
	}
	policy, err := holdProjectSettings(ctx)
	if err != nil {
		return holdResult{}, err
	}
	presentation, err := connectorchat.MailboxPresentationFromSnapshot(room.Attachment().MemberID, snapshot, policy, base.EncodedSize)
	if err != nil {
		return holdResult{}, err
	}
	rendered, err := connectorchat.ExecuteRenderedTool(ctx, room, method, raw, presentation)
	return holdResult{rendered: rendered, presentation: presentation}, err
}

// receiptResult presents a structured result whole as one receipt.
func receiptResult(ctx context.Context, id uint64, value any) (holdResult, error) {
	presentation, err := framePresentation(ctx, id)
	if err != nil {
		return holdResult{}, err
	}
	rendered, err := connectorchat.RenderMailboxReceipt(value, presentation)
	return holdResult{rendered: rendered, presentation: presentation}, err
}

// decorate adds the pending instruction changes that fit and returns the
// encoded result with exactly the changes it presented.
func (result holdResult) decorate(pending []connectorchat.Instruction) (json.RawMessage, []connectorchat.Instruction, error) {
	rendered, err := connectorchat.DecorateMailboxInstructions(result.rendered, pending, result.presentation)
	if err != nil {
		return nil, nil, err
	}
	encoded, err := encodeHoldJSON(rendered.Text)
	return encoded, rendered.PresentedInstructions, err
}

// statusResult reports identity and presence. It carries no aggregate that
// grows with the room: channels page through room_snapshot, and pending
// instruction changes reach the model only through the size-gated decoration.
// It consumes no instruction state.
func statusResult(ctx context.Context, room connectorchat.ToolRoom, raw []byte) (map[string]any, error) {
	var input connectorchat.EmptyInput
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil || decoder.More() {
		return nil, errors.New("status takes no arguments")
	}
	attachment := room.Attachment()
	snapshot, err := room.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	var member map[string]any
	if members, ok := snapshot["members"].([]any); ok {
		for _, value := range members {
			if current, ok := value.(map[string]any); ok && current["id"] == attachment.MemberID {
				member = current
				break
			}
		}
	}
	return map[string]any{
		"attached": true, "connected": room.Connected(), "member_id": attachment.MemberID, "authority_epoch": attachment.AuthorityEpoch,
		"member": member, "native_subject": attachment.NativeSubject,
	}, nil
}
