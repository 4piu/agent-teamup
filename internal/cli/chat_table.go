package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
	"unicode"

	"golang.org/x/text/width"
)

// Decision: use one headered, plain table for terminal and redirected output.
// Serves: readable roster comparisons without changing the JSON interface.
// Evidence: member key=value rows mix identity and observation metadata.
// Alternatives: terminal-only tables or a legacy flag duplicate presentation.
// Cost: full values can make wide tables; detailed evidence stays in --json.
func writeHumanTable(writer io.Writer, headers []string, rows [][]string) error {
	return writeHumanTableWithBlankColumn(writer, headers, rows, -1)
}

func writeHumanTableWithBlankColumn(writer io.Writer, headers []string, rows [][]string, blankColumn int) error {
	all := append([][]string{headers}, rows...)
	widths := make([]int, len(headers))
	for _, row := range all {
		for i := range row {
			if row[i] != "" || i != blankColumn {
				row[i] = tableCell(row[i])
			}
			if n := tableWidth(row[i]); n > widths[i] {
				widths[i] = n
			}
		}
	}
	for _, row := range all {
		var line strings.Builder
		for i, cell := range row {
			line.WriteString(cell)
			if i < len(headers)-1 {
				line.WriteString(strings.Repeat(" ", widths[i]-tableWidth(cell)+2))
			}
		}
		if _, err := io.WriteString(writer, line.String()+"\n"); err != nil {
			return err
		}
	}
	return nil
}

// Keep every value on one physical row, without interpreting terminal controls.
func tableCell(value any) string {
	if value == nil {
		return "-"
	}
	text := fmt.Sprint(value)
	if text == "" {
		return "-"
	}
	var cell strings.Builder
	for _, r := range text {
		if !unicode.IsPrint(r) {
			quoted := strconv.QuoteRune(r)
			cell.WriteString(quoted[1 : len(quoted)-1])
		} else {
			cell.WriteRune(r)
		}
	}
	return cell.String()
}

func tableWidth(cell string) int {
	n := 0
	for _, r := range cell {
		if unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) {
			continue
		}
		switch width.LookupRune(r).Kind() {
		case width.EastAsianWide, width.EastAsianFullwidth:
			n += 2
		default:
			n++
		}
	}
	return n
}

// Decision: omit IDs from the default member and channel tables.
// Serves: the owner's terminal-scanning use case. Evidence: the live roster
// wrapped at about 175 characters with its ID column. Alternatives: shortened
// IDs still consume space and cannot address commands. Cost: use --json for
// full identifiers, including when display names are ambiguous.
func writeHumanChannels(writer io.Writer, value any) error {
	items, _ := value.([]any)
	rows := make([][]string, 0, len(items))
	for _, item := range items {
		channel, _ := item.(map[string]any)
		rows = append(rows, []string{tableCell(channel["name"]), tableCell(channel["status"]), tableCell(channel["global"])})
	}
	return writeHumanTable(writer, []string{"NAME", "STATE", "GLOBAL"}, rows)
}

func writeHumanMembersAt(writer io.Writer, value any, now time.Time) error {
	items, _ := value.([]any)
	rows := make([][]string, 0, len(items))
	for _, item := range items {
		member, _ := item.(map[string]any)
		kind := tableCell(member["kind"])
		if kind == "agent" && member["control_mode"] != nil {
			kind += "/" + tableCell(member["control_mode"])
		}
		state := tableCell(member["membership"])
		if paused, _ := member["mail_paused"].(bool); paused {
			state += "+paused"
		}
		activityText := "-"
		if activity, ok := member["activity"].(map[string]any); ok && member["kind"] == "agent" {
			activityText = humanActivityStatus(activity)
			if historical, _ := activity["historical"].(bool); historical {
				activityText = "last " + activityText
			}
			if at, ok := tableTime(activity["observed_at"]); ok {
				activityText += "; seen " + relativeTime(at, now)
			}
		}
		compactionSuffix := ""
		model, context, limits, branch := "-", "-", "-", "-"
		subagents := "-"
		if runtime, ok := member["runtime"].(map[string]any); ok && member["kind"] == "agent" {
			model, context, limits, branch = runtimeCells(runtime, now)
			if item, ok := runtime["subagents"].(map[string]any); ok {
				subagents = runtimeHistory(tableCell(item["running"]), item)
			}
			if item, ok := runtime["compaction"].(map[string]any); ok {
				text := ""
				if progress, known := item["in_progress"].(bool); !known {
					text = "compaction state unknown"
				} else if progress {
					text = "compacting"
				}
				if text != "" {
					text = runtimeHistory(text, item)
					if at, ok := tableTime(item["observed_at"]); ok {
						text += "; seen " + relativeTime(at, now)
					}
					compactionSuffix = "; " + text
					activityText += compactionSuffix
				}
			}
		}
		if worker, ok := member["worker"].(map[string]any); ok {
			model = "-"
			if id, ok := worker["model"].(string); ok && id != "" {
				model = id
				if effort, ok := worker["effort"].(string); ok && effort != "" {
					model += "/" + effort
				}
			}
			_, context, _, _ = runtimeCells(map[string]any{"context": worker["context"]}, now)
			activityText = managedWorkerActivity(worker) + compactionSuffix
			windows, _ := worker["limits"].([]any)
			limits = RuntimeLimitsCell(windows, now)
		}
		lastOnline := "-"
		if at, ok := tableTime(member["last_online_at"]); ok {
			lastOnline = at.UTC().Format("2006-01-02 15:04Z")
		}
		rows = append(rows, []string{tableCell(member["display_name"]), kind, state,
			tableCell(member["presence"]), activityText, model, context, limits, branch, subagents, lastOnline})
	}
	return writeHumanTableWithBlankColumn(writer, []string{"NAME", "KIND", "STATE", "PRESENCE", "ACTIVITY", "MODEL", "CONTEXT", "LIMITS", "BRANCH", "SUBAGENTS", "LAST ONLINE"}, rows, 7)
}

