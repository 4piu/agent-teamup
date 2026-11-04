package claude

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
)

// A session's record files (event, runtime and S3 records, with their lock
// and temporary files) are removed when its member is removed from the room,
// and at each connector start for every session no running Claude Code
// process holds (connector.md §4.3, R-10).

var sessionRecordName = regexp.MustCompile(`^([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})\.(json|runtime\.json|s3\.json|lock|(?:(?:json|runtime\.json|s3\.json)\.)?[^.]+\.tmp)$`)

// removeSessionRecords removes the session's record files under its lock.
func removeSessionRecords(projectRoot, sessionID string) error {
	directory := eventRecordDirectory(projectRoot)
	entries, err := os.ReadDir(directory)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return withSessionLock(projectRoot, sessionID, true, func() error {
		var failed []error
		for _, entry := range entries {
			match := sessionRecordName.FindStringSubmatch(entry.Name())
			if match == nil || match[1] != sessionID || match[2] == "lock" {
				continue
			}
			if err := os.Remove(filepath.Join(directory, entry.Name())); err != nil && !errors.Is(err, os.ErrNotExist) {
				failed = append(failed, err)
			}
		}
		if len(failed) == 0 {
			// The lock goes last; a waiter that already opened it only finds
			// nothing left to read.
			if err := os.Remove(filepath.Join(directory, sessionID+".lock")); err != nil && !errors.Is(err, os.ErrNotExist) {
				failed = append(failed, err)
			}
		}
		return errors.Join(failed...)
	})
}

// liveClaudeSessions reads Claude Code's per-process registry
// (<config dir>/sessions/<pid>.json) and returns the session IDs of the
// processes still running. Any error, including a missing folder, means the
// list is unknown: nothing may then be called not live.
func liveClaudeSessions() (map[string]bool, error) {
	configDirectory := os.Getenv("CLAUDE_CONFIG_DIR")
	if configDirectory == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		configDirectory = filepath.Join(home, ".claude")
	}
	directory := filepath.Join(configDirectory, "sessions")
	entries, err := os.ReadDir(directory)
	if err != nil {
		return nil, err
	}
	live := map[string]bool{}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(directory, entry.Name()))
		if err != nil {
			return nil, err
		}
		var registered struct {
			PID       int    `json:"pid"`
			SessionID string `json:"sessionId"`
		}
		if json.Unmarshal(data, &registered) != nil || registered.PID <= 0 || registered.SessionID == "" {
			return nil, fmt.Errorf("%s is not a session entry", entry.Name())
		}
		// Signal 0 only tests that the process exists.
		if err := syscall.Kill(registered.PID, 0); err == nil || errors.Is(err, syscall.EPERM) {
			live[registered.SessionID] = true
		}
	}
	return live, nil
}

// sweepSessionRecords removes the record files of every session that is no
// longer live; own is this connector's session and is always live. A file
// that can't be removed is reported once and tried again at the next start.
func sweepSessionRecords(projectRoot, own string, diagnostics io.Writer) {
	live, err := liveClaudeSessions()
	if err != nil {
		if diagnostics != nil {
			fmt.Fprintf(diagnostics, "teamup: Couldn't read Claude Code's session list: %v.\n", err)
		}
		return
	}
	entries, err := os.ReadDir(eventRecordDirectory(projectRoot))
	if err != nil {
		return
	}
	seen := map[string]bool{}
	var failed []string
	for _, entry := range entries {
		match := sessionRecordName.FindStringSubmatch(entry.Name())
		if match == nil || match[1] == own || live[match[1]] || seen[match[1]] {
			continue
		}
		seen[match[1]] = true
		if err := removeSessionRecords(projectRoot, match[1]); err != nil {
			failed = append(failed, err.Error())
		}
	}
	if len(failed) > 0 && diagnostics != nil {
		fmt.Fprintf(diagnostics, "teamup: Claude session records not removed (tried again at the next start): %s\n", failed[0])
	}
}
