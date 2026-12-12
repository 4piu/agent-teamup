package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/configprovider"
	"github.com/4piu/agent-teamup/internal/httpapi"
	"github.com/4piu/agent-teamup/internal/plugins"
	tea "github.com/charmbracelet/bubbletea"
)

func TestMenuPluginSettingsKeepsEmptyStringsAndReadOnlyHelp(t *testing.T) {
	m := menuFixture(t)
	m.width, m.height = 60, 20
	m.tab = pluginsTab
	m.data.plugins = []plugins.PluginStatus{{PluginID: "example.client", ComponentKind: plugins.ComponentClient}}
	m.firstReads = tuiReadConfig
	menuEnter(t, m, "example.client")
	m.Update(tuiFirstRead{section: tuiReadConfig, snapshot: tuiSnapshot{
		config: httpapi.ConfigDocument{Revision: "revision"},
		pluginSettings: map[string]configprovider.PluginSettingsSection{
			"example.client": {
				Short: "example.client", File: "plugin.example.client.json",
				Entries: []configprovider.PluginSetting{
					{Key: "name", Title: "Name", Kind: "string", Value: json.RawMessage(`"Original"`), Default: json.RawMessage(`""`)},
					{Key: "mode", Title: "Mode", Kind: "other", Default: json.RawMessage(`{"kind":"auto"}`),
						Description: "This setting selects the mode that the client will use after it is restarted."},
				},
			},
		},
	}})
	m.selectRow("setting:mode")
	if row := menuRow(t, m, "setting:mode"); row.enter != nil || row.value != "Set in plugin.example.client.json" {
		t.Fatalf("read-only setting: %+v", row)
	}
	menuContains(t, m.View(), ".teamup/config/plugin.example.client.json", "config set.")
	if view := m.View(); strings.Contains(view, "Default:") || strings.Contains(view, "auto") {
		t.Fatalf("read-only setting shows a default: %s", view)
	}
	m.selectRow("setting:name")
	menuContains(t, m.View(), "Default: empty.")
	menuEnter(t, m, "setting:name")
	m.input.SetValue("")
	menuSpecial(m, tea.KeyEnter)
	if m.cancel == nil {
		t.Fatal("no save started")
	}
	t.Cleanup(m.cancel)
	if !slices.Equal(m.command.args, []string{"config", "set", "example.client.name", `""`}) ||
		m.command.result != "Saved. Applies at next start." {
		t.Fatalf("save: %+v", m.command)
	}
}

func TestMenuPluginNumberKeepsFractionalUnits(t *testing.T) {
	if got := tuiPluginValue(json.RawMessage("1.5"), "bytes"); got != "1.5 bytes" {
		t.Fatalf("display = %q", got)
	}
	if value, err := tuiParsePluginNumber("1.5 KB", "number", "bytes", 1); err != nil || value != "1536" {
		t.Fatalf("value = %q, error = %v", value, err)
	}
}
