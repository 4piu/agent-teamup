package main

import (
	"encoding/json"
	"errors"
	"math"
	"math/big"
	"strconv"
	"strings"

	"github.com/4piu/agent-teamup/internal/configprovider"
	tea "github.com/charmbracelet/bubbletea"
)

func (m *tuiModel) pluginSettingRows(id string) []tuiRow {
	if m.firstReads&tuiReadConfig != 0 {
		return []tuiRow{tuiPendingRow("settings-pending", "")}
	}
	if m.data.configErr != nil {
		return tuiReadFailure("settings", m.data.configErr)
	}
	section := m.data.pluginSettings[id]
	var rows []tuiRow
	for _, setting := range section.Entries {
		if setting.Title == "" {
			continue
		}
		row := tuiRow{
			id: "setting:" + setting.Key, name: setting.Title, meaning: setting.Description,
			value: tuiPluginValue(setting.Value, setting.Unit),
		}
		if setting.Kind != "other" {
			row.defaultValue = tuiPluginValue(setting.Default, setting.Unit)
			if setting.Kind == "string" && string(setting.Default) == `""` {
				row.defaultValue = "empty"
			}
		}
		if setting.Minimum != nil && setting.Maximum != nil {
			row.allowed = tuiPluginValue(setting.Minimum, setting.Unit) + " to " + tuiPluginValue(setting.Maximum, setting.Unit)
		}
		switch {
		case setting.Kind == "other":
			row.value = "Set in " + section.File
			row.disabled = "Change it in .teamup/config/" + section.File + ", or with teamup config set."
		case m.settingsEdited():
			row.disabled = "Apply the edited files first."
		default:
			key := section.Short + "." + setting.Key
			row.enter = func() tea.Cmd { return m.editPluginSetting(key, setting) }
		}
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		return []tuiRow{{id: "no-settings", value: "No settings."}}
	}
	return rows
}

func tuiPluginValue(raw json.RawMessage, unit string) string {
	var text string
	switch {
	case len(raw) == 0:
		return ""
	case raw[0] == '"' && json.Unmarshal(raw, &text) == nil:
		if text != "" {
			return text
		}
	case string(raw) == "true":
		return "On"
	case string(raw) == "false":
		return "Off"
	}
	if n, ok := tuiPluginInteger(raw); ok {
		return tuiFormatNumber(n, unit, nil)
	}
	if units := tuiUnits(unit); len(units) != 0 && strings.ContainsRune("-0123456789", rune(raw[0])) {
		return string(raw) + " " + units[0].name + "s"
	}
	return string(raw)
}

// JSON Schema accepts decimal and exponent spellings of whole numbers.
func tuiPluginInteger(raw json.RawMessage) (int64, bool) {
	if n, err := json.Number(raw).Int64(); err == nil {
		return n, true
	}
	value, ok := new(big.Rat).SetString(string(raw))
	if !ok || !value.IsInt() || !value.Num().IsInt64() {
		return 0, false
	}
	return value.Num().Int64(), true
}

func (m *tuiModel) editPluginSetting(key string, setting configprovider.PluginSetting) tea.Cmd {
	revision := m.data.config.Revision
	save := func(value string) tea.Cmd {
		return m.saveSetting(key, setting.Title, value, revision, true)
	}
	switch setting.Kind {
	case "boolean":
		return m.pick(setting.Title, string(setting.Value), []tuiChoice{
			{label: "On", value: "true"}, {label: "Off", value: "false"},
		}, save)
	case "string":
		var text string
		_ = json.Unmarshal(setting.Value, &text)
		return m.edit(setting.Title, text, func(text string) tea.Cmd {
			value, _ := json.Marshal(text)
			return save(string(value))
		})
	default:
		factor := int64(1)
		if current, ok := tuiPluginInteger(setting.Value); ok {
			factor = tuiDisplayUnit(current, setting.Unit).factor
		}
		return m.edit(setting.Title, tuiPluginValue(setting.Value, setting.Unit), func(text string) tea.Cmd {
			value, err := tuiParsePluginNumber(text, setting.Kind, setting.Unit, factor)
			if err != nil {
				m.result = "Couldn't save " + setting.Title + ": " + err.Error()
				return nil
			}
			return save(value)
		})
	}
}

func tuiParsePluginNumber(text, kind, unit string, factor int64) (string, error) {
	number, err := tuiParseNumber(text, unit, factor)
	if err == nil {
		return strconv.FormatInt(number, 10), nil
	}
	if kind == "integer" || unit == "port" {
		return "", err
	}
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return "", err
	}
	var value json.Number
	if json.Unmarshal([]byte(fields[0]), &value) != nil || value == "" || fields[0][0] == '"' {
		return "", errors.New("Enter a number.")
	}
	factor, err = tuiNumberFactor(fields[1:], unit, factor)
	if err != nil {
		return "", err
	}
	if factor == 1 {
		return value.String(), nil
	}
	parsed, err := value.Float64()
	scaled := parsed * float64(factor)
	if err != nil || math.IsInf(scaled, 0) {
		return "", errors.New("Enter a smaller number.")
	}
	return strconv.FormatFloat(scaled, 'g', -1, 64), nil
}
