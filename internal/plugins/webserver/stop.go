package webserver

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/4piu/agent-teamup/internal/project"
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

func consumeStop(directory string, generation Generation, read func(string) (stopRequest, bool, error)) (bool, error) {
	path := filepath.Join(directory, stopRequestFile)
	claimed := path + ".claimed"
	// Only the lock-owning server consumes requests. Move the current file
	// aside before reading it so cleanup cannot unlink a later publication.
	// An unfinished claim must be retried before it can be replaced.
	info, err := os.Lstat(claimed)
	if errors.Is(err, os.ErrNotExist) {
		if err := os.Rename(path, claimed); errors.Is(err, os.ErrNotExist) {
			return false, nil
		} else if err != nil {
			return false, err
		}
		info, err = os.Lstat(claimed)
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	var matches bool
	if info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		request, valid, err := read(claimed)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
		matches = err == nil && valid && request.FormatVersion == 1 && request.Equal(generation)
	}
	if err := removeStopClaim(claimed, info.IsDir()); err != nil {
		return false, err
	}
	return matches, nil
}

func removeStopClaim(path string, directory bool) error {
	err := os.Remove(path)
	if err == nil || errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if !directory || !directoryNotEmpty(err) {
		return err
	}
	// Preserve unknown files inside an invalid directory while clearing the claim.
	parent, err := project.CreatePrivateTempDirectory(filepath.Dir(path), ".discarded-stop-")
	if err != nil {
		return err
	}
	if err := os.Rename(path, filepath.Join(parent, filepath.Base(path))); err != nil {
		_ = os.Remove(parent)
		return err
	}
	return nil
}

func readStopRequest(path string) (stopRequest, bool, error) {
	var request stopRequest
	file, err := openStatus(path)
	if err != nil {
		return request, false, err
	}
	valid, err := decodeDocument(file, &request)
	return request, valid, errors.Join(err, file.Close())
}

func WriteStatus(directory string, document Document) error {
	return writeDocument(filepath.Join(directory, StatusFile), document)
}

func decodeDocument(file *os.File, target any) (bool, error) {
	info, err := file.Stat()
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxStatusSize {
		return false, nil
	}
	raw, err := io.ReadAll(io.LimitReader(file, maxStatusSize+1))
	if err != nil {
		return false, err
	}
	if len(raw) > maxStatusSize {
		return false, nil
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	return decoder.Decode(target) == nil && decoder.Decode(new(any)) == io.EOF, nil
}

func writeDocument(path string, document any) error {
	data, err := json.Marshal(document)
	if err != nil {
		return err
	}
	file, err := project.CreatePrivateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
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
