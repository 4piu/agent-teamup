package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/4piu/agent-teamup/internal/cli"
	"github.com/4piu/agent-teamup/internal/configprovider"
	"github.com/4piu/agent-teamup/internal/httpapi"
	tea "github.com/charmbracelet/bubbletea"
)

var tuiGroups = [...]struct{ key, label string }{
	{"room", "Room"},
	{"messages", "Messages"},
	{"delivery", "Delivery"},
	{"attachments", "Attachments"},
	{"usage", "Usage"},
	{"logs_and_backups", "Logs and backups"},
	{"advanced", "Advanced"},
}

var tuiResumeChoices = []tuiChoice{
	{label: "Carry on with its work", value: "always"},
	{label: "Only if messages are waiting", value: "mail"},
	{label: "Wait until I start it", value: "never"},
}

type tuiUnit struct {
	name   string
	factor int64
}

var tuiDurations = []tuiUnit{{"millisecond", 1}, {"second", 1000}, {"minute", 60000}, {"hour", 3600000}, {"day", 86400000}}
var tuiSizes = []tuiUnit{{"byte", 1}, {"KB", 1 << 10}, {"MB", 1 << 20}, {"GB", 1 << 30}}

func tuiUnits(unit string) []tuiUnit {
	switch unit {
	case "duration_ms":
		return tuiDurations
	case "bytes":
		return tuiSizes
	default:
		return nil
	}
}

func tuiDisplayUnit(value int64, unit string) tuiUnit {
	units := tuiUnits(unit)
	for i := len(units) - 1; i >= 0; i-- {
		if value != 0 && value%units[i].factor == 0 {
			return units[i]
		}
	}
	if len(units) > 0 {
		return units[0]
	}
	return tuiUnit{factor: 1}
}

func tuiFormatValue(value any, unit string, never *int64) string {
	switch value := value.(type) {
	case nil:
		return ""
	case bool:
		if value {
			return "On"
		}
		return "Off"
	case string:
		if unit == "choice" {
			for _, choice := range tuiResumeChoices {
				if choice.value == value {
					return choice.label
				}
			}
		}
		return value
	case int64:
		return tuiFormatNumber(value, unit, never)
	case json.Number:
		number, _ := value.Int64()
		return tuiFormatNumber(number, unit, never)
	case float64:
		return tuiFormatNumber(int64(value), unit, never)
	default:
		return fmt.Sprint(value)
	}
}

func tuiNumber(value any) (int64, bool) {
	switch value := value.(type) {
	case int64:
		return value, true
	case float64:
		return int64(value), true
	case json.Number:
		number, err := value.Int64()
		return number, err == nil
	default:
		return 0, false
	}
}

func tuiFormatNumber(value int64, unit string, never *int64) string {
	if never != nil && value == *never {
		return "Never"
	}
	switch unit {
	case "percent":
		return fmt.Sprintf("%d%%", value)
	case "per_second":
		return fmt.Sprintf("%d per second", value)
	case "duration_ms", "bytes":
		display := tuiDisplayUnit(value, unit)
		number := value / display.factor
		label := display.name
		if number != 1 && (unit == "duration_ms" || label == "byte") {
			label += "s"
		}
		return fmt.Sprintf("%d %s", number, label)
	default:
		return strconv.FormatInt(value, 10)
	}
}

func tuiParseNumber(text, unit string, factor int64) (int64, error) {
	text = strings.TrimSpace(text)
	if unit == "percent" {
		text = strings.TrimSpace(strings.TrimSuffix(text, "%"))
	}
	if unit == "per_second" {
		text = strings.TrimSpace(strings.TrimSuffix(strings.ToLower(text), "per second"))
	}
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return 0, errors.New("Enter a number.")
	}
	number, err := strconv.ParseInt(fields[0], 10, 64)
	if err != nil {
		return 0, errors.New("Enter a whole number.")
	}
	factor, err = tuiNumberFactor(fields[1:], unit, factor)
	if err != nil {
		return 0, err
	}
	if number > math.MaxInt64/factor || number < math.MinInt64/factor {
		return 0, errors.New("Enter a smaller number.")
	}
	return number * factor, nil
}

