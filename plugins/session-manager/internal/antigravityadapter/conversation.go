package antigravityadapter

import (
	"context"
	"errors"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/acp"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/google/uuid"
)

func (a *Adapter) Commands(_ context.Context, s adapter.Subject) ([]adapter.AppCommand, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.runningLocked() || a.subject != s {
		return nil, adapter.ConversationRefusal(errors.New("Antigravity is not running."))
	}
	return a.native.Commands(s.Value), nil
}

func (a *Adapter) Send(ctx context.Context, s adapter.Subject, text string) (adapter.SendResult, error) {
	result, wait, err := a.BeginSend(ctx, s, text)
	if wait != nil && err == nil {
		return wait(ctx)
	}
	return result, err
}

func (a *Adapter) BeginSend(ctx context.Context, s adapter.Subject, text string) (adapter.SendResult, adapter.ConversationWait, error) {
	if a.subject != s {
		return adapter.SendResult{}, nil, adapter.ConversationRefusal(errors.New("Antigravity is not running."))
	}
	_, _, command := adapter.CommandLine(text)
	task, err := a.land(ctx, uuid.NewString(), text, command)
	if err != nil {
		return adapter.SendResult{}, nil, acp.ConversationError(err)
	}
	if command {
		return adapter.SendResult{}, task.LocalReply(), nil
	}
	return adapter.Sent(), nil, nil
}
