package localroom

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/internal/project"
)

// LogDiagnostic writes one diagnostic to the connector log and stderr.
func (room *Room) LogDiagnostic(text string) { room.logDiagnostic(text) }

// logDiagnostic is the shared file/stderr sink. The mutex also preserves line
// ordering and bounds the status history independently of delivery state.
func (room *Room) logDiagnostic(text string) {
	room.diagnosticMu.Lock()
	defer room.diagnosticMu.Unlock()
	line := time.Now().UTC().Format("2006-01-02T15:04:05.000Z") + " " + text
	room.recentProblems = append([]string{line}, room.recentProblems...)
	if len(room.recentProblems) > 10 {
		room.recentProblems = room.recentProblems[:10]
	}
	fmt.Fprintln(os.Stderr, line)
	room.mu.RLock()
	root, member := room.options.ProjectRoot, room.attachment.MemberID
	room.mu.RUnlock()
	if root == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		selected, err := project.Discover(ctx, cwd)
		cancel()
		if err != nil {
			return
		}
		root = selected.Root
	}
	if member == "" {
		member = fmt.Sprintf("unattached-%d", os.Getpid())
	}
	directory := filepath.Join(root, ".teamup", "logs", "connectors")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return
	}
	file, err := os.OpenFile(filepath.Join(directory, member+".log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return
	}
	_, writeErr := fmt.Fprintln(file, line)
	closeErr := file.Close()
	if writeErr != nil {
		fmt.Fprintln(os.Stderr, writeErr)
	}
	if closeErr != nil {
		fmt.Fprintln(os.Stderr, closeErr)
	}
}

// RecentProblems presents persistent warnings before the bounded history.
// DeliveryDiagnostics remains the actor's current warnings, including an
// updated Seen-loss count after older log entries have left the history.
func (room *Room) RecentProblems() []string {
	warnings := room.DeliveryDiagnostics()
	room.diagnosticMu.Lock()
	defer room.diagnosticMu.Unlock()
	lines := append([]string(nil), warnings...)
	for _, line := range room.recentProblems {
		_, text, _ := strings.Cut(line, " ")
		active := false
		for _, warning := range warnings {
			active = active || text == warning
		}
		if !active {
			lines = append(lines, line)
		}
	}
	return lines
}
