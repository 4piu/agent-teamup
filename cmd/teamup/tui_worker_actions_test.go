package main

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/4piu/agent-teamup/internal/chat"
	tea "github.com/charmbracelet/bubbletea"
)

func menuString(s string) *string { return &s }

func menuAgentFixture(m *tuiModel) {
	m.data.agents = []tuiAgent{{ID: "member", Name: "Helper", ControlMode: "managed", Presence: "online",
		Worker: &chat.Worker{HostID: "host", Adapter: "codex-app-server", State: "running", Model: menuString("one"), Effort: menuString("low")}}}
	m.data.hosts = []tuiHost{{ID: "host", Report: &chat.CapabilityReport{Adapters: []chat.AdapterCapabilities{
		{Adapter: "codex-app-server", Available: true, DefaultModel: menuString("two"), Models: []chat.WorkerModelChoice{
			{Model: "one", Efforts: []string{"low", "high"}}, {Model: "two"},
		}},
	}}}}
	m.data.config.Templates = json.RawMessage(`{"codex":{"adapter":"codex-app-server"},"codex-ro":{"adapter":"codex-app-server"}}`)
}

func TestMenuManagedAndOwnAgentControls(t *testing.T) {
	m := menuFixture(t)
	menuAgentFixture(m)
	m.tab = agentsTab
	menuEnter(t, m, "member")
	menuContains(t, m.View(), "Helper", "Model", "Reasoning effort", "[Stop]", "Stop current task", "Remove from room")
	m.data.hosts = nil
	offline := menuRow(t, m, "model")
	if offline.disabled != "Its agent manager is offline." {
		t.Fatalf("model offline: %#v", offline)
	}
	if cmd := menuEnter(t, m, "model"); cmd != nil || m.cancel != nil {
		t.Fatal("disabled model was actionable")
	}
	m.data.agents[0].ControlMode = "byoc"
	m.data.agents[0].Worker = nil
	rows := m.rows()
	if len(rows) != 3 || rows[0].id != "state" || rows[1].id != "messages" || rows[2].id != "remove" {
		t.Fatalf("own-app rows: %#v", rows)
	}
}

func TestMenuCreateStartsWithTemplateAndDefaultModel(t *testing.T) {
	m := menuFixture(t)
	menuAgentFixture(m)
	m.data.agents[0].Name = "Codex agent 1"
	m.tab = agentsTab
	menuEnter(t, m, "add")
	menuContains(t, m.View(), "Add an agent", "Codex", "codex", "codex-ro", "Enter choose")
	menuSpecial(m, tea.KeyEnter)
	if m.dialog.options[0].value != "two" {
		t.Fatal("default model not first")
	}
	menuSpecial(m, tea.KeyEnter)
	if m.input.Value() != "Codex agent 2" {
		t.Fatalf("default name %q", m.input.Value())
	}
	menuKey(m, 'q')
	if m.dialog == nil {
		t.Fatal("q quit the name edit")
	}
	m.input.SetValue("Named Helper")
	menuSpecial(m, tea.KeyEnter)
	menuSpecial(m, tea.KeyEnter)
	if !slices.Equal(m.command.args, []string{"agent", "create", "--template", "codex", "--folder", m.cwd, "--model", "two", "--name", "Named Helper"}) {
		t.Fatalf("create command %q", m.command.args)
	}
	m.cancel()
}

func TestMenuCreateEscapeBacksUpOneStep(t *testing.T) {
	m := menuFixture(t)
	menuAgentFixture(m)
	m.tab = agentsTab
	menuEnter(t, m, "add")
	menuSpecial(m, tea.KeyEnter)
	menuSpecial(m, tea.KeyEnter)
	if m.dialog.kind != "edit" {
		t.Fatal("expected the name edit")
	}
	menuSpecial(m, tea.KeyEscape)
	if m.dialog != nil || m.creation.step != tuiCreateModel || m.agentRow != "model" {
		t.Fatal("Esc from Name did not return to Model")
	}
	menuSpecial(m, tea.KeyEnter)
	menuSpecial(m, tea.KeyEscape)
	if m.dialog != nil || m.creation.step != tuiCreateApp || m.agentRow != "app" {
		t.Fatal("Esc from Model did not return to App")
	}
	menuSpecial(m, tea.KeyEnter)
	menuSpecial(m, tea.KeyEscape)
	if m.dialog != nil || m.creation != nil || m.selected[agentsTab] != "add" {
		t.Fatal("Esc from App did not return to the Agents list")
	}
}

