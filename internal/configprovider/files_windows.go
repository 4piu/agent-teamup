package configprovider

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/4piu/agent-teamup/internal/project"
	"golang.org/x/sys/windows"
)

func ensureRoot(path string) error { return project.MakePrivateDirectory(path) }

func readChecked(root, name string) ([]byte, bool, error) {
	full := filepath.Join(root, filepath.FromSlash(name))
	file, err := project.OpenPrivatePath(full, windows.GENERIC_READ, windows.OPEN_EXISTING, false)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("cannot be opened: %w", err)
	}
	defer file.Close()
	limit := fileLimit(name)
	data, err := io.ReadAll(io.LimitReader(file, int64(limit)+1))
	if err != nil {
		return nil, false, fmt.Errorf("cannot be read: %w", err)
	}
	if len(data) > limit {
		return nil, false, fmt.Errorf("is larger than %d bytes", limit)
	}
	return data, true, nil
}

func syncDir(string) error { return nil }
