package project

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/4piu/agent-teamup/internal/identity"
)

const (
	bindingFormatVersion = 1
	maxBindingBytes      = 4096
)

// Binding is the complete v1 project binding document.
type Binding struct {
	FormatVersion int    `json:"format_version"`
	ProjectID     string `json:"project_id"`
	Protected     bool   `json:"protected,omitempty"`
}

// DecodeBinding decodes exactly one strict v1 binding object.
func DecodeBinding(reader io.Reader) (Binding, error) {
	if reader == nil {
		return Binding{}, errors.New("nil binding reader")
	}
	data, err := io.ReadAll(io.LimitReader(reader, maxBindingBytes+1))
	if err != nil {
		return Binding{}, fmt.Errorf("read binding: %w", err)
	}
	if len(data) > maxBindingBytes {
		return Binding{}, errors.New("binding exceeds size limit")
	}

	decoder := json.NewDecoder(bytes.NewReader(data))
	opening, err := decoder.Token()
	if err != nil {
		return Binding{}, fmt.Errorf("decode object: %w", err)
	}
	if delimiter, ok := opening.(json.Delim); !ok || delimiter != '{' {
		return Binding{}, errors.New("binding must be a JSON object")
	}

	var binding Binding
	seen := make(map[string]struct{}, 3)
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return Binding{}, fmt.Errorf("decode field name: %w", err)
		}
		name, ok := token.(string)
		if !ok {
			return Binding{}, errors.New("binding field name is not a string")
		}
		if _, duplicate := seen[name]; duplicate {
			return Binding{}, fmt.Errorf("duplicate field %q", name)
		}
		seen[name] = struct{}{}

		switch name {
		case "format_version":
			if err := decoder.Decode(&binding.FormatVersion); err != nil {
				return Binding{}, fmt.Errorf("decode format_version: %w", err)
			}
		case "project_id":
			if err := decoder.Decode(&binding.ProjectID); err != nil {
				return Binding{}, fmt.Errorf("decode project_id: %w", err)
			}
		case "protected":
			if err := decoder.Decode(&binding.Protected); err != nil {
				return Binding{}, fmt.Errorf("decode protected: %w", err)
			}
		default:
			return Binding{}, fmt.Errorf("unknown field %q", name)
		}
	}
	closing, err := decoder.Token()
	if err != nil {
		return Binding{}, fmt.Errorf("close object: %w", err)
	}
	if delimiter, ok := closing.(json.Delim); !ok || delimiter != '}' {
		return Binding{}, errors.New("binding object is not closed")
	}

	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		if err == nil {
			return Binding{}, errors.New("trailing JSON value")
		}
		return Binding{}, fmt.Errorf("trailing data: %w", err)
	}

	if _, ok := seen["format_version"]; !ok {
		return Binding{}, errors.New("missing field \"format_version\"")
	}
	if _, ok := seen["project_id"]; !ok {
		return Binding{}, errors.New("missing field \"project_id\"")
	}
	if binding.FormatVersion != bindingFormatVersion {
		return Binding{}, fmt.Errorf("unsupported format_version %d", binding.FormatVersion)
	}
	if err := identity.Validate(binding.ProjectID, "prj"); err != nil {
		return Binding{}, fmt.Errorf("project_id: %w", err)
	}
	return binding, nil
}

// SetProtected atomically changes only the optional protection bit.
func SetProtected(path string, protected bool) error {
	binding, err := ReadBinding(path)
	if err != nil {
		return err
	}
	binding.Protected = protected
	data, err := encodeBinding(binding)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".project-")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}

// ReadBinding reads a strict binding from a regular, non-symlink file.
func ReadBinding(path string) (Binding, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return Binding{}, &InvalidError{Path: path, Err: err}
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return Binding{}, &InvalidError{Path: path, Err: errors.New("binding file is a symlink")}
	}
	if !info.Mode().IsRegular() {
		return Binding{}, &InvalidError{Path: path, Err: errors.New("binding is not a regular file")}
	}
	if err := validateBindingMetadata(info); err != nil {
		return Binding{}, &InvalidError{Path: path, Err: err}
	}
	if info.Size() > maxBindingBytes {
		return Binding{}, &InvalidError{Path: path, Err: errors.New("binding exceeds size limit")}
	}

	file, err := os.Open(path)
	if err != nil {
		return Binding{}, &InvalidError{Path: path, Err: err}
	}
	defer file.Close()

	openedInfo, err := file.Stat()
	if err != nil {
		return Binding{}, &InvalidError{Path: path, Err: err}
	}
	if !openedInfo.Mode().IsRegular() || !os.SameFile(info, openedInfo) {
		return Binding{}, &InvalidError{Path: path, Err: errors.New("binding changed while opening")}
	}
	if err := validateBindingMetadata(openedInfo); err != nil {
		return Binding{}, &InvalidError{Path: path, Err: err}
	}

	binding, err := DecodeBinding(file)
	if err != nil {
		return Binding{}, &InvalidError{Path: path, Err: err}
	}
	return binding, nil
}

func validateBindingMetadata(info fs.FileInfo) error {
	if info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("binding permissions %04o expose it to group or other users", info.Mode().Perm())
	}
	if err := validateBindingOwner(info); err != nil {
		return err
	}
	return nil
}

func encodeBinding(binding Binding) ([]byte, error) {
	if binding.FormatVersion != bindingFormatVersion {
		return nil, fmt.Errorf("unsupported format_version %d", binding.FormatVersion)
	}
	if err := identity.Validate(binding.ProjectID, "prj"); err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(binding)
	if err != nil {
		return nil, err
	}
	return append(encoded, '\n'), nil
}

func readBindingIfExists(path string) (Binding, bool, error) {
	_, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Binding{}, false, nil
	}
	if err != nil {
		return Binding{}, false, &InvalidError{Path: path, Err: err}
	}
	binding, err := ReadBinding(path)
	if err != nil {
		return Binding{}, false, err
	}
	return binding, true, nil
}

func bindingBytesEqual(left, right Binding) bool {
	leftBytes, leftErr := encodeBinding(left)
	rightBytes, rightErr := encodeBinding(right)
	return leftErr == nil && rightErr == nil && bytes.Equal(leftBytes, rightBytes)
}
