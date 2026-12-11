package main

import (
	"slices"
	"testing"

	"github.com/4piu/agent-teamup/internal/plugins"
	tea "github.com/charmbracelet/bubbletea"
)

func TestMenuAgentManagerDisableRequiresConfirmation(t *testing.T) {
	m := menuFixture(t)
	m.tab = pluginsTab
	m.data.plugins = []plugins.PluginStatus{{PluginID: plugins.SessionManagerPluginID, Enabled: true}}
	menuEnter(t, m, plugins.SessionManagerPluginID)
	if m.cancel != nil {
		t.Fatal("disable ran before confirmation")
	}
	menuContains(t, m.View(), "Turn off the Agent manager?", "Its agents stop until you turn it", "on again.")
	menuSpecial(m, tea.KeyRight)
	menuSpecial(m, tea.KeyEnter)
	if !slices.Equal(m.command.args, []string{"plugin", "disable", plugins.SessionManagerPluginID, "--yes"}) || m.command.result != "Agent manager turned off." {
		t.Fatalf("disable command: %#v", m.command)
	}
	m.cancel()
}
