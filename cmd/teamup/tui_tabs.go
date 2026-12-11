package main

import "github.com/4piu/agent-teamup/internal/httpapi"

type tuiCreation struct{}

func (m *tuiModel) backCreation()         {}
func (m *tuiModel) pageTitle() string     { return "" }
func (m *tuiModel) agentSummary() string  { return "0 online · 0 need you" }
func (m *tuiModel) agentRows() []tuiRow   { return nil }
func (m *tuiModel) settingRows() []tuiRow { return nil }
func (m *tuiModel) settingRow(entry httpapi.ConfigEntry) tuiRow {
	return tuiRow{id: entry.Key, name: entry.Label, meaning: entry.Meaning}
}
func (m *tuiModel) pluginRows() []tuiRow { return nil }
func (m *tuiModel) helpRows() []tuiRow   { return nil }
