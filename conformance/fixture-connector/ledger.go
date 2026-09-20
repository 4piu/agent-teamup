package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

type effectRecord struct {
	Sequence   int64  `json:"sequence"`
	Subject    string `json:"subject"`
	DeliveryID string `json:"delivery_id"`
	MethodID   string `json:"method_id"`
}

type effectLedger struct {
	mu      sync.Mutex
	path    string
	next    int64
	records []effectRecord
	seen    map[string]struct{}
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
	ledger := &effectLedger{path: filepath.Join(stateDir, "effects.ndjson"), next: 1, seen: make(map[string]struct{})}
	fileInfo, err := os.Lstat(ledger.path)
	if errors.Is(err, os.ErrNotExist) {
		return ledger, nil
	}
	if err != nil || !fileInfo.Mode().IsRegular() || fileInfo.Mode().Perm() != 0o600 {
		return nil, errors.New("unsafe fixture effect ledger")
	}
	file, err := os.Open(ledger.path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		if err := rejectDuplicateNames(scanner.Bytes()); err != nil {
			return nil, errors.New("invalid fixture effect ledger")
		}
		var record effectRecord
		decoder := json.NewDecoder(bytes.NewReader(scanner.Bytes()))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&record); err != nil || ensureJSONEOF(decoder) != nil || record.Sequence != ledger.next ||
			record.Subject == "" || record.DeliveryID == "" || record.MethodID == "" {
			return nil, errors.New("invalid fixture effect ledger")
		}
		if _, duplicate := ledger.seen[record.DeliveryID]; duplicate {
			return nil, errors.New("duplicate fixture effect ledger delivery")
		}
		ledger.seen[record.DeliveryID] = struct{}{}
		ledger.records = append(ledger.records, record)
		ledger.next++
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return ledger, nil
}

func (ledger *effectLedger) append(subject, deliveryID, methodID string) (effectRecord, error) {
	ledger.mu.Lock()
	defer ledger.mu.Unlock()
	if _, duplicate := ledger.seen[deliveryID]; duplicate {
		return effectRecord{}, fmt.Errorf("effect already exists for delivery %s", deliveryID)
	}
	record := effectRecord{Sequence: ledger.next, Subject: subject, DeliveryID: deliveryID, MethodID: methodID}
	data, err := json.Marshal(record)
	if err != nil {
		return effectRecord{}, err
	}
	file, err := os.OpenFile(ledger.path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return effectRecord{}, err
	}
	if _, err := file.Write(append(data, '\n')); err != nil {
		file.Close()
		return effectRecord{}, err
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return effectRecord{}, err
	}
	if err := file.Close(); err != nil {
		return effectRecord{}, err
	}
	ledger.seen[deliveryID] = struct{}{}
	ledger.records = append(ledger.records, record)
	ledger.next++
	return record, nil
}

func (ledger *effectLedger) snapshot(subject string) []effectRecord {
	ledger.mu.Lock()
	defer ledger.mu.Unlock()
	result := make([]effectRecord, 0, len(ledger.records))
	for _, record := range ledger.records {
		if subject == "" || record.Subject == subject {
			result = append(result, record)
		}
	}
	return result
}
