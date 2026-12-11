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
	return consumeStop(directory, generation, readStopRequest)
}

func consumeStop(directory string, generation Generation, read func(string) (stopRequest, bool)) (bool, error) {
	path := filepath.Join(directory, stopRequestFile)
	claimed := path + ".claimed"
	// Only the lock-owning server consumes requests. Move the current file
	// aside before reading it so cleanup cannot unlink a later publication.
	err := os.Rename(path, claimed)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	var request stopRequest
	var valid bool
	if err == nil {
		request, valid = read(claimed)
	}
	if err := os.Remove(claimed); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	return valid && request.FormatVersion == 1 && request.Equal(generation), nil
}

func readStopRequest(path string) (stopRequest, bool) {
	var request stopRequest
	file, err := openStatus(path)
	if err != nil {
		return request, false
	}
	defer file.Close()
	valid := decodeDocument(file, &request)
	return request, valid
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