func tuiNumberFactor(suffix []string, unit string, assumed int64) (int64, error) {
	if len(suffix) == 0 {
		return assumed, nil
	}
	if len(suffix) == 1 {
		for _, choice := range tuiUnits(unit) {
			if strings.EqualFold(suffix[0], choice.name) || strings.EqualFold(suffix[0], choice.name+"s") {
				return choice.factor, nil
			}
		}
	}
	return 0, errors.New("Enter a supported unit.")
}

func (m *tuiModel) settingRows() []tuiRow {
	if m.firstReads&tuiReadConfig != 0 {
		return []tuiRow{tuiPendingRow("settings-pending", "")}
	}
	switches := make(map[string]bool)
	for _, entry := range m.data.config.Entries {
		if enabled, ok := m.settingValue(entry).(bool); ok {
			switches[entry.Key] = enabled
		}
	}
	var rows []tuiRow
	if m.settingsEdited() {
		rows = append(rows, tuiRow{
			id: "apply-edited-settings", name: "Edited by hand", value: "[Apply]",
			meaning: "The settings files were edited outside Teamup. Apply loads them into the room.",
			enter:   m.applyEditedSettings,
		})
		for index, problem := range m.settingsProblems {
			rows = append(rows, tuiRow{id: "config-problem-" + strconv.Itoa(index), value: problem})
		}
	}
	for _, group := range tuiGroups {
		marker := "▸ "
		if m.groups[group.label] {
			marker = "▾ "
		}
		rows = append(rows, tuiRow{id: group.key, name: marker + group.label, heading: true, colour: "1", enter: func() tea.Cmd {
			m.groups[group.label] = !m.groups[group.label]
			return nil
		}})
		if !m.groups[group.label] {
			continue
		}
		for _, entry := range m.data.config.Entries {
			if entry.Group != group.key || entry.Key == "format_version" || (entry.ShownWith != nil && !switches[*entry.ShownWith]) {
				continue
			}
			rows = append(rows, m.settingRow(entry))
		}
	}
	return rows
}

func (m *tuiModel) settingsEdited() bool {
	return m.data.config.FilesEdited != nil && *m.data.config.FilesEdited
}

func (m *tuiModel) settingValue(entry httpapi.ConfigEntry) any {
	if m.settingsEdited() {
		return entry.Running
	}
	return entry.Saved
}

func (m *tuiModel) applyEditedSettings() tea.Cmd {
	executable, dir := m.executable, m.cwd
	args := []string{"config", "reload"}
	return m.start(tuiCommand{
		verb: "Apply the edited settings", result: "Applied the edited settings.",
		args: args, refreshFailure: "Applied the edited settings. Couldn't read them again",
		finish: func() { m.settingsProblems = nil },
		run: func(ctx context.Context) tuiCommandResult {
			result := tuiRun(ctx, executable, dir, args)
			const roomStopped = "The room isn't running. Changes apply when it starts."
			if result.err == nil && strings.TrimSpace(result.output) == roomStopped {
				result.notice = roomStopped
			}
			// Configuration validation writes its refusal to stdout.
			if result.err != nil && strings.TrimSpace(result.stderr) == "" {
				if problems, ok := strings.CutPrefix(result.output, "Nothing applied.\n"); ok {
					for _, line := range strings.Split(problems, "\n") {
						if strings.TrimSpace(line) != "" {
							result.settingsProblems = append(result.settingsProblems, line)
						}
					}
					if len(result.settingsProblems) > 0 {
						result.reason = tuiReason(problems, result.err)
					}
				}
			}
			return result
		},
	})
}

