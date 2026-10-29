package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/settings"
)

// mailboxWakeEvent is the private event the plugin turns into one native
// prompt: the content-free unread summary and the wake kind. The plugin
// chooses the native delivery for the kind; the bridge reports nothing back.
type mailboxWakeEvent struct {
	Prompt  string `json:"prompt"`
	Content string `json:"content,omitempty"`
	Kind    string `json:"kind"`
}

type wakeRoom interface {
	connectorchat.OwnMemberReader
	NextMailboxWake(context.Context) (connectorchat.MailboxWake, error)
	IsCurrentSession(uint64) bool
}

// runMailboxWakes passes each wake-up of the room's current session to
// submit. A wake-up from a replaced session is dropped: the server wakes the
// new session itself. It ends when the room closes or ctx ends.
func runMailboxWakes(ctx context.Context, room wakeRoom, submit func(mailboxWakeEvent)) {
	for {
		wake, err := room.NextMailboxWake(ctx)
		if err != nil {
			return
		}
		if !room.IsCurrentSession(wake.Generation) {
			continue
		}
		kind := "normal"
		if wake.Kind == "priority" {
			kind = "priority"
		}
		prompt := connectorchat.PrepareWakeFrom(ctx, room, wake)
		if ctx.Err() != nil || !room.IsCurrentSession(wake.Generation) {
			continue
		}
		if connectorchat.MailPaused(room) {
			continue
		}

		if ctx.Err() != nil || !room.IsCurrentSession(wake.Generation) {
			continue
		}
		submit(mailboxWakeEvent{Prompt: prompt.Summary, Content: prompt.Content, Kind: kind})
	}
}

func encodeWake(encoder *bridgeEncoder, wake mailboxWakeEvent) error {
	payload, err := json.Marshal(wake)
	if err != nil {
		return err
	}
	return encoder.encode(bridgeFrame{Version: bridgeProtocolVersion, Kind: "event", Method: "mailbox.wake", Payload: payload})
}

// opencodeProjectSettings is the policy used before a room is attached: the
// documented defaults. It reads no file. The attached room's snapshot, which
// config.changed refreshes, supplies the serving settings.
var opencodeProjectSettings = func(context.Context, string) (settings.Settings, error) {
	return settings.Defaults(), nil
}

// longestFrameID is the longest bridge frame ID, so a response measured with
// it is never smaller than the real one.
var longestFrameID = strings.Repeat("x", 128)

// bridgeResultSize measures the bridge response frame line that carries result.
func bridgeResultSize(result any) (int, error) {
	payload, err := json.Marshal(result)
	if err != nil {
		return 0, err
	}
	frame, err := json.Marshal(bridgeFrame{Version: bridgeProtocolVersion, Kind: "response", ID: longestFrameID, Payload: payload})
	return len(frame) + 1, err
}

func frameTextSize(text string) (int, error) { return bridgeResultSize(text) }

// validateModelTool checks a model-facing tool's input before any room is
// attached, so invalid input never attaches or starts a server.
func validateModelTool(tool string, payload json.RawMessage) error {
	switch {
	case connectorchat.RoomAdminTool(tool):
		_, err := connectorchat.EncodeRoomAdmin(tool, payload)
		return err
	case connectorchat.RenderedToolMethod(tool):
		return connectorchat.ValidateRenderedTool(tool, payload)
	case tool == "status":
		return requireEmptyPayload(payload)
	case tool == "send":
		var input connectorchat.SendRequest
		return decodePayload(payload, &input)
	case tool == "leave":
		return connectorchat.ValidateLeavePayload(payload)
	default:
		return connectorchat.ErrUnsupportedToolMethod
	}
}

// executeModelTool runs one validated model-facing tool and returns its
// undecorated text with the presentation that measures it in the bridge
// response frame. Rendered tools use the shared renderers; structured
// results (status, send, leave) are presented whole as one receipt. receipt,
// when set, may add bridge diagnostics to a structured result first.
func executeModelTool(ctx context.Context, room persistentRoom, projectRoot, tool string, payload json.RawMessage, receipt func(map[string]any)) (connectorchat.RenderedMailbox, connectorchat.MailboxPresentation, error) {
	// Policy is read before any effect, so a configuration failure never
	// reports failure for a send or leave that committed.
	policy, err := opencodeProjectSettings(ctx, projectRoot)
	if err != nil {
		return connectorchat.RenderedMailbox{}, connectorchat.MailboxPresentation{}, err
	}
	return executeModelToolWithPolicy(ctx, room, tool, payload, receipt, policy)
}

