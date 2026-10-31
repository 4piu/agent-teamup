package copilot

import (
	"context"
	"encoding/json"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"strings"
	"sync"
)

type toolPresentation struct {
	mu                  sync.Mutex
	currentInstructions []instruction
	pendingInstructions []instruction
	instructionsSeen    bool
	instructionsChanged bool
	roomPolicy          roomPolicyPresentation
	decorate            func(value any)
	enter               func(room *copilotRoom) (current bool, leave func())
}

func validatePresentedTool(method string, payload json.RawMessage) error {
	switch method {
	case "chat.status", "chat.instructions", "chat.snapshot", "chat.history", "chat.inbox", "chat.message", "chat.send", "chat.leave",
		"chat.react_add", "chat.react_remove", "chat.reactions",
		"chat." + connectorchat.ToolQuestionBatchSubmit, "chat." + connectorchat.ToolQuestionBatchWithdraw, "chat." + connectorchat.ToolQuestionBatches:
	default:
		if !connectorchat.RoomAdminTool(strings.TrimPrefix(method, "chat.")) || !strings.HasPrefix(method, "chat.") {
			return connectorchat.ErrUnsupportedToolMethod
		}
		if _, err := connectorchat.EncodeRoomAdmin(strings.TrimPrefix(method, "chat."), payload); err != nil {
			return err
		}
	}
	rendered, mailbox := renderedBridgeMethods[method]
	if mailbox {
		// Invalid rendered-tool input never attaches.
		if err := connectorchat.ValidateRenderedTool(rendered, payload); err != nil {
			return err
		}
	}
	if method == "chat.leave" {
		if err := connectorchat.ValidateLeavePayload(payload); err != nil {
			return err
		}
	}
	return nil
}
func runPresentedTool(ctx context.Context, room *copilotRoom, state *toolPresentation, method string, payload json.RawMessage) (string, error) {
	switch method {
	case "chat.status", "chat.instructions", "chat.snapshot", "chat.history", "chat.inbox", "chat.message", "chat.send", "chat.leave",
		"chat.react_add", "chat.react_remove", "chat.reactions",
		"chat." + connectorchat.ToolQuestionBatchSubmit, "chat." + connectorchat.ToolQuestionBatchWithdraw, "chat." + connectorchat.ToolQuestionBatches:
	default:
		if !connectorchat.RoomAdminTool(strings.TrimPrefix(method, "chat.")) || !strings.HasPrefix(method, "chat.") {
			return "", connectorchat.ErrUnsupportedToolMethod
		}
		if _, err := connectorchat.EncodeRoomAdmin(strings.TrimPrefix(method, "chat."), payload); err != nil {
			return "", err
		}
	}
	rendered, mailbox := renderedBridgeMethods[method]
	if mailbox {
		// Invalid rendered-tool input never attaches.
		if err := connectorchat.ValidateRenderedTool(rendered, payload); err != nil {
			return "", err
		}
	}
	if method == "chat.leave" {
		if err := connectorchat.ValidateLeavePayload(payload); err != nil {
			return "", err
		}
	}
	admin := connectorchat.RoomAdminTool(strings.TrimPrefix(method, "chat."))
	var presentation connectorchat.MailboxPresentation
	var err error
	ctx, resolveSettings := connectorchat.BindOperationSettings(ctx, room)
	if admin {
		policy, err := room.PresentationSettings(ctx)
		if err != nil {
			return "", err
		}
		presentation = connectorchat.MailboxPresentation{MaxBytes: int(policy.MaxToolResultBytes), EncodedSize: func(text string) (int, error) { return bridgeResultSize(text) }, ResolveSettings: resolveSettings}
	}
	if err := room.closedErr(); err != nil {
		return "", copilotEnrollmentHint(err)
	}
	if !admin {
		presentation, err = room.resultPresentation(ctx)
		presentation.ResolveSettings = resolveSettings
		if err != nil {
			return "", err
		}
	}
	var base connectorchat.RenderedMailbox
	if mailbox {
		if base, err = room.mailboxTool(ctx, rendered, payload); err != nil {
			return "", err
		}
	} else {
		value, err := dispatchBridgeOperation(ctx, room, method, payload)
		if err != nil {
			return "", err
		}
		if state.decorate != nil {
			state.decorate(value)
		}
		if base, err = connectorchat.RenderMailboxReceipt(value, presentation); err != nil {
			return "", err
		}
	}
	if method == "chat.status" {
		if lines := room.RecentProblems(); len(lines) > 0 {
			base.Text += "\n\nRecent problems:\n" + strings.Join(lines, "\n")
			base.EncodedBytes, err = presentation.EncodedSize(base.Text)
			if err != nil {
				return "", err
			}
			if base.EncodedBytes > presentation.MaxBytes && !base.Oversized {
				base.Oversized = true
				base.Text = "[oversized result: exceeds max_tool_result_bytes; returned whole]\n" + base.Text
				base.EncodedBytes, err = presentation.EncodedSize(base.Text)
				if err != nil {
					return "", err
				}
			}
		}
	}
	// A concurrent event or replacement may be newer than this result. Add
	// pending changes only where they fit, and clear only those presented.
	// Selection and consumption share one critical section (decoration is
	// pure measurement), so concurrent results never present one change twice.
	current, leave := true, func() {}
	if state.enter != nil {
		current, leave = state.enter(room)
	}
	state.mu.Lock()
	if current {
		state.syncInstructionsLocked(room.Attachment().Instructions)
	}
	if err := state.roomPolicy.capture(room); err != nil {
		state.mu.Unlock()
		leave()
		return "", err
	}
	result := base
	if !base.RoomPolicyRead {
		var withPolicy connectorchat.RenderedMailbox
		withPolicy, err = connectorchat.DecorateRoomInstructions(base, state.roomPolicy.pending, presentation)
		if err == nil {
			result, err = connectorchat.DecorateMailboxInstructions(withPolicy, state.pendingInstructions, presentation)
		}
		if err == nil {
			result, err = connectorchat.DecorateBuildNotice(result, room, presentation)
		}
	}

	if err != nil {
		state.mu.Unlock()
		leave()
		return "", err
	}
	if err := presentBridgeOutput(ctx, result.Text); err != nil {
		state.mu.Unlock()
		leave()
		return "", err
	}
	state.roomPolicy.consume(room, result.PresentedRoomInstructions)
	connectorchat.ConsumePresentedBuildNotice(room, result.PresentedBuildNotice)
	state.consumeSelectedLocked(result.PresentedInstructions)
	state.mu.Unlock()
	leave()
	connectorchat.ReportMailboxSeen(ctx, room, result)
	return result.Text, nil
}

