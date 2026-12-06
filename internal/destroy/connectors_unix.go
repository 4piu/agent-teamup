//go:build !windows

package destroy

import (
	"fmt"
	"sort"

	"github.com/4piu/agent-teamup/internal/connectors/amp"
	"github.com/4piu/agent-teamup/internal/connectors/antigravity"
	"github.com/4piu/agent-teamup/internal/connectors/claude"
	"github.com/4piu/agent-teamup/internal/connectors/codex"
	"github.com/4piu/agent-teamup/internal/connectors/copilot"
	opencode "github.com/4piu/agent-teamup/opencodebootstrap"
)

func (plan *Plan) planConnectors() error {
	var err error
	if plan.connector.amp, err = amp.PlanUnbootstrap(plan.Root); err != nil {
		return fmt.Errorf("destroy: Amp ownership: %w", err)
	}
	if plan.connector.antigravity, err = antigravity.PlanProjectUninstall(plan.Root); err != nil {
		return fmt.Errorf("destroy: Antigravity ownership: %w", err)
	}
	if plan.connector.claude, err = claude.PlanUnbootstrap(plan.Root); err != nil {
		return fmt.Errorf("destroy: Claude ownership: %w", err)
	}
	if plan.connector.codex, err = codex.PlanUnbootstrap(plan.Root); err != nil {
		return fmt.Errorf("destroy: Codex ownership: %w", err)
	}
	if plan.connector.copilot, err = copilot.PlanUnbootstrap(plan.Root); err != nil {
		return fmt.Errorf("destroy: Copilot ownership: %w", err)
	}
	if plan.connector.opencode, err = opencode.PlanUnbootstrap(plan.Root); err != nil {
		return fmt.Errorf("destroy: OpenCode ownership: %w", err)
	}
	add := func(path string, before, after []byte, remove bool) {
		if target, ok := changedTarget(path, before, after, remove); ok {
			plan.Targets = append(plan.Targets, target)
		}
	}
	for _, c := range plan.connector.amp.Changes {
		add(c.Path, c.Before, c.After, c.Remove)
	}
	for _, c := range plan.connector.antigravity.Changes {
		add(c.Path, c.Before, c.After, c.Delete)
	}
	for _, c := range plan.connector.claude.Changes {
		add(c.Path, c.Before, c.After, false)
	}
	for _, c := range plan.connector.codex.Changes {
		add(c.Path, c.Before, c.After, false)
	}
	for _, c := range plan.connector.copilot.Changes {
		add(c.Path, c.Before, c.After, c.Remove)
	}
	for _, c := range plan.connector.opencode.Changes {
		add(c.Path, c.Before, c.After, c.Remove)
	}
	sort.Slice(plan.Targets, func(i, j int) bool { return plan.Targets[i].Path < plan.Targets[j].Path })
	return nil
}

func (plan Plan) applyConnectors() error {
	if c := plan.connector.amp.Changes[0]; c.Existed && c.Remove {
		if err := amp.ApplyBootstrap(plan.Root, plan.connector.amp); err != nil {
			return err
		}
	}
	if err := antigravity.ApplySetup(plan.connector.antigravity); err != nil {
		return err
	}
	if err := claude.ApplyBootstrap(plan.connector.claude); err != nil {
		return err
	}
	if err := codex.ApplyBootstrap(plan.connector.codex); err != nil {
		return err
	}
	if c := plan.connector.copilot.Changes[0]; c.Existed && c.Remove {
		if err := copilot.ApplyBootstrap(plan.Root, plan.connector.copilot); err != nil {
			return err
		}
	}
	if c := plan.connector.opencode.Changes[0]; c.Existed && c.Remove {
		return opencode.ApplyBootstrap(plan.Root, plan.connector.opencode)
	}
	return nil
}