// A BYOC caller preflights policy before borrowing an attachment; a managed
// caller has already attached. Both use the same receipt and frame sizing.
func executeModelToolWithPolicy(ctx context.Context, room persistentRoom, tool string, payload json.RawMessage, receipt func(map[string]any), policy settings.Settings) (connectorchat.RenderedMailbox, connectorchat.MailboxPresentation, error) {
	ctx, resolve := connectorchat.BindOperationSettings(ctx, room)
	if connectorchat.RenderedToolMethod(tool) {
		return mailboxTool(ctx, room, policy, tool, payload)
	}
	var value map[string]any
	var err error
	switch tool {
	case "status":
		value, err = statusResult(ctx, room)
	case "send":
		var input connectorchat.SendRequest
		if err = decodePayload(payload, &input); err == nil {
			value, err = room.Send(ctx, input)
		}
	case "leave":
		var input connectorchat.LeaveInput
		if err = decodePayload(payload, &input); err == nil {
			value, err = connectorchat.ExecuteLeave(ctx, room, input)
		}
	default:
		if connectorchat.RoomAdminTool(tool) {
			admin, ok := room.(connectorchat.RoomAdminRoom)
			if !ok {
				err = connectorchat.ErrUnsupportedToolMethod
			} else {
				value, err = connectorchat.ExecuteRoomAdmin(ctx, admin, tool, payload)
			}
		} else {
			err = connectorchat.ErrUnsupportedToolMethod
		}
	}
	if err != nil {
		return connectorchat.RenderedMailbox{}, connectorchat.MailboxPresentation{}, err
	}
	if value == nil {
		value = map[string]any{}
	}
	if receipt != nil {
		receipt(value)
	}
	presentation := connectorchat.MailboxPresentation{MaxBytes: int(policy.MaxToolResultBytes), EncodedSize: frameTextSize, ResolveSettings: resolve}
	rendered, err := connectorchat.RenderMailboxReceipt(value, presentation)
	if err == nil && tool == "status" {
		if source, ok := room.(interface{ RecentProblems() []string }); ok {
			if lines := source.RecentProblems(); len(lines) != 0 {
				rendered.Text += "\n\nRecent problems:\n" + strings.Join(lines, "\n")
				rendered.EncodedBytes, err = presentation.EncodedSize(rendered.Text)
				if err == nil && rendered.EncodedBytes < 0 {
					err = errors.New("model output encoder returned a negative size")
				}
				if err == nil && rendered.EncodedBytes > presentation.MaxBytes && !rendered.Oversized {
					rendered.Oversized = true
					rendered.Text = "[oversized result: exceeds max_tool_result_bytes; returned whole]\n" + rendered.Text
					rendered.EncodedBytes, err = presentation.EncodedSize(rendered.Text)
				}
			}
		}
	}
	return rendered, presentation, err
}

// mailboxTool runs a rendered tool through the shared renderers, measured in
// the bridge response frame carrying its text, which the plugin presents
// verbatim.
func mailboxTool(ctx context.Context, room persistentRoom, policy settings.Settings, tool string, payload json.RawMessage) (connectorchat.RenderedMailbox, connectorchat.MailboxPresentation, error) {
	// Acknowledging renders only its receipt, so it reads no names. Its POST
	// is passive, so the agent's explicit handling registers use first.
	snapshot := map[string]any{}
	var err error
	var query connectorchat.ReadInstructionsRequest
	if tool == "read_instructions" {
		_ = json.Unmarshal(payload, &query)
	}
	if query.Room {
		// No snapshot/Ensure is needed for one explicit room-policy GET.
	} else if tool == "acknowledge" {
		err = room.EnsureConnected(ctx)
	} else {
		snapshot, err = room.Snapshot(ctx)
	}
	if err != nil {
		return connectorchat.RenderedMailbox{}, connectorchat.MailboxPresentation{}, err
	}
	presentation, err := connectorchat.MailboxPresentationFromSnapshot(room.Attachment().MemberID, snapshot, policy, frameTextSize)
	if err != nil {
		return connectorchat.RenderedMailbox{}, connectorchat.MailboxPresentation{}, err
	}
	ctx, presentation.ResolveSettings = connectorchat.BindOperationSettings(ctx, room)
	rendered, err := connectorchat.ExecuteRenderedTool(ctx, room, tool, payload, presentation)
	return rendered, presentation, err
}

// statusResult reports identity and presence only. Channels page through
// room_snapshot, and pending instruction changes reach the model only through
// the size-gated decoration; status consumes no instruction state.
func statusResult(ctx context.Context, room persistentRoom) (map[string]any, error) {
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