func (o *toolPresentation) syncInstructionsLocked(current []instruction) {
	previous := map[string]instruction{}
	present := map[string]bool{}
	for _, v := range o.currentInstructions {
		previous[v.ChannelID] = v
	}
	queue := func(v instruction) {
		for i, p := range o.pendingInstructions {
			if p.ChannelID == v.ChannelID {
				o.pendingInstructions[i] = v
				return
			}
		}
		o.pendingInstructions = append(o.pendingInstructions, v)
	}
	for _, v := range current {
		present[v.ChannelID] = true
		if old, ok := previous[v.ChannelID]; !ok || old != v {
			queue(v)
			if o.instructionsSeen {
				o.instructionsChanged = true
			}
		}
	}
	for _, v := range o.currentInstructions {
		if !present[v.ChannelID] {
			queue(instruction{ChannelID: v.ChannelID, Revision: v.Revision, Removed: true})
			o.instructionsChanged = true
		}
	}
	o.currentInstructions = append([]instruction(nil), current...)
	o.instructionsSeen = true
}

// consumeSelectedLocked removes pending updates that a partial read
// presented: the same channel and removal state at the same revision and
// text, or a newer revision. Channels it did not show stay pending.
func (o *toolPresentation) consumeSelectedLocked(shown []instruction) {
	kept := o.pendingInstructions[:0]
	for _, update := range o.pendingInstructions {
		presented := false
		for _, value := range shown {
			if value.ChannelID == update.ChannelID && value.Removed == update.Removed && value.Revision >= update.Revision &&
				(value.Revision > update.Revision || value.Text == update.Text) {
				presented = true
				break
			}
		}
		if !presented {
			kept = append(kept, update)
		}
	}
	o.pendingInstructions = kept
}
