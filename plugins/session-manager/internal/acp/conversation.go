package acp

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
)

// Commands returns the latest catalog reported for the exact session.
func (c *Controller) Commands(sessionID string) []adapter.AppCommand {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.commands[sessionID])
}

type conversationUpdate struct {
	SessionID string `json:"sessionId"`
	Update    struct {
		Kind     string `json:"sessionUpdate"`
		Content  struct{ Type, Text string }
		Commands []struct {
			Name, Description string
			Input             struct{ Hint string }
		} `json:"availableCommands"`
	}
}

func (c *Controller) captureConversationUpdateLocked(frame conversationUpdate, task *PromptTask) {
	switch frame.Update.Kind {
	case "available_commands_update":
		if !ValidSessionID(frame.SessionID) {
			return
		}
		list := make([]adapter.AppCommand, 0, len(frame.Update.Commands))
		for _, command := range frame.Update.Commands {
			list = append(list, adapter.AppCommand{Name: command.Name, Description: command.Description, Hint: command.Input.Hint})
		}
		if c.commands == nil {
			c.commands = make(map[string][]adapter.AppCommand)
		}
		c.commands[frame.SessionID] = adapter.BoundAppCommands(list)
	case "agent_message_chunk":
		if task == nil || !task.submitted || task.finished || !task.captureReply || task.replyTruncated || frame.Update.Content.Type != "text" {
			return
		}
		text := frame.Update.Content.Text
		if len(task.reply)+len(text) > 65536 {
			task.reply = adapter.CutReply(task.reply + text)
			task.replyTruncated = true
		} else {
			task.reply += text
		}
	}
}

const localReplyWait = 5 * time.Second

// LocalReply waits for one prompt's terminal answer without cancelling that
// prompt. A long-running command continues as a normal conversation turn.
// A direct reply waits for the adapter to finish handling the completed turn
// and reopen admission. The native answer still has its own five-second bound.
func (task *PromptTask) LocalReply(ready <-chan struct{}) adapter.ConversationWait {
	deadline := time.Now().Add(localReplyWait)
	return func(ctx context.Context) (adapter.SendResult, error) {
		nativeCtx, cancel := context.WithDeadline(ctx, deadline)
		result, err := task.Wait(nativeCtx)
		cancel()
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return adapter.Sent(), nil
		}
		if err != nil {
			return adapter.SendResult{}, ConversationError(err)
		}
		task.controller.mu.Lock()
		text, receivedAt := task.reply, task.finishedAt
		task.controller.mu.Unlock()
		if receivedAt.After(deadline) || result.CancelRequested != "" {
			return adapter.Sent(), nil
		}
		if result.StopReason == "refusal" {
			if text == "" {
				text = "The app refused the command."
			}
			return adapter.SendResult{}, adapter.ConversationRefusal(errors.New(text))
		}
		if result.StopReason != "end_turn" {
			return adapter.Sent(), nil
		}
		select {
		case <-ready:
			return adapter.Done(text), nil
		case <-ctx.Done():
			return adapter.Sent(), nil
		}
	}
}

func ConversationError(err error) error {
	if native, ok := AsControllerError(err); ok && native.Message != "" {
		return &adapter.UserActionError{Text: native.Message, Err: err}
	}
	return adapter.ConversationRefusal(err)
}