func (m *tuiModel) settingRow(entry httpapi.ConfigEntry) tuiRow {
	row := tuiRow{id: entry.Key, name: entry.Label, meaning: entry.Meaning, nextStart: entry.StartOnly,
		value: tuiFormatValue(m.settingValue(entry), entry.Unit, entry.NeverValue), defaultValue: tuiFormatValue(entry.Default, entry.Unit, entry.NeverValue)}
	if entry.Minimum != nil && entry.Maximum != nil {
		unit := entry.Unit
		if len(tuiUnits(unit)) == 0 {
			unit = "count"
		}
		row.allowed = tuiFormatNumber(*entry.Minimum, unit, nil) + " to " + tuiFormatNumber(*entry.Maximum, unit, nil)
	}
	if m.settingsEdited() {
		row.disabled = "Apply the edited files first."
	} else {
		row.enter = func() tea.Cmd { return m.editSetting(entry) }
	}
	return row
}

func (m *tuiModel) editSetting(entry httpapi.ConfigEntry) tea.Cmd {
	revision := m.data.config.Revision
	save := func(value string) tea.Cmd {
		return m.saveSetting(entry.Key, entry.Label, value, revision, entry.StartOnly)
	}
	switch entry.Unit {
	case "boolean":
		value, _ := entry.Saved.(bool)
		return save(strconv.FormatBool(!value))
	case "choice":
		value, _ := entry.Saved.(string)
		return m.pick(entry.Label, value, tuiResumeChoices, save)
	case "text":
		value, _ := entry.Saved.(string)
		return m.edit(entry.Label, value, func(text string) tea.Cmd {
			encoded, _ := json.Marshal(text)
			// The CLI interprets JSON literals as typed values. Preserve the
			// exact text only when it would otherwise be parsed as JSON.
			if json.Valid([]byte(text)) {
				text = string(encoded)
			}
			return save(text)
		})
	}
	number, _ := tuiNumber(entry.Saved)
	editNumber := func(value int64) tea.Cmd {
		factor := tuiDisplayUnit(value, entry.Unit).factor
		return m.edit(entry.Label, tuiFormatNumber(value, entry.Unit, nil), func(text string) tea.Cmd {
			parsed, err := tuiParseNumber(text, entry.Unit, factor)
			if err != nil {
				m.result = "Couldn't save " + entry.Label + ": " + err.Error()
				return nil
			}
			return save(strconv.FormatInt(parsed, 10))
		})
	}
	if entry.NeverValue != nil {
		current := "wait"
		if number == *entry.NeverValue {
			current = "never"
		}
		return m.pick(entry.Label, current, []tuiChoice{{label: "After a wait", value: "wait"}, {label: "Never", value: "never"}}, func(choice string) tea.Cmd {
			if choice == "never" {
				return save(strconv.FormatInt(*entry.NeverValue, 10))
			}
			if current == "never" {
				number = 0
				if entry.Minimum != nil {
					number = *entry.Minimum
				}
				if value, ok := tuiNumber(entry.Default); ok && value != *entry.NeverValue {
					number = value
				}
			}
			return editNumber(number)
		})
	}
	return editNumber(number)
}

func (m *tuiModel) saveSetting(key, title, value, revision string, nextStart bool) tea.Cmd {
	result := "Saved."
	if nextStart {
		result = "Saved. Applies at next start."
	}
	return m.start(tuiCommand{
		verb: "Save " + title, result: result, args: []string{"config", "set", key, value},
		env: []string{cli.ConfigMenuRevision + "=" + revision}, refreshFailure: "Saved. Couldn't read the settings again",
		fail: func(reason string) string {
			if strings.Contains(reason, configprovider.ErrEdited.Error()) {
				return "The settings files were edited by hand. Apply them first."
			}
			if strings.Contains(reason, configprovider.ErrStale.Error()) {
				return "The settings were changed elsewhere. Showing the current values."
			}
			return "Couldn't save " + title + ": " + reason
		},
	})
}
