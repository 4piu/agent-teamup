package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
)

// wakeRecord is the test-only record of one native wake-up submission. It is
// content-free: a wake-up names counts and IDs, never message text.
type wakeRecord struct {
	Seq            int64    `json:"seq"`
	Subject        string   `json:"subject"`
	SessionID      string   `json:"session_id"`
	Kind           string   `json:"kind"`
	Reason         string   `json:"reason"`
	Boundary       string   `json:"boundary"`
	UnreadTotal    int64    `json:"unread_total"`
	UnreadPriority int64    `json:"unread_priority"`
	PriorityIDs    []string `json:"priority_ids"`
	Summary        string   `json:"summary"`
}

const (
	maxLedgerRecords = 4096
	maxLedgerBytes   = 32 << 20
)

var validBoundaries = map[string]bool{"start": true, "queue": true, "steer": true}

// effectLedger persists native wake submissions in the private state
// directory, so a restarted fixture can show what an earlier process did.
type effectLedger struct {
	mu      sync.Mutex
	path    string
	next    int64
	records []wakeRecord
}

func openEffectLedger(stateDir string) (*effectLedger, error) {
	if !filepath.IsAbs(stateDir) {
		return nil, errors.New("fixture state directory must be absolute")
	}
	if err := os.Mkdir(stateDir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	info, err := os.Lstat(stateDir)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		return nil, errors.New("unsafe fixture state directory")
	}
	ledger := &effectLedger{path: filepath.Join(stateDir, "effects.ndjson"), next: 1}
	fileInfo, err := os.Lstat(ledger.path)
	if errors.Is(err, os.ErrNotExist) {
		return ledger, nil
	}
	if err != nil || !fileInfo.Mode().IsRegular() || fileInfo.Mode().Perm() != 0o600 || fileInfo.Size() > maxLedgerBytes {
		return nil, errors.New("unsafe fixture effect ledger")
	}
	file, err := os.Open(ledger.path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 4096), 1<<20)
	for scanner.Scan() {
		if err := rejectDuplicateNames(scanner.Bytes()); err != nil {
			return nil, errors.New("invalid fixture effect ledger")
		}
		var record wakeRecord
		decoder := json.NewDecoder(bytes.NewReader(scanner.Bytes()))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&record); err != nil || ensureJSONEOF(decoder) != nil || record.Seq != ledger.next ||
			!validRecord(record) || len(ledger.records) >= maxLedgerRecords {
			return nil, errors.New("invalid fixture effect ledger")
		}
		ledger.records = append(ledger.records, record)
		ledger.next++
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return ledger, nil
}

func validRecord(record wakeRecord) bool {
	return record.Subject != "" && record.SessionID != "" && (record.Kind == "normal" || record.Kind == "priority") &&
		record.Reason != "" && validBoundaries[record.Boundary] && record.UnreadTotal >= 0 && record.UnreadPriority >= 0 &&
		record.PriorityIDs != nil && record.Summary != ""
}

// append durably records one native submission and returns it with its
// sequence. A failed write records nothing.
func (ledger *effectLedger) append(record wakeRecord) (wakeRecord, error) {
	ledger.mu.Lock()
	defer ledger.mu.Unlock()
	if len(ledger.records) >= maxLedgerRecords {
		return wakeRecord{}, errors.New("fixture effect ledger record limit reached")
	}
	record.Seq = ledger.next
	if record.PriorityIDs == nil {
		record.PriorityIDs = []string{}
	}
	if !validRecord(record) {
		return wakeRecord{}, errors.New("invalid fixture wake record")
	}
	data, err := json.Marshal(record)
	if err != nil {
		return wakeRecord{}, err
	}
	if info, err := os.Stat(ledger.path); err == nil && info.Size()+int64(len(data))+1 > maxLedgerBytes {
		return wakeRecord{}, errors.New("fixture effect ledger byte limit reached")
	}
	file, err := os.OpenFile(ledger.path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return wakeRecord{}, err
	}
	if _, err := file.Write(append(data, '\n')); err != nil {
		file.Close()
		return wakeRecord{}, err
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return wakeRecord{}, err
	}
	if err := file.Close(); err != nil {
		return wakeRecord{}, err
	}
	ledger.records = append(ledger.records, record)
	ledger.next++
	return record, nil
}

func (ledger *effectLedger) snapshot(subject string) []wakeRecord {
	ledger.mu.Lock()
	defer ledger.mu.Unlock()
	result := make([]wakeRecord, 0, len(ledger.records))
	for _, record := range ledger.records {
		if subject == "" || record.Subject == subject {
			result = append(result, record)
		}
	}
	return result
}
