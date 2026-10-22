// Package waketrace writes optional, observational wake diagnostics. It never
// changes mailbox state or acknowledges native or model work.
package waketrace

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/internal/identity"
)

const maximumLogBytes = 1 << 20

var fileMu sync.Mutex

// Writer appends bounded wake diagnostics for one connector member. It is
// exported so black-box conformance tests exercise the same rotation, locking,
// permissions, and redaction path as connectors.
type Writer struct {
	projectRoot string
	memberID    string
}

func NewWriter(projectRoot, memberID string) (*Writer, error) {
	if projectRoot == "" || !filepath.IsAbs(projectRoot) {
		return nil, errors.New("wake trace requires an absolute project root")
	}
	if identity.Validate(memberID, "mem") != nil {
		return nil, errors.New("wake trace requires member identity")
	}
	return &Writer{projectRoot: projectRoot, memberID: memberID}, nil
}

func (writer *Writer) Append(record Record) error {
	if record.MemberID != "" && record.MemberID != writer.memberID {
		return errors.New("wake trace member mismatch")
	}
	record.MemberID = writer.memberID
	return appendFileAt(writer.projectRoot, record)
}

// Record intentionally has no free-form content, labels, arguments, or errors.
// Callers supply validated identities and fixed control-plane classifications.
// Counts describe the received/emitted hint, not a later mailbox observation.
type Record struct {
	ProjectRoot    string `json:"-"`
	Time           string `json:"time"`
	Component      string `json:"component"`
	Stage          string `json:"stage"`
	MemberID       string `json:"member_id,omitempty"`
	SessionID      string `json:"session_id,omitempty"`
	NativeThread   string `json:"native_thread,omitempty"`
	Generation     uint64 `json:"generation,omitempty"`
	Kind           string `json:"kind,omitempty"`
	Reason         string `json:"reason,omitempty"`
	UnreadTotal    int64  `json:"hint_unread_total,omitempty"`
	UnreadPriority int64  `json:"hint_unread_priority,omitempty"`
	Outcome        string `json:"outcome,omitempty"`
}

// Emit writes one JSON line only when explicitly enabled. The caller owns
// decision frequency: no repeated polling records. The stderr consumer owns
// retention; this package adds no file, buffering, goroutine, or retry.
//
// Decision: opt-in fixed-shape transition traces. Serves: distinguish server
// coalescing from connector deferral/drop in a missing-wake investigation.
// Evidence: a lost normal wake could not be attributed because neither leg
// recorded its decisions. Alternatives: always log (noise), or add a public
// diagnostics API/table (more surface). Cost: stderr output while enabled;
// observations are not delivery/read proof and cannot reconstruct past events.
func Emit(record Record) error {
	var logErr error
	if record.ProjectRoot != "" {
		if err := appendFileAt(record.ProjectRoot, record); err != nil {
			logErr = err
			_, _ = io.WriteString(os.Stderr, "teamup: wake diagnostic log unavailable\n")
		}
	}
	if os.Getenv("TEAMUP_WAKE_TRACE") != "1" {
		return logErr
	}
	write(os.Stderr, record)
	return logErr
}

func appendFile(record Record) error {
	if identity.Validate(record.MemberID, "mem") != nil {
		return errors.New("wake trace requires member identity")
	}
	root, err := os.Getwd()
	if err != nil {
		return err
	}
	return appendFileAt(root, record)
}

func appendFileAt(root string, record Record) error {
	if identity.Validate(record.MemberID, "mem") != nil {
		return errors.New("wake trace requires member identity")
	}
	directory, err := ensureLogDirectory(root)
	if err != nil {
		return err
	}
	path := filepath.Join(directory, record.MemberID+".wake.jsonl")
	lockPath := path + ".lock"
	fileMu.Lock()
	defer fileMu.Unlock()
	lock, err := openWakeFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = lockFile(lock); err != nil {
		return fmt.Errorf("lock wake trace: %w", err)
	}
	defer unlockFile(lock)
	record.NativeThread = ""
	// The public logical session identity is useful for reconnect diagnosis.
	// A bearer handle is not an identity-shaped value and is discarded here.
	if identity.Validate(record.SessionID, "ses") != nil {
		record.SessionID = ""
	}
	switch record.Component {
	case "claude", "codex":
	default:
		record.Component = "connector"
	}
	switch record.Stage {
	case "received", "dropped_not_current", "dropped_no_unread", "wake_queued", "wake_failed", "wake_uncertain",
		"dropped_retired", "queue_attempt", "queue_result", "steer_attempt", "steer_result", "start_attempt", "start_result", "deferred", "dropped_empty":
	default:
		record.Stage = "other"
	}
	if record.Kind != "normal" && record.Kind != "priority" {
		record.Kind = ""
	}
	switch record.Reason {
	case "admission", "reset", "reminder":
	default:
		record.Reason = ""
	}
	switch record.Outcome {
	case "", "succeeded", "failed", "uncertain", "outcome_unknown":
	default:
		record.Outcome = "other"
	}
	var buffer []byte
	record.Time = time.Now().UTC().Format(time.RFC3339Nano)
	buffer, err = json.Marshal(record)
	if err != nil {
		return err
	}
	buffer = append(buffer, '\n')
	if info, e := os.Lstat(path); e == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return errors.New("unsafe wake trace file")
		}
		if info.Size()+int64(len(buffer)) > maximumLogBytes {
			_ = os.Remove(path + ".1")
			if err = os.Rename(path, path+".1"); err != nil {
				return err
			}
		}
	} else if !os.IsNotExist(e) {
		return e
	}
	output, err := openWakeFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer output.Close()
	_ = output.Chmod(0o600)
	_, err = output.Write(buffer)
	return err
}

func ensureLogDirectory(root string) (string, error) {
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", errors.New("unsafe wake trace project root")
	}
	root = resolved
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() {
		return "", errors.New("unsafe wake trace project root")
	}
	current := root
	for _, name := range []string{".teamup", "logs", "connectors"} {
		current = filepath.Join(current, name)
		if err = os.Mkdir(current, 0o700); err != nil && !os.IsExist(err) {
			return "", err
		}
		info, err = os.Lstat(current)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return "", errors.New("unsafe wake trace directory")
		}
		_ = os.Chmod(current, 0o700)
	}
	return current, nil
}

func write(writer io.Writer, record Record) {
	record.Time = time.Now().UTC().Format(time.RFC3339Nano)
	data, err := json.Marshal(record)
	if err != nil {
		return
	}
	// A diagnostic failure never changes the decision it describes.
	_, _ = writer.Write(append(data, '\n'))
}
