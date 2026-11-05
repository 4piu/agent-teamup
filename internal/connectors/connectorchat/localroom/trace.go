package localroom

import (
	"errors"
	"path/filepath"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/internal/logrotate"
)

// traceMaxBytes is the connector trace file's documented bound (connector.md
// §5): one old file is kept, about a week of normal traffic.
const traceMaxBytes = 1 << 20

// traceWarningEvery is the least time between "couldn't write" diagnostics.
const traceWarningEvery = time.Hour

// Trace appends one line to the member's delivery trace, `<member_id>.trace`.
// It never reaches Recent problems, stderr, the room or the conversation, and a
// failed write is dropped (at most one diagnostic an hour); delivery never
// depends on it.
func (room *Room) Trace(text string) {
	room.diagnosticMu.Lock()
	room.writeTrace(text)
	warning := room.traceWarning
	room.traceWarning = ""
	room.diagnosticMu.Unlock()
	if warning != "" {
		room.logDiagnostic(warning)
	}
}

func (room *Room) writeTrace(text string) {
	if room.diagnosticClosed {
		return
	}
	root, member, ok := room.logTarget()
	if !ok || member == "unattached" {
		return
	}
	path := filepath.Join(root, ".teamup", "logs", "connectors", member+".trace")
	if room.traceLog == nil || room.tracePath != path {
		if room.traceLog != nil {
			room.traceLog.Close()
		}
		room.traceLog = logrotate.New(path, func() logrotate.Policy {
			return logrotate.Policy{MaxBytes: traceMaxBytes, Keep: 1}
		}, traceWarnings{room: room, path: path})
		room.traceLog.SetEnabled(func() bool {
			return logrotate.MemberEnabled(root, member) && !errors.Is(room.TerminalCause(), ErrMemberDismissed)
		})
		room.tracePath = path
	}
	room.traceLog.Write([]byte(time.Now().UTC().Format("2006-01-02T15:04:05.000Z") + " " + text + "\n"))
}

// traceWarnings turns the rotating writer's failure notice into the one
// diagnostic line the trace is allowed. It runs under diagnosticMu.
type traceWarnings struct {
	room *Room
	path string
}

func (w traceWarnings) Write(data []byte) (int, error) {
	if time.Since(w.room.traceWarnedAt) < traceWarningEvery && !w.room.traceWarnedAt.IsZero() {
		return len(data), nil
	}
	w.room.traceWarnedAt = time.Now()
	reason := strings.TrimSuffix(strings.TrimSpace(string(data)), ".")
	reason = strings.TrimPrefix(reason, "Couldn't write "+w.path+": ")
	// Trace holds diagnosticMu here; it logs the line once it has released it.
	w.room.traceWarning = "Couldn't write the delivery trace: " + strings.ReplaceAll(reason, filepath.Dir(w.path), "the log folder") + "."
	return len(data), nil
}
