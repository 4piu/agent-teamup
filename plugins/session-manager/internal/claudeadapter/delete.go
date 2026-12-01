package claudeadapter

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/google/uuid"
)

func (a *Adapter) DeleteSession(ctx context.Context, s adapter.Subject) error {
	return a.DeleteSessionInFolder(ctx, s, a.Project)
}

// DeleteSessionInFolder uses the host's stored worker folder, even when the
// adapter was recreated after a restart and has never launched the worker.
func (a *Adapter) DeleteSessionInFolder(ctx context.Context, s adapter.Subject, folder string) error {
	id, err := uuid.Parse(s.Value)
	if err != nil || id.String() != s.Value || s.Namespace != Namespace {
		return ErrConversationUnavailable
	}
	// Stop only releases native after Done has confirmed the process exited.
	if a.native != nil {
		return errors.New("Claude Code must be stopped before deleting its conversation")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	projects, err := os.OpenRoot(filepath.Join(a.ConfigDir, "projects"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer projects.Close()

	name := s.Value + ".jsonl"
	dir, err := findDeleteFolder(ctx, projects, folderSlug(folder), name)
	if err != nil {
		return err
	}
	transcript := filepath.Join(dir, name)
	if err := checkTranscript(projects, transcript); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Keep the transcript as a lookup anchor until its sub-transcripts are
	// gone, including when a failed remove is resumed on reconnect.
	children := filepath.Join(dir, s.Value)
	info, err := projects.Lstat(children)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return err
	case info.IsDir():
		if err := projects.RemoveAll(children); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	if err := projects.Remove(transcript); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// Like History, prefer the worker's project, then the first matching
// transcript in project-name order. Keep the preferred folder when only its
// sub-transcripts may remain. ReadDir lets lookup I/O errors reach the host.
func findDeleteFolder(ctx context.Context, projects *os.Root, preferred, name string) (string, error) {
	err := checkTranscript(projects, filepath.Join(preferred, name))
	if !errors.Is(err, fs.ErrNotExist) {
		return preferred, err
	}
	entries, err := fs.ReadDir(projects.FS(), ".")
	if err != nil {
		return "", err
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if entry.Name() == preferred || !entry.IsDir() {
			continue
		}
		err := checkTranscript(projects, filepath.Join(entry.Name(), name))
		if !errors.Is(err, fs.ErrNotExist) {
			return entry.Name(), err
		}
	}
	return preferred, nil
}

func checkTranscript(projects *os.Root, name string) error {
	info, err := projects.Lstat(name)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return &os.PathError{Op: "delete Claude transcript", Path: filepath.Join(projects.Name(), name), Err: fmt.Errorf("expected a regular file, found %s", info.Mode().Type())}
	}
	return nil
}
