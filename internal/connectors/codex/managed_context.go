package codex

import (
	"context"
	"errors"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

func (client *ManagedDriverClient) ManagedBootstrapContext(ctx context.Context) (connectorchat.ManagedContext, error) {
	response, err := client.Execute(ctx, "codex/managed-context", "", "")
	if err != nil {
		return connectorchat.ManagedContext{}, err
	}
	if response.ManagedContext == nil || response.ManagedContext.Owner.BindingID != client.bindingID {
		return connectorchat.ManagedContext{}, errors.New("managed Codex bootstrap belongs to another binding")
	}
	return *response.ManagedContext, nil
}
