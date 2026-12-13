package toolchain

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"

	"github.com/4piu/agent-teamup/internal/project"
)

const pendingTurnOnFile = "pending-turn-on.json"

// PendingTurnOnFileError reports a failed journal write separately from a
// room refusal and from a committed enablement whose service failed to start.
type PendingTurnOnFileError struct{ Err error }

func (err *PendingTurnOnFileError) Error() string {
	return fmt.Sprintf("Couldn't update .teamup/run/pending-turn-on.json: %v", err.Err)
}

func (err *PendingTurnOnFileError) Unwrap() error { return err.Err }

type TurnOnSelection struct {
	Revision int64  `json:"revision"`
	Digest   string `json:"bundle_sha256"`
}

type PendingTurnOn struct {
	Selections       []TurnOnSelection `json:"selections"`
	ExpectedRevision *int64            `json:"expected_revision,omitempty"`
}

func turnOnSelection(plugin Plugin) TurnOnSelection {
	return TurnOnSelection{Revision: plugin.Revision, Digest: plugin.BundleSHA256}
}

func (pending PendingTurnOn) matches(plugin Plugin) bool {
	for _, selection := range pending.Selections {
		if selection == turnOnSelection(plugin) {
			return true
		}
	}
	return false
}

func pendingTurnOnPath(root string) string {
	return filepath.Join(root, ".teamup", "run", pendingTurnOnFile)
}

func readTurnOns(root string) (map[string]PendingTurnOn, error) {
	path := pendingTurnOnPath(root)
	if err := project.CheckDirectory(filepath.Dir(path)); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[string]PendingTurnOn{}, nil
		}
		return nil, err
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]PendingTurnOn{}, nil
	}
	if err != nil {
		return nil, err
	}
	if err := checkRegular(info); err != nil {
		return nil, err
	}
	if info.Size() > maxDocumentBytes {
		return nil, errors.New("pending turn-ons exceed size limit")
	}
	data, err := readPin(path)
	if err != nil {
		return nil, err
	}
	if len(data) > maxDocumentBytes {
		return nil, errors.New("pending turn-ons exceed size limit")
	}
	if err := rejectDuplicateKeys(data); err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var pending map[string]PendingTurnOn
	if err := decoder.Decode(&pending); err != nil {
		return nil, err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return nil, errors.New("pending turn-ons have trailing data")
	}
	if pending == nil || len(pending) > 256 {
		return nil, errors.New("invalid pending turn-ons")
	}
	for id, record := range pending {
		if !manifestIDPattern.MatchString(id) || len(record.Selections) == 0 || len(record.Selections) > 2 ||
			record.ExpectedRevision != nil && *record.ExpectedRevision < 0 {
			return nil, fmt.Errorf("invalid pending turn-on for %q", id)
		}
		for _, selection := range record.Selections {
			if selection.Revision <= 0 || !digestPattern.MatchString(selection.Digest) {
				return nil, fmt.Errorf("invalid pending turn-on selection for %q", id)
			}
		}
	}
	return pending, nil
}

func writeTurnOns(root string, pending map[string]PendingTurnOn) error {
	data, err := json.MarshalIndent(pending, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(pendingTurnOnPath(root), append(data, '\n'), false)
}

// PendingTurnOns returns only entries whose selection was published. A record
// written just before an interrupted publication remains inert.
func PendingTurnOns(root string) (map[string]PendingTurnOn, error) {
	pending, err := readTurnOns(root)
	if err != nil || len(pending) == 0 {
		return pending, err
	}
	doc, err := Read(root)
	if err != nil {
		return nil, err
	}
	for id, record := range pending {
		if !record.matches(doc.Plugins[id]) {
			delete(pending, id)
		}
	}
	return pending, nil
}

// ChangePendingTurnOn compares the record under the toolchain lock before
// changing it. The lock is never held across a room API call.
func ChangePendingTurnOn(root, id string, before PendingTurnOn, after *PendingTurnOn) (bool, error) {
	unlock, err := lock(root)
	if err != nil {
		return false, err
	}
	defer unlock()
	pending, err := readTurnOns(root)
	if err != nil {
		return false, err
	}
	doc, err := Read(root)
	if err != nil {
		return false, err
	}
	current, exists := pending[id]
	if !exists || !reflect.DeepEqual(before, current) || !current.matches(doc.Plugins[id]) {
		return false, nil
	}
	if after == nil {
		delete(pending, id)
	} else {
		pending[id] = *after
	}
	return true, writeTurnOns(root, pending)
}

// UpdatePluginSelection journals outstanding first installs before publishing
// their selections under the same toolchain lock.
func UpdatePluginSelection(root, firstTurnOnID string, change func(*Document) error) error {
	return updateSelection(root, func(before, after Document) error {
		var first []string
		if firstTurnOnID != "" {
			first = append(first, firstTurnOnID)
		}
		_, err := prepareTurnOns(root, before, after, first)
		return err
	}, change)
}

func prepareTurnOns(root string, before, after Document, first []string) (restore func() error, err error) {
	if len(first) == 0 && reflect.DeepEqual(before.Plugins, after.Plugins) {
		return nil, nil
	}
	pending, err := readTurnOns(root)
	if err != nil {
		return nil, err
	}
	previous := maps.Clone(pending)
	for id, record := range pending {
		old, selected := before.Plugins[id]
		next, staysSelected := after.Plugins[id]
		switch {
		case selected && staysSelected && record.matches(old):
			if old.Revision != next.Revision {
				record.Selections = []TurnOnSelection{turnOnSelection(old), turnOnSelection(next)}
				pending[id] = record
			}
		default:
			delete(pending, id)
		}
	}
	for _, id := range first {
		if _, selected := before.Plugins[id]; !selected {
			pending[id] = PendingTurnOn{Selections: []TurnOnSelection{turnOnSelection(after.Plugins[id])}}
		}
	}
	if reflect.DeepEqual(previous, pending) {
		return nil, nil
	}
	// Keep the original bytes so a clean rollback restores the file exactly.
	path := pendingTurnOnPath(root)
	original, err := readPin(path)
	absent := errors.Is(err, os.ErrNotExist)
	if err != nil && !absent {
		return nil, err
	}
	restore = func() error {
		if !absent {
			return writeAtomic(path, original, false)
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return syncDir(filepath.Dir(path))
	}
	if err := writeTurnOns(root, pending); err != nil {
		return restore, &PendingTurnOnFileError{Err: err}
	}
	return restore, nil
}
