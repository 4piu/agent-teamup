package codexadapter

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
)

func (a *Adapter) Commands(_ context.Context, s adapter.Subject) ([]adapter.AppCommand, error) {
	if !a.running() || a.subject != s {
		return nil, adapter.ConversationRefusal(errors.New("Codex is not running."))
	}
	turn, local := true, false
	return []adapter.AppCommand{
		{Name: "status", Turn: &local},
		{Name: "model", Hint: "<model> [<effort>]", Turn: &local},
		{Name: "compact", Turn: &turn},
		{Name: "review", Turn: &turn},
		{Name: "daybreak", Hint: "on or off", Turn: &local},
	}, nil
}

func (a *Adapter) Send(ctx context.Context, s adapter.Subject, text string) (adapter.SendResult, error) {
	if !a.running() || a.subject != s {
		return adapter.SendResult{}, adapter.ConversationRefusal(errors.New("Codex is not running."))
	}
	name, args, command := adapter.CommandLine(text)
	if !command {
		return adapter.SendText(ctx, a, text)
	}
	result, err := a.sendCommand(ctx, s, name, args)
	return result, adapter.ConversationRefusal(nativeMessage(err))
}

func (a *Adapter) sendCommand(ctx context.Context, s adapter.Subject, name, args string) (adapter.SendResult, error) {
	switch name {
	case "status":
		thread, err := a.native.Read(ctx, s.Value, false)
		if err != nil {
			return adapter.SendResult{}, err
		}
		daybreak := "off"
		if thread.DaybreakEnabled != nil && *thread.DaybreakEnabled {
			daybreak = "on"
		}
		return adapter.Done(fmt.Sprintf("Model %s · effort %s · Daybreak %s · %s", value(thread.Model), value(thread.ReasoningEffort), daybreak, thread.Status.Type)), nil
	case "model":
		return a.changeConversationModel(ctx, s, args)
	case "daybreak":
		args = strings.TrimSpace(args)
		if args != "on" && args != "off" {
			return adapter.SendResult{}, errors.New("Use /daybreak on or /daybreak off.")
		}
		if err := a.native.SetDaybreak(ctx, s.Value, args == "on"); err != nil {
			return adapter.SendResult{}, err
		}
		return adapter.Done("Daybreak is " + args + "."), nil
	case "compact", "review":
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.activeTurn != "" {
			return adapter.SendResult{}, errors.New("Codex is busy.")
		}
		var err error
		if name == "compact" {
			err = a.Compact(ctx, s)
		} else {
			err = a.native.ReviewChanges(ctx, s.Value)
		}
		if err != nil {
			return adapter.SendResult{}, err
		}
		// These native operations start their own turn. Its ID arrives
		// with turn/started, which replaces this reservation.
		a.activeTurn = name
		return adapter.Sent(), nil
	default:
		return adapter.SendResult{}, fmt.Errorf("Codex doesn't run /%s from here.", name)
	}
}

func (a *Adapter) changeConversationModel(ctx context.Context, s adapter.Subject, args string) (adapter.SendResult, error) {
	fields := strings.Fields(args)
	if len(fields) < 1 || len(fields) > 2 {
		return adapter.SendResult{}, errors.New("Use /model <model> [<effort>].")
	}
	models, err := a.native.ListModels(ctx)
	if err != nil {
		return adapter.SendResult{}, err
	}
	index := slices.IndexFunc(models, func(model codex.ModelOption) bool { return model.Model == fields[0] && !model.Hidden })
	if index < 0 {
		return adapter.SendResult{}, fmt.Errorf("Codex doesn't offer the model %s. Choose one of the models it lists.", fields[0])
	}
	model := models[index]
	effort := model.DefaultReasoningEffort
	if len(fields) == 2 {
		effort = fields[1]
	}
	if err := a.SetModel(ctx, s, model.Model, &effort); err != nil {
		return adapter.SendResult{}, err
	}
	return adapter.Done("Model set to " + model.Model + "."), nil
}
