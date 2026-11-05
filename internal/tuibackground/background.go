// Package tuibackground settles whether the terminal background is dark before the
// terminal UI libraries load. bubbletea's own init asks lipgloss for the background, and
// termenv then waits up to 5 s for an answer. Go initialises packages in import-path order
// once their imports are ready, so this package, which sorts before github.com/charmbracelet,
// runs first and fixes the answer: bounded to 250 ms for a bare `teamup` on a terminal, dark
// without asking for every other command.
package tuibackground

import (
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/mattn/go-isatty"
)

// backgroundWait is the longest the TUI waits for a terminal's colour answer.
const backgroundWait = 250 * time.Millisecond

func init() {
	if len(os.Args) == 1 && isTerminal(os.Stdin) && isTerminal(os.Stdout) {
		lipgloss.SetHasDarkBackground(Dark(os.Getenv, os.Stdin, os.Stdout, backgroundWait))
		return
	}
	// Every other command never draws the UI; settle dark so the library never asks (U-3).
	lipgloss.SetHasDarkBackground(true)
}

func isTerminal(f *os.File) bool { return f != nil && isatty.IsTerminal(f.Fd()) }

// Dark decides once whether the terminal background is dark: COLORFGBG first, then one
// terminal query bounded by wait, and dark when neither answers (U-1).
func Dark(getenv func(string) string, stdin, stdout *os.File, wait time.Duration) bool {
	if dark, ok := colorFGBGDark(getenv("COLORFGBG")); ok {
		return dark
	}
	term := getenv("TERM")
	if term == "" || strings.HasPrefix(term, "dumb") || strings.HasPrefix(term, "screen") || strings.HasPrefix(term, "tmux") || !isTerminal(stdin) || !isTerminal(stdout) {
		return true
	}
	if dark, ok := queryBackgroundDark(stdin, stdout, wait); ok {
		return dark
	}
	return true
}

// colorFGBGDark reads the last field of COLORFGBG: 0-6 and 8 are dark, other numbers light.
func colorFGBGDark(value string) (dark, ok bool) {
	if value == "" {
		return false, false
	}
	fields := strings.Split(value, ";")
	n, err := strconv.Atoi(fields[len(fields)-1])
	if err != nil || n < 0 {
		return false, false
	}
	return n <= 6 || n == 8, true
}

// parseBackgroundReply finds an OSC 11 answer (rgb:RRRR/GGGG/BBBB, 1-4 hex digits per channel).
func parseBackgroundReply(reply string) (dark, ok bool) {
	_, rest, found := strings.Cut(reply, "rgb:")
	if !found {
		return false, false
	}
	end := strings.IndexAny(rest, "\x07\x1b")
	if end < 0 {
		return false, false
	}
	parts := strings.Split(rest[:end], "/")
	if len(parts) != 3 {
		return false, false
	}
	var c [3]float64
	for i, part := range parts {
		if len(part) == 0 || len(part) > 4 {
			return false, false
		}
		v, err := strconv.ParseUint(part, 16, 16)
		if err != nil {
			return false, false
		}
		max := float64(uint64(1)<<(4*uint(len(part))) - 1)
		c[i] = float64(v) / max
	}
	return 0.299*c[0]+0.587*c[1]+0.114*c[2] < 0.5, true
}
