package antigravityadapter

import (
	"context"
	"errors"
	"log"
	"math"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/usagepoll"
)

const (
	maximumBucketID    = 128
	maximumBucketLabel = 256
	usageSource        = "antigravity.usage"
)

var slugRun = regexp.MustCompile(`[^a-z0-9]+`)

// skipLog remembers the usage lines already logged, once per process, across
// the poller and failed-turn reads.
type skipLog struct {
	mu   sync.Mutex
	seen map[string]bool
}

func (s *skipLog) first(line string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seen == nil {
		s.seen = map[string]bool{}
	}
	if s.seen[line] {
		return false
	}
	s.seen[line] = true
	return true
}

// readUsage is AG-15's `agy -p /usage`: a model-free read bounded to
// usagepoll.Timeout. skipped records, per process, the lines already logged.
func (a *Adapter) readUsage(ctx context.Context, skipped *skipLog) ([]adapter.LimitWindow, error) {
	result, err := a.run(ctx, a.usageBound(), "-p", "/usage")
	if err != nil {
		return nil, err
	}
	if result.ExitCode != 0 {
		return nil, &CommandError{Command: "-p /usage", ExitCode: result.ExitCode, Stderr: result.Stderr}
	}
	windows := parseUsage(result.Stdout, time.Now().UTC(), func(line string) {
		if skipped.first(line) {
			log.Printf("Antigravity usage line skipped: %q", line)
		}
	})
	if len(windows) == 0 {
		return nil, errors.New("agy usage gave no window")
	}
	return windows, nil
}

// parseUsage reads each `<group>\t<window>\t<N>%\t<reset>` line into one window.
func parseUsage(stdout string, now time.Time, skip func(string)) []adapter.LimitWindow {
	var windows []adapter.LimitWindow
	seen := map[string]bool{}
	for _, line := range strings.Split(strings.TrimRight(stdout, "\r\n"), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if line == "" {
			continue
		}
		window, ok := parseUsageLine(line, now)
		key := window.BucketID + "\x00" + window.Slot
		if !ok || seen[key] {
			skip(line)
			continue
		}
		seen[key] = true
		windows = append(windows, window)
	}
	return windows
}

func parseUsageLine(line string, now time.Time) (adapter.LimitWindow, bool) {
	fields := strings.Split(line, "\t")
	if len(fields) != 4 {
		return adapter.LimitWindow{}, false
	}
	group, name, remaining, reset := fields[0], fields[1], fields[2], fields[3]
	var slot string
	var minutes int
	switch name {
	case "Weekly Limit Remaining":
		slot, minutes = "weekly", 10080
	case "Five Hour Limit Remaining":
		slot, minutes = "five_hour", 300
	default:
		return adapter.LimitWindow{}, false
	}
	id := "antigravity." + slugRun.ReplaceAllString(strings.ToLower(group), "-")
	if len(id) > maximumBucketID || len([]rune(group)) > maximumBucketLabel || group == "" {
		return adapter.LimitWindow{}, false
	}
	percent, err := strconv.ParseFloat(strings.TrimSuffix(remaining, "%"), 64)
	if err != nil || !strings.HasSuffix(remaining, "%") || math.IsNaN(percent) || math.IsInf(percent, 0) {
		return adapter.LimitWindow{}, false
	}
	at, err := time.Parse(time.RFC3339, reset)
	if err != nil {
		return adapter.LimitWindow{}, false
	}
	if at.Equal(time.Unix(0, 0)) {
		at = time.Time{}
	}
	return adapter.LimitWindow{
		BucketID: id, BucketLabel: group, Slot: slot, Kind: slot, WindowMinutes: minutes,
		UsedPercent: math.Min(100, math.Max(0, 100-percent)), ResetsAt: at, ObservedAt: now, Source: usageSource,
	}, true
}

// exhausted returns the latest known reset among windows with nothing left,
// and whether there is any such window (AG-14).
func exhausted(windows []adapter.LimitWindow) (time.Time, bool) {
	var reset time.Time
	found := false
	for _, w := range windows {
		if w.UsedPercent >= 100 {
			found = true
			if w.ResetsAt.After(reset) {
				reset = w.ResetsAt
			}
		}
	}
	return reset, found
}

// usageBound is the usage read's bound, usagepoll.Timeout unless UsageBound
// shortens it (tests only).
func (a *Adapter) usageBound() time.Duration {
	a.mu2.Lock()
	defer a.mu2.Unlock()
	if a.UsageBound > 0 {
		return a.UsageBound
	}
	return usagepoll.Timeout
}

// SetUsageBound shortens the usage read's bound; tests only.
func (a *Adapter) SetUsageBound(d time.Duration) {
	a.mu2.Lock()
	a.UsageBound = d
	a.mu2.Unlock()
}
