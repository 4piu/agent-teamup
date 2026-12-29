package claude

import (
	"context"
	"encoding/json"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
)

func (c *Controller) Commands(ctx context.Context) ([]adapter.AppCommand, error) {
	c.mu.Lock()
	cached := c.commands
	c.mu.Unlock()
	if cached != nil {
		return cached, nil
	}
	outcome, _, err := c.request(ctx, "initialize", map[string]any{"subtype": "initialize"})
	if err != nil {
		return nil, err
	}
	if outcome.subtype != "success" {
		return nil, &ControllerError{Kind: ErrorProtocol, Operation: "initialize", Message: outcome.message}
	}
	var catalog struct {
		Commands []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
			Hint        string `json:"argumentHint"`
		} `json:"commands"`
	}
	if err := json.Unmarshal(outcome.payload, &catalog); err != nil {
		return nil, &ControllerError{Kind: ErrorProtocol, Operation: "initialize", Message: "the command list is malformed", Cause: err}
	}
	commands := make([]adapter.AppCommand, 0, len(catalog.Commands))
	for _, command := range catalog.Commands {
		commands = append(commands, adapter.AppCommand{Name: command.Name, Description: command.Description, Hint: command.Hint})
	}
	commands = adapter.BoundAppCommands(commands)
	c.mu.Lock()
	c.commands = commands
	c.mu.Unlock()
	return commands, nil
}