func TestMenuCreateSelectsAdvertisedReasoningEffort(t *testing.T) {
	for _, tc := range []struct {
		name, advertised, want string
	}{
		{"adapter default", "high", "high"},
		{"no adapter default", "", "low"},
		{"adapter default unavailable for model", "medium", "low"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := menuFixture(t)
			menuAgentFixture(m)
			m.tab = agentsTab
			adapter := &m.data.hosts[0].Report.Adapters[0]
			adapter.DefaultModel = menuString("one")
			if tc.advertised != "" {
				adapter.DefaultEffort = menuString(tc.advertised)
			}
			menuEnter(t, m, "add")
			menuSpecial(m, tea.KeyEnter)
			menuSpecial(m, tea.KeyEnter)
			if m.dialog == nil || m.dialog.title != "Reasoning effort" {
				t.Fatalf("missing reasoning effort picker: %#v", m.dialog)
			}
			if len(m.dialog.options) != 2 || m.dialog.options[m.dialog.index].value != tc.want {
				t.Fatalf("effort picker options %v, index %d, want %q selected", m.dialog.options, m.dialog.index, tc.want)
			}
			menuSpecial(m, tea.KeyEnter)
			menuSpecial(m, tea.KeyEscape)
			if m.dialog != nil || m.agentRow != "effort" {
				t.Fatal("Esc from Name did not return to Reasoning effort")
			}
			menuSpecial(m, tea.KeyEnter)
			menuSpecial(m, tea.KeyEnter)
			menuSpecial(m, tea.KeyEnter)
			menuSpecial(m, tea.KeyEnter)
			want := []string{"agent", "create", "--template", "codex", "--folder", m.cwd, "--model", "one", "--effort", tc.want, "--name", "Codex agent 1"}
			if !slices.Equal(m.command.args, want) {
				t.Fatalf("create command %q, want %q", m.command.args, want)
			}
			m.cancel()
		})
	}
}

func TestMenuCreateAppPickerUsesAvailableAdaptersInTemplateOrder(t *testing.T) {
	m := menuFixture(t)
	menuAgentFixture(m)
	m.tab = agentsTab
	m.data.config.Templates = json.RawMessage(`{"claude":{"adapter":"claude-stream-json"},"codex":{"adapter":"codex-app-server"},"copilot":{"adapter":"copilot-acp"},"codex-ro":{"adapter":"codex-app-server"}}`)
	report := m.data.hosts[0].Report
	report.Adapters = append(report.Adapters,
		chat.AdapterCapabilities{Adapter: "claude-stream-json", Available: true},
		chat.AdapterCapabilities{Adapter: "copilot-acp", UnavailableReason: "Copilot was not found."},
	)
	menuEnter(t, m, "add")
	want := []tuiChoice{
		{label: "Claude Code", value: "claude"},
		{label: "Codex", value: "codex", hint: "codex"},
		{label: "Codex", value: "codex-ro", hint: "codex-ro"},
	}
	if m.dialog == nil || !slices.Equal(m.dialog.options, want) {
		t.Fatalf("App picker = %+v, want %+v", m.dialog, want)
	}
	snapshot := m.data
	report.Adapters[0].Available = false
	report.Adapters[0].UnavailableReason = "Codex was not found."
	report.Adapters[1].Available = false
	report.Adapters[1].UnavailableReason = "Claude Code was not found."
	_, _ = m.Update(snapshot)
	if m.dialog == nil || len(m.dialog.options) != 0 {
		t.Fatalf("App picker still has choices after refresh: %+v", m.dialog)
	}
	menuContains(t, m.View(),
		"No app for agents is installed here. Install Codex, Claude Code, OpenCode,",
		"Copilot or Antigravity, then try again.",
		"Codex was not found. Claude Code was not found. Copilot was not found.")
	snapshot.hosts[0].Report.Adapters[2].Available = true
	_, _ = m.Update(snapshot)
	if m.dialog == nil || !slices.Equal(m.dialog.options, []tuiChoice{{label: "Copilot", value: "copilot"}}) {
		t.Fatalf("App picker did not show the newly available app: %+v", m.dialog)
	}
}

func TestEmptyAppPickerScrollsToReasonsAtMinimumSize(t *testing.T) {
	m := menuFixture(t)
	menuAgentFixture(m)
	m.width, m.height, m.tab = 40, 10, agentsTab
	m.data.config.Templates = json.RawMessage(`{"codex":{"adapter":"codex-app-server"}}`)
	report := m.data.hosts[0].Report
	report.Adapters[0].Available = false
	report.Adapters[0].UnavailableReason = "Codex was not found."
	menuEnter(t, m, "add")
	menuContains(t, m.View(), "No app for agents is installed here.", "↑↓ scroll")
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
	menuContains(t, m.View(), "Codex was not found.")
	_, _ = m.Update(m.data)
	menuContains(t, m.View(), "Codex was not found.")
	_, _ = m.Update(tea.KeyMsg{Type: tea.KeyUp})
	menuContains(t, m.View(), "No app for agents is installed here.")
}
