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
	Sequence    int64          `json:"sequence"`
	Subject     string         `json:"subject"`
	InputID     string         `json:"input_id"`
	Boundary    string         `json:"boundary"`
	DeliveryIDs []string       `json:"delivery_ids"`
	Messages    []inputMessage `json:"messages,omitempty"`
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
	if err != nil || !fileInfo.Mode().IsRegular() || fileInfo.Mode().Perm() != 0o600 || fileInfo.Size() > 32<<20 {
		return nil, errors.New("unsafe fixture effect ledger")
	}
	file, err := os.Open(ledger.path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 4096), 8<<20)
	for scanner.Scan() {
		if err := rejectDuplicateNames(scanner.Bytes()); err != nil {
			return nil, errors.New("invalid fixture effect ledger")
		}
		var record effectRecord
		decoder := json.NewDecoder(bytes.NewReader(scanner.Bytes()))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&record); err != nil || ensureJSONEOF(decoder) != nil || record.Sequence != ledger.next ||
			record.Subject == "" || record.InputID == "" || record.Boundary == "" || len(record.DeliveryIDs) == 0 || len(ledger.records) >= 4096 {
			return nil, errors.New("invalid fixture effect ledger")
		}
		if _, duplicate := ledger.seen["input:"+record.InputID]; duplicate {
			return nil, errors.New("duplicate fixture effect ledger delivery")
		}
		ledger.seen["input:"+record.InputID] = struct{}{}
		if len(record.DeliveryIDs) != len(record.Messages) {
			return nil, errors.New("incomplete fixture effect ledger input")
		}
		for index, id := range record.DeliveryIDs {
			if _, duplicate := ledger.seen["delivery:"+id]; duplicate {
				return nil, errors.New("duplicate fixture native delivery effect")
			}
			if record.Messages[index].Index != int64(index+1) || record.Messages[index].DeliveryID != id {
				return nil, errors.New("invalid fixture native input order")
			}
			ledger.seen["delivery:"+id] = struct{}{}
		}
		ledger.records = append(ledger.records, record)
		ledger.next++
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return ledger, nil
}

func (ledger *effectLedger) append(subject, inputID, boundary string, messages []inputMessage) (effectRecord, error) {
	ledger.mu.Lock()
	defer ledger.mu.Unlock()
	if _, duplicate := ledger.seen["input:"+inputID]; duplicate {
		return effectRecord{}, fmt.Errorf("effect already exists for input %s", inputID)
	}
	if len(ledger.records) >= 4096 {
		return effectRecord{}, errors.New("fixture effect ledger record limit reached")
	}
	ids := make([]string, 0, len(messages))
	selected := make(map[string]bool, len(messages))
	for _, message := range messages {
		if _, duplicate := ledger.seen["delivery:"+message.DeliveryID]; duplicate {
			return effectRecord{}, fmt.Errorf("native effect already exists for delivery %s", message.DeliveryID)
		}
		if selected[message.DeliveryID] {
			return effectRecord{}, errors.New("duplicate delivery in native input")
		}
		selected[message.DeliveryID] = true
		ids = append(ids, message.DeliveryID)
	}
	record := effectRecord{Sequence: ledger.next, Subject: subject, InputID: inputID, Boundary: boundary, DeliveryIDs: ids, Messages: append([]inputMessage(nil), messages...)}
	data, err := json.Marshal(record)
	if err != nil {
		return effectRecord{}, err
	}
	if len(data) > 8<<20 {
		return effectRecord{}, errors.New("fixture effect record exceeds byte limit")
	}
	if info, err := os.Stat(ledger.path); err == nil && info.Size()+int64(len(data)) > 32<<20 {
		return effectRecord{}, errors.New("fixture effect ledger byte limit reached")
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
	ledger.seen["input:"+inputID] = struct{}{}
	for _, id := range ids {
		ledger.seen["delivery:"+id] = struct{}{}
	}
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

func (ledger *effectLedger) messages(subject, inputID string, after, limit int) (any, error) {
	if after < 0 || limit < 0 || limit > 100 {
		return nil, errors.New("invalid native ledger page")
	}
	if limit == 0 {
		limit = 2
	}
	ledger.mu.Lock()
	defer ledger.mu.Unlock()
	for _, record := range ledger.records {
		if record.Subject != subject || record.InputID != inputID {
			continue
		}
		if after > len(record.Messages) {
			return nil, errors.New("invalid native ledger cursor")
		}
		end := min(after+limit, len(record.Messages))
		var next *int
		if end < len(record.Messages) {
			next = &end
		}
		return map[string]any{"input_id": inputID, "messages": record.Messages[after:end], "next_after_index": next}, nil
	}
	return nil, errors.New("native input is absent from fixture ledger")
}
