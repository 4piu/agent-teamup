package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"syscall"
)

const maxLedgerLine = 256 << 10

var canonicalID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

type ledgerEvent struct {
	Sequence        int64             `json:"sequence"`
	Kind            string            `json:"kind"`
	Method          string            `json:"method,omitempty"`
	Occurrence      int               `json:"occurrence,omitempty"`
	ThreadID        string            `json:"thread_id,omitempty"`
	TurnID          string            `json:"turn_id,omitempty"`
	CorrelationID   string            `json:"correlation_id,omitempty"`
	Input           []json.RawMessage `json:"input,omitempty"`
	CWD             string            `json:"cwd,omitempty"`
	Model           string            `json:"model,omitempty"`
	ReasoningEffort string            `json:"reasoning_effort,omitempty"`
	StartSource     string            `json:"session_start_source,omitempty"`
	Failure         string            `json:"failure,omitempty"`
	Status          string            `json:"status,omitempty"`
}

type persistedThread struct {
	ID              string
	Durable         bool
	CreatedAt       int64
	CWD             string
	Model           string
	ReasoningEffort string
	Turns           []persistedTurn
}

type persistedTurn struct {
	ID             string
	CorrelationID  string
	Input          []json.RawMessage
	Durable        bool
	Completed      bool
	TerminalStatus string
	// Error is the failure of a failed turn, as Codex sends it.
	Error json.RawMessage
}

type ledger struct {
	dir      string
	path     string
	lockPath string
}

func openLedger(dir string) (*ledger, error) {
	if !filepath.IsAbs(dir) {
		return nil, errors.New("fixture state directory must be absolute")
	}
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		return nil, errors.New("unsafe fixture state directory")
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); !ok || stat.Uid != uint32(os.Getuid()) {
		return nil, errors.New("fixture state directory must be owned by the current user")
	}
	result := &ledger{dir: dir, path: filepath.Join(dir, "ledger.ndjson"), lockPath: filepath.Join(dir, "ledger.lock")}
	for _, path := range []string{result.path, result.lockPath} {
		fileInfo, statErr := os.Lstat(path)
		if errors.Is(statErr, os.ErrNotExist) {
			continue
		}
		if statErr != nil || !fileInfo.Mode().IsRegular() || fileInfo.Mode().Perm() != 0o600 {
			return nil, errors.New("unsafe fixture state file")
		}
	}
	return result, nil
}

func (l *ledger) recordRequest(method string) (int, error) {
	occurrence := 0
	err := l.withEvents(true, func(events []ledgerEvent, appendEvent func(ledgerEvent) error) error {
		for _, event := range events {
			if event.Kind == "request" && event.Method == method {
				occurrence++
			}
		}
		occurrence++
		return appendEvent(ledgerEvent{Kind: "request", Method: method, Occurrence: occurrence})
	})
	return occurrence, err
}

func (l *ledger) append(event ledgerEvent) (ledgerEvent, error) {
	err := l.withEvents(true, func(events []ledgerEvent, appendEvent func(ledgerEvent) error) error {
		event.Sequence = int64(len(events) + 1)
		if event.Kind == "thread_started" && event.ThreadID == "" {
			event.ThreadID = fixtureID("thread", event.Sequence)
		}
		if event.Kind == "turn_accepted" && event.TurnID == "" {
			event.TurnID = fixtureID("turn", event.Sequence)
		}
		return appendEvent(event)
	})
	return event, err
}

func (l *ledger) snapshot() ([]ledgerEvent, error) {
	var result []ledgerEvent
	err := l.withEvents(false, func(events []ledgerEvent, _ func(ledgerEvent) error) error {
		result = append(result, events...)
		return nil
	})
	return result, err
}

