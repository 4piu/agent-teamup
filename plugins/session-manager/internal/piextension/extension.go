// Package piextension owns the exact Pi extension source shipped with the
// session-manager candidate. Pi loads this file explicitly; Teamup never edits
// the user's global or project Pi extension configuration.
package piextension

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

const Filename = "teamup-pi-0.87.1.ts"

//go:embed teamup.ts
var source []byte

func SourceSHA256() string { return fmt.Sprintf("%x", sha256.Sum256(source)) }

// Materialize writes the embedded extension to one caller-owned canonical
// directory. An existing file is accepted only when its bytes match exactly.
func Materialize(directory string) (string, error) {
	if !filepath.IsAbs(directory) || filepath.Clean(directory) != directory {
		return "", errors.New("canonical absolute Pi extension directory is required")
	}
	info, err := os.Stat(directory)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return "", errors.New("private existing Pi extension directory is required")
	}
	target := filepath.Join(directory, Filename)
	if existing, readErr := os.ReadFile(target); readErr == nil {
		if !bytes.Equal(existing, source) {
			return "", errors.New("existing Pi extension does not match the embedded candidate")
		}
		return target, nil
	} else if !errors.Is(readErr, os.ErrNotExist) {
		return "", readErr
	}
	temporary, err := os.CreateTemp(directory, ".teamup-pi-*.tmp")
	if err != nil {
		return "", err
	}
	temporaryPath := temporary.Name()
	committed := false
	defer func() {
		_ = temporary.Close()
		if !committed {
			_ = os.Remove(temporaryPath)
		}
	}()
	if err = temporary.Chmod(0o600); err == nil {
		_, err = temporary.Write(source)
	}
	if err == nil {
		err = temporary.Sync()
	}
	if closeErr := temporary.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "", err
	}
	if err = os.Rename(temporaryPath, target); err != nil {
		return "", err
	}
	committed = true
	return target, nil
}
