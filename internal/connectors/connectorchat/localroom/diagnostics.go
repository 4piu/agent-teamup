package localroom

import (
	"context"
	"errors"
	"fmt"
	"github.com/4piu/agent-teamup/internal/logrotate"
	"os"
	"path/filepath"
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
	if room.diagnosticClosed {
		return
	}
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
		member = "unattached"
	}
	path := filepath.Join(root, ".teamup", "logs", "connectors", member+".log")
	if room.diagnosticLog == nil || room.diagnosticLogPath != path {
		if room.diagnosticLog != nil {
			room.diagnosticLog.Close()
		}
		room.diagnosticLog = logrotate.New(path, func() logrotate.Policy {
			if member == "unattached" {
				return logrotate.DefaultPolicy()
			}
			policy := room.deliverySettings()
			return logrotate.Policy{MaxBytes: policy.LogMaxBytes, Keep: int(policy.LogKeep)}
		}, os.Stderr)
		room.diagnosticLogPath = path
		if member != "unattached" {
			room.diagnosticLog.SetEnabled(func() bool {
				return logrotate.MemberEnabled(root, member) && !errors.Is(room.TerminalCause(), ErrMemberDismissed)
			})
		}
	}
	room.diagnosticLog.Write([]byte(line + "\n"))
}

// RecentProblems presents persistent warnings before the bounded history.
// DeliveryDiagnostics remains the actor's current warnings, including an
// updated Seen-loss count after older log entries have left the history.
func (room *Room) RecentProblems() []string {
	warnings := room.DeliveryDiagnostics()
	room.diagnosticMu.Lock()
	defer room.diagnosticMu.Unlock()
	lines := append([]string(nil), warnings...)
	return append(lines, room.recentProblems...)
}

func (room *Room) closeDiagnosticLog() {
	room.diagnosticMu.Lock()
	defer room.diagnosticMu.Unlock()
	room.diagnosticClosed = true
	if room.diagnosticLog != nil {
		room.diagnosticLog.Close()
		room.diagnosticLog = nil
	}
}
