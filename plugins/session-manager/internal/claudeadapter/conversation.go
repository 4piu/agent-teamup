package claudeadapter

import (
	"context"
	"errors"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claude"
)

func (a *Adapter) conversationRunning(s adapter.Subject) bool {
	if a.native == nil || a.subject != s {
		return false
	}
	select {
	case <-a.native.Done():
		return false
	default:
		return true
	}
}

func (a *Adapter) Commands(ctx context.Context, s adapter.Subject) ([]adapter.AppCommand, error) {
	if !a.conversationRunning(s) {
		return nil, adapter.ConversationRefusal(errors.New("Claude Code is not running."))
	}
	commands, err := a.native.Commands(ctx)
	return commands, conversationError(err)
}

func (a *Adapter) Send(ctx context.Context, s adapter.Subject, text string) (adapter.SendResult, error) {
	if !a.conversationRunning(s) {
		return adapter.SendResult{}, adapter.ConversationRefusal(errors.New("Claude Code is not running."))
	}
	result, err := adapter.SendText(ctx, a, text)
	if err != nil {
		return result, conversationError(err)
	}
	return result, nil
}

func conversationError(err error) error {
	var native *claude.ControllerError
	if errors.As(err, &native) && native.Message != "" {
		return &adapter.UserActionError{Text: native.Message, Err: err}
	}
	return adapter.ConversationRefusal(err)
}
