package opencodeadapter

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/opencode"
)

func (a *Adapter) Commands(ctx context.Context, s adapter.Subject) ([]adapter.AppCommand, error) {
	if !a.running() || a.subject != s {
		return nil, adapter.ConversationRefusal(errors.New("OpenCode is not running."))
	}
	list, err := a.native.Commands(ctx)
	if err != nil {
		return nil, adapter.ConversationRefusal(err)
	}
	commands := make([]adapter.AppCommand, 0, len(list))
	for _, command := range list {
		commands = append(commands, adapter.AppCommand{Name: command.Name, Description: command.Description})
	}
	return commands, nil
}

func (a *Adapter) Send(ctx context.Context, s adapter.Subject, text string) (adapter.SendResult, error) {
	if !a.running() || a.subject != s {
		return adapter.SendResult{}, adapter.ConversationRefusal(errors.New("OpenCode is not running."))
	}
	name, args, command := adapter.CommandLine(text)
	if !command {
		return adapter.SendText(ctx, a, text)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.busy {
		return adapter.SendResult{}, adapter.ConversationRefusal(errors.New("OpenCode is busy."))
	}
	list, err := a.native.Commands(ctx)
	if err != nil {
		return adapter.SendResult{}, adapter.ConversationRefusal(err)
	}
	if !slices.ContainsFunc(list, func(c opencode.AppCommand) bool { return strings.TrimPrefix(c.Name, "/") == name }) {
		return adapter.SendResult{}, adapter.ConversationRefusal(fmt.Errorf("OpenCode doesn't run /%s from here.", name))
	}
	if err := a.native.SendCommand(ctx, s.Value, name, args); err != nil {
		return adapter.SendResult{}, adapter.ConversationRefusal(err)
	}
	// The command is queued before the observer receives its start frame.
	a.busy = true
	return adapter.Sent(), nil
}
