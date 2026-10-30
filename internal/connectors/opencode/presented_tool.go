package opencode

import (
	"context"
	"encoding/json"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/settings"
	"sync"
)

type toolPresentation struct {
	mu sync.Mutex
	instructionPresentation
	receipt func(map[string]any)
	byoc    bool
	active  persistentRoom
}

func runPresentedTool(ctx context.Context, room persistentRoom, projectRoot string, state *toolPresentation, tool string, payload json.RawMessage) (string, error) {
	if err := validateModelTool(tool, payload); err != nil {
		return "", err
	}
	policy, err := opencodeProjectSettings(ctx, projectRoot)
	if source, ok := room.(interface {
		PresentationSettings(context.Context) (settings.Settings, error)
	}); ok {
		policy, err = source.PresentationSettings(ctx)
	}
	if err != nil {
		return "", err
	}
	base, presentation, err := executeModelToolWithPolicy(ctx, room, tool, payload, state.receipt, policy)
	if err != nil {
		return "", err
	}
	// A concurrent event or replacement may be newer than this result. Add
	// pending changes only where they fit, and clear only those presented.
	// Selection and consumption share one critical section (decoration is
	// pure measurement), so concurrent results never present one change twice.
	state.mu.Lock()
	if !state.byoc || state.active == room {
		state.instructionPresentation.capture(room)
	}
	if err := state.instructionPresentation.roomPolicy.capture(room); err != nil {
		state.mu.Unlock()
		return "", err
	}
	result := base
	if !base.RoomPolicyRead {
		var withPolicy connectorchat.RenderedMailbox
		withPolicy, err = connectorchat.DecorateRoomInstructions(base, state.instructionPresentation.roomPolicy.pending, presentation)
		if err == nil {
			result, err = connectorchat.DecorateMailboxInstructions(withPolicy, state.instructionPresentation.pendingList(), presentation)
		}
		if err == nil {
			result, err = connectorchat.DecorateBuildNotice(result, room, presentation)
		}
	}

	if err != nil {
		state.mu.Unlock()
		return "", err
	}
	if err := presentBridgeOutput(ctx, result.Text); err != nil {
		state.mu.Unlock()
		return "", err
	}
	state.instructionPresentation.roomPolicy.consume(room, result.PresentedRoomInstructions)
	connectorchat.ConsumePresentedBuildNotice(room, result.PresentedBuildNotice)
	state.instructionPresentation.consumePresented(result.PresentedInstructions)
	state.mu.Unlock()
	connectorchat.ReportMailboxSeen(ctx, room, result)
	return result.Text, nil
}

func (p *toolPresentation) capture(room persistentRoom) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.instructionPresentation.capture(room)
}
func (p *toolPresentation) takeChanged() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.instructionPresentation.takeChanged()
}