func (l *ledger) withEvents(exclusive bool, fn func([]ledgerEvent, func(ledgerEvent) error) error) error {
	lock, err := os.OpenFile(l.lockPath, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	operation := syscall.LOCK_SH
	if exclusive {
		operation = syscall.LOCK_EX
	}
	if err := syscall.Flock(int(lock.Fd()), operation); err != nil {
		return err
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN) //nolint:errcheck
	events, err := readLedger(l.path)
	if err != nil {
		return err
	}
	appendEvent := func(event ledgerEvent) error {
		if !exclusive {
			return errors.New("cannot append under shared lock")
		}
		if event.Sequence == 0 {
			event.Sequence = int64(len(events) + 1)
		}
		if event.Sequence != int64(len(events)+1) {
			return errors.New("invalid fixture event sequence")
		}
		data, err := json.Marshal(event)
		if err != nil {
			return err
		}
		if len(data) > maxLedgerLine {
			return errors.New("fixture event too large")
		}
		file, err := os.OpenFile(l.path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
		if err != nil {
			return err
		}
		if _, err = file.Write(append(data, '\n')); err == nil {
			err = file.Sync()
		}
		closeErr := file.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
		events = append(events, event)
		return nil
	}
	return fn(events, appendEvent)
}

func readLedger(path string) ([]ledgerEvent, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		return nil, errors.New("unsafe fixture ledger")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var result []ledgerEvent
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 4096), maxLedgerLine)
	for scanner.Scan() {
		var event ledgerEvent
		decoder := json.NewDecoder(bytes.NewReader(scanner.Bytes()))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&event); err != nil || event.Sequence != int64(len(result)+1) || event.Kind == "" {
			return nil, errors.New("invalid fixture ledger")
		}
		result = append(result, event)
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

func (l *ledger) threads() (map[string]*persistedThread, error) {
	events, err := l.snapshot()
	if err != nil {
		return nil, err
	}
	threads := make(map[string]*persistedThread)
	for _, event := range events {
		switch event.Kind {
		case "thread_started":
			threads[event.ThreadID] = &persistedThread{ID: event.ThreadID, CreatedAt: event.Sequence,
				CWD: event.CWD, Model: event.Model, ReasoningEffort: event.ReasoningEffort}
		case "thread_resumed":
			thread := threads[event.ThreadID]
			if thread != nil {
				thread.CWD = event.CWD
				thread.Model = event.Model
				thread.ReasoningEffort = event.ReasoningEffort
			}
		case "thread_settings_updated":
			thread := threads[event.ThreadID]
			if thread != nil {
				thread.Model = event.Model
				thread.ReasoningEffort = event.ReasoningEffort
			}
		case "turn_accepted":
			thread := threads[event.ThreadID]
			if thread != nil {
				thread.Turns = append(thread.Turns, persistedTurn{ID: event.TurnID, CorrelationID: event.CorrelationID})
			}
		case "turn_durable":
			thread := threads[event.ThreadID]
			if thread == nil {
				continue
			}
			thread.Durable = true
			for index := range thread.Turns {
				if thread.Turns[index].ID == event.TurnID {
					thread.Turns[index].Durable = true
					thread.Turns[index].Input = append([]json.RawMessage(nil), event.Input...)
				}
			}
		case "turn_completed":
			thread := threads[event.ThreadID]
			if thread == nil {
				continue
			}
			for index := range thread.Turns {
				if thread.Turns[index].ID == event.TurnID {
					thread.Turns[index].Completed = true
					thread.Turns[index].TerminalStatus = event.Status
					if thread.Turns[index].TerminalStatus == "" {
						thread.Turns[index].TerminalStatus = "completed"
					}
				}
			}
		}
	}
	// An accepted turn is controller-local until its correlated user item is
	// durable. A fresh process cannot observe accepted-only turns through the
	// native read surface, even though the fixture ledger retains the phase as
	// black-box test evidence.
	for _, thread := range threads {
		durableTurns := thread.Turns[:0]
		for _, turn := range thread.Turns {
			if turn.Durable {
				durableTurns = append(durableTurns, turn)
			}
		}
		thread.Turns = durableTurns
	}
	return threads, nil
}

type writerLock struct {
	file *os.File
}

func (l *ledger) acquireWriter(threadID string) (*writerLock, error) {
	if !canonicalID.MatchString(threadID) {
		return nil, errors.New("invalid thread ID")
	}
	dir := filepath.Join(l.dir, "writers")
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		return nil, errors.New("unsafe fixture writer directory")
	}
	file, err := os.OpenFile(filepath.Join(dir, threadID+".lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errWriterBusy
		}
		return nil, err
	}
	return &writerLock{file: file}, nil
}

func (lock *writerLock) close() {
	if lock == nil || lock.file == nil {
		return
	}
	syscall.Flock(int(lock.file.Fd()), syscall.LOCK_UN) //nolint:errcheck
	lock.file.Close()                                   //nolint:errcheck
	lock.file = nil
}

var errWriterBusy = errors.New("thread already has an active writer")

func fixtureID(kind string, sequence int64) string {
	prefix := "7000"
	if kind == "turn" {
		prefix = "7001"
	}
	return fmt.Sprintf("00000000-0000-%s-8000-%012x", prefix, sequence)
}
