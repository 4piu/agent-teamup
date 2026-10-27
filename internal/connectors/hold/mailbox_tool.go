package hold

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/settings"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// mailboxToolRoom is what the hold's rendered tools need from a room.
type mailboxToolRoom interface {
	connectorchat.RenderedToolRoom
	Attachment() connectorchat.Attachment
	EnsureConnected(context.Context) error
}

// holdProjectSettings is the policy used before a room is attached: the
// documented defaults. It reads no file. Once the room is attached, the
// serving settings come from its snapshot, which config.changed refreshes.
var holdProjectSettings = func(context.Context) (settings.Settings, error) {
	return settings.Defaults(), nil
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
// that measures it in its final model-facing encoding.
type holdResult struct {
	rendered     connectorchat.RenderedMailbox
	presentation connectorchat.MailboxPresentation
}

// resultEnvelope names how the stream's reader re-wraps a tool result for the
// model. Without one, the tool_response frame line itself is measured: Pi and
// Amp present the bare text, which the frame bounds from above.
//
// Decision: the reader states its final encoding on each tool_request, and
// the hold measures that encoding before it selects or performs anything.
// Serves: the budget bounds what the model receives, and a result is never
// cut or refused after its effect. Evidence: a managed ACP bridge returns the
// text as an MCP tool result, whose SDK encoding escapes HTML and, from
// protocol 2026-07-28, adds the server identity; the frame does neither.
// Alternative: a fixed safety margin under-measures escaped text or wastes
// budget; re-measuring in the bridge happens after the effect. Cost: one
// optional request field the reader must keep matching its server.
type resultEnvelope struct {
	Kind            string `json:"kind"`
	ProtocolVersion string `json:"protocol_version,omitempty"`
	ServerName      string `json:"server_name"`
	ServerVersion   string `json:"server_version"`
}

// resultSizer measures text in the final encoding of the result for id.
func resultSizer(id uint64, envelope *resultEnvelope) (func(string) (int, error), error) {
	if envelope == nil {
		return func(text string) (int, error) { return toolResponseSize(id, text) }, nil
	}
	if envelope.Kind != "mcp" || envelope.ServerName == "" || envelope.ServerVersion == "" {
		return nil, errors.New("unsupported Teamup tool result envelope")
	}
	request := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{}}
	if envelope.ProtocolVersion != "" {
		request.Params.Meta = mcp.Meta{mcp.MetaKeyProtocolVersion: envelope.ProtocolVersion}
	}
	return connectorchat.MailboxMCPTextSizer(request, mcp.Implementation{Name: envelope.ServerName, Version: envelope.ServerVersion}), nil
}

// basePresentation reads the result budget. Callers read it before any
// effect, so a configuration failure never follows a committed write.
func basePresentation(ctx context.Context, size func(string) (int, error)) (connectorchat.MailboxPresentation, error) {
	policy, err := holdProjectSettings(ctx)
	if err != nil {
		return connectorchat.MailboxPresentation{}, err
	}
	if err := policy.Validate(); err != nil {
		return connectorchat.MailboxPresentation{}, err
	}
	return connectorchat.MailboxPresentation{MaxBytes: int(policy.MaxToolResultBytes), EncodedSize: size}, nil
}

// executeMailboxTool runs a rendered tool through the shared renderers,
// measured in the final encoding that will carry it.
func executeMailboxTool(ctx context.Context, room mailboxToolRoom, size func(string) (int, error), method string, raw []byte) (holdResult, error) {
	if err := connectorchat.ValidateRenderedTool(method, raw); err != nil {
		return holdResult{}, err
	}
	// Acknowledging renders only its receipt, so it reads no names. Its POST
	// is passive, so the agent's explicit handling registers use first.
	snapshot := map[string]any{}
	var err error
	if method == "acknowledge" {
		err = room.EnsureConnected(ctx)
	} else {
		snapshot, err = room.Snapshot(ctx)
	}
	if err != nil {
		return holdResult{}, err
	}
	policy, err := holdProjectSettings(ctx)
	if source, ok := room.(interface {
		PresentationSettings(context.Context) (settings.Settings, error)
	}); ok {
		policy, err = source.PresentationSettings(ctx)
	}
	if err != nil {
		return holdResult{}, err
	}
	presentation, err := connectorchat.MailboxPresentationFromSnapshot(room.Attachment().MemberID, snapshot, policy, size)
	if err != nil {
		return holdResult{}, err
	}
	ctx, presentation.ResolveSettings = connectorchat.BindOperationSettings(ctx, room)
	rendered, err := connectorchat.ExecuteRenderedTool(ctx, room, method, raw, presentation)
	return holdResult{rendered: rendered, presentation: presentation}, err
}

// receiptResult presents a structured result whole as one receipt, in a
// presentation read before the effect that produced it.
func receiptResult(value any, presentation connectorchat.MailboxPresentation) (holdResult, error) {
	rendered, err := connectorchat.RenderMailboxReceipt(value, presentation)
	return holdResult{rendered: rendered, presentation: presentation}, err
}

// decorate adds the pending instruction changes that fit and returns the
// encoded result with exactly the changes it presented.
func (result holdResult) decorate(pending []connectorchat.Instruction) (json.RawMessage, []connectorchat.Instruction, error) {
	if result.rendered.RoomPolicyRead {
		encoded, err := encodeHoldJSON(result.rendered.Text)
		return encoded, result.rendered.PresentedInstructions, err
	}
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