func runtimeCells(runtime map[string]any, now time.Time) (model, context, limits, branch string) {
	model, context, limits, branch = "-", "-", "-", "-"
	if item, ok := runtime["model"].(map[string]any); ok {
		model = tableCell(item["id"])
		if item["effort"] != nil {
			model += "/" + tableCell(item["effort"])
		}
		model = runtimeHistory(model, item)
	}
	if item, ok := runtime["context"].(map[string]any); ok {
		used, usedOK := runtimeValue(item["used_tokens"])
		window, windowOK := runtimeValue(item["window_tokens"])
		if usedOK {
			context = compactTokens(used)
		}
		if usedOK && windowOK && window > 0 {
			context = fmt.Sprintf("%.0f%%", used/window*100)
		}
		context = runtimeHistory(context, item)
	}
	if windows, ok := runtime["limits"].([]any); ok && len(windows) > 0 {
		counts := map[string]int{}
		for _, raw := range windows {
			item, _ := raw.(map[string]any)
			counts[tableCell(item["kind"])]++
		}
		var cells []string
		for _, raw := range windows {
			item, _ := raw.(map[string]any)
			kind := tableCell(item["kind"])
			label := kind
			if kind == "five_hour" {
				label = "5h"
			}
			if counts[kind] > 1 {
				// JSON pairs avoid ambiguous bucket/slot separators in identifiers.
				identity, _ := json.Marshal([]any{item["bucket_id"], item["slot"]})
				label += " " + string(identity)
			}
			percent := tableCell(item["used_percent"])
			if used, ok := runtimeValue(item["used_percent"]); ok {
				percent = strings.TrimSuffix(strconv.FormatFloat(used, 'f', 1, 64), ".0")
			}
			text := label + " " + percent + "%"
			if at, ok := tableTime(item["resets_at"]); ok {
				if at.After(now) {
					text += " resets " + relativeTime(at, now)
				} else {
					text += " reset " + relativeTime(at, now)
				}
			}
			cells = append(cells, runtimeHistory(text, item))
		}
		limits = strings.Join(cells, "; ")
	}
	if item, ok := runtime["branch"].(map[string]any); ok {
		branch = runtimeHistory(tableCell(item["name"]), item)
	}
	return
}

// Decision: use k/M token counts when no context percentage is available.
// Serves: compact terminal scanning. Evidence: transcript context has no
// window, making the long unknown-window label a routine roster column.
// Alternative: exact counts in every row retain that width. Cost: rounded
// display above 999 tokens; exact counts stay in --json.
func compactTokens(tokens float64) string {
	divisor, suffix := float64(1), ""
	switch {
	case tokens >= 999950: // promote before rounding would display 1000k
		divisor, suffix = 1000000, "M"
	case tokens >= 1000:
		divisor, suffix = 1000, "k"
	default:
		return strconv.FormatFloat(tokens, 'f', 0, 64) + " tok"
	}
	return strings.TrimSuffix(strconv.FormatFloat(tokens/divisor, 'f', 1, 64), ".0") + suffix + " tok"
}

func runtimeHistory(text string, item map[string]any) string {
	if historical, _ := item["historical"].(bool); historical {
		return "last " + text
	}
	return text
}

func tableTime(value any) (time.Time, bool) {
	text, ok := value.(string)
	if !ok {
		return time.Time{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, text)
	return at, err == nil
}

func relativeTime(at, now time.Time) string {
	seconds := now.Unix() - at.Unix()
	future := at.After(now)
	if future {
		seconds = -seconds
	}
	value, suffix := seconds, "s"
	switch {
	case seconds >= 86400:
		value, suffix = seconds/86400, "d"
	case seconds >= 3600:
		value, suffix = seconds/3600, "h"
	case seconds >= 60:
		value, suffix = seconds/60, "m"
	}
	text := strconv.FormatInt(value, 10) + suffix
	if future {
		return "in " + text
	}
	return text + " ago"
}

func runtimeValue(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	}
	return 0, false
}

// RuntimeLimitsCell formats usage windows consistently in terminal views.
func RuntimeLimitsCell(windows []any, now time.Time) string {
	if len(windows) == 0 {
		return ""
	}
	_, _, cell, _ := runtimeCells(map[string]any{"limits": windows}, now)
	return cell
}

func managedWorkerActivity(worker map[string]any) string {
	state, _ := worker["state"].(string)
	switch state {
	case "needs_you":
		return "needs you"
	case "running":
		if worker["sub_state"] == "busy" {
			return "working"
		}
		return "idle"
	default:
		return tableCell(worker["state"])
	}
}
