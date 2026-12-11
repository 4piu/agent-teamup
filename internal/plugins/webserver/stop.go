package webserver

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"
)

const stopRequestFile = "stop-request.json"

type Generation struct {
	PID       int       `json:"pid"`
	StartedAt time.Time `json:"started_at"`
}

func (document Document) Generation() Generation {
	return Generation{PID: document.PID, StartedAt: document.StartedAt}
}

func (generation Generation) Equal(other Generation) bool {
	return generation.PID == other.PID && generation.StartedAt.Equal(other.StartedAt)
}

type stopRequest struct {
	FormatVersion int `json:"format_version"`
	Generation
}

func RequestStop(directory string, generation Generation) error {
	return writeDocument(filepath.Join(directory, stopRequestFile), stopRequest{FormatVersion: 1, Generation: generation})
}

// ConsumeStop removes a matching, stale, or invalid request. Only a request
// naming this server's generation can stop it.
func ConsumeStop(directory string, generation Generation) (bool, error) {
	path := filepath.Join(directory, stopRequestFile)
	file, err := openStatus(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	var request stopRequest
	var valid bool
	if err == nil {
		valid = decodeDocument(file, &request)
		_ = file.Close()
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	return valid && request.FormatVersion == 1 && request.Equal(generation), nil
}

func WriteStatus(directory string, document Document) error {
	return writeDocument(filepath.Join(directory, StatusFile), document)
}

func decodeDocument(file *os.File, target any) bool {
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxStatusSize {
		return false
	}
	raw, err := io.ReadAll(io.LimitReader(file, maxStatusSize+1))
	if err != nil || len(raw) > maxStatusSize {
		return false
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	return decoder.Decode(target) == nil && decoder.Decode(new(any)) == io.EOF
}

func writeDocument(path string, document any) error {
	data, err := json.Marshal(document)
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err = file.Write(append(data, '\n')); err == nil {
		err = file.Sync()
	}
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}
