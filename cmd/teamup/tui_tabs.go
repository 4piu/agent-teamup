package main

import "github.com/4piu/agent-teamup/internal/httpapi"

func (m *tuiModel) settingRows() []tuiRow { return nil }
func (m *tuiModel) settingRow(entry httpapi.ConfigEntry) tuiRow {
	return tuiRow{id: entry.Key, name: entry.Label, meaning: entry.Meaning}
}
func (m *tuiModel) pluginRows() []tuiRow { return nil }
func (m *tuiModel) helpRows() []tuiRow   { return nil }
