package connectorchat

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

// UsageEntry is one window of the member's app at or above the room's
// warning percent, as the member summary lists it (room.md §13).
type UsageEntry struct {
	App           string  `json:"app"`
	BucketID      string  `json:"bucket_id"`
	BucketLabel   *string `json:"bucket_label"`
	Slot          string  `json:"slot"`
	Kind          string  `json:"kind"`
	WindowMinutes int     `json:"window_minutes"`
	UsedPercent   int     `json:"used_percent"`
	ResetsAt      *string `json:"resets_at"`
}

// maxUsageLines bounds the usage lines of one landing: a worker report holds
// at most 8 windows.
const maxUsageLines = 8

// maxUsageLineRunes bounds a stored usage line in characters, the unit the
// record schema's maxLength counts. The longest line is a display name of up
// to 256 characters as the app (a group exists only for Antigravity, whose app
// is "Antigravity", so the two never add), plus a window name, a percent and a
// reset time: well under 512.
const maxUsageLineRunes = 512

var usageModelsSuffix = regexp.MustCompile(`(?i)(?:^|\s+)models$`)

// usageModelGroup names the model group of an Antigravity bucket, shortened as
// the page does (page.md UW-6); empty for any other bucket.
func usageModelGroup(e UsageEntry) string {
	const prefix = "antigravity."
	if !strings.HasPrefix(e.BucketID, prefix) || len(e.BucketID) == len(prefix) {
		return ""
	}
	if e.BucketLabel != nil {
		label := usageModelsSuffix.ReplaceAllString(strings.TrimSpace(*e.BucketLabel), "")
		if label = strings.TrimSpace(strings.ReplaceAll(label, " and ", "/")); label != "" {
			return label
		}
	}
	return e.BucketID[len(prefix):]
}

func usageWindowName(e UsageEntry) string {
	switch {
	case e.Kind == "five_hour":
		return "5-hour"
	case e.Kind == "weekly":
		return "weekly"
	case e.WindowMinutes%1440 == 0:
		return fmt.Sprintf("%d-day", e.WindowMinutes/1440)
	case e.WindowMinutes%60 == 0:
		return fmt.Sprintf("%d-hour", e.WindowMinutes/60)
	}
	return fmt.Sprintf("%d-minute", e.WindowMinutes)
}

// UsageLine is the plain fact the landing prompt states for one window
// (connector.md §3.5): the app, the window, the percent and the reset.
func UsageLine(e UsageEntry) (string, error) {
	window := usageWindowName(e)
	if group := usageModelGroup(e); group != "" {
		window += " (" + singleLine(group) + ")"
	}
	line := fmt.Sprintf("Usage: %s %s limit %d%% used", singleLine(e.App), window, e.UsedPercent)
	if e.ResetsAt == nil {
		return line + ".", nil
	}
	at, err := time.Parse(time.RFC3339Nano, *e.ResetsAt)
	if err != nil {
		return "", fmt.Errorf("usage window reset time: %w", err)
	}
	return line + ", resets " + at.UTC().Format("2006-01-02 15:04") + " UTC.", nil
}

// usageLines renders the summary's entries in its order.
func usageLines(entries []UsageEntry) ([]string, error) {
	if len(entries) > maxUsageLines {
		return nil, fmt.Errorf("member summary lists %d usage windows, at most %d", len(entries), maxUsageLines)
	}
	var lines []string
	for _, entry := range entries {
		line, err := UsageLine(entry)
		if err != nil {
			return nil, err
		}
		lines = append(lines, line)
	}
	return lines, nil
}
