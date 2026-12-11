package logrotate

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/4piu/agent-teamup/internal/project"
)

// A zero-byte fence is in run/, not the retained log tree. Member IDs are never
// revived; rejoining creates a new ID. It prevents a retiring process from
// recreating its log after the committed dismissal removes it.
func MemberEnabled(root, id string) bool {
	_, err := os.Lstat(filepath.Join(root, ".teamup", "run", "dismissed-connector-logs", id))
	return os.IsNotExist(err)
}
func RemoveMember(root, id string, warnings interface{ Write([]byte) (int, error) }) {
	if !strings.HasPrefix(id, "mem_") || strings.ContainsAny(id, "/\\") {
		return
	}
	dir := filepath.Join(root, ".teamup", "run", "dismissed-connector-logs")
	if err := project.MakePrivateDirectoryTree(dir); err != nil {
		fmt.Fprintf(warnings, "Couldn't remove %s: %v.\n", id, err)
		return
	}
	fence := filepath.Join(dir, id)
	file, err := project.CreatePrivateFile(fence)
	if err == nil {
		err = file.Close()
	}
	if err != nil && !errors.Is(err, os.ErrExist) {
		fmt.Fprintf(warnings, "Couldn't remove %s: %v.\n", id, err)
		return
	}
	directory := filepath.Join(root, ".teamup", "logs", "connectors")
	entries, err := os.ReadDir(directory)
	if os.IsNotExist(err) {
		return
	}
	if err != nil {
		fmt.Fprintf(warnings, "Couldn't remove %s: %v.\n", directory, err)
		return
	}
	base := id + ".log"
	for _, entry := range entries {
		name := entry.Name()
		original, rotated := IsRotation(name)
		if name != base && (!rotated || original != base) {
			continue
		}
		path := filepath.Join(directory, name)
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			fmt.Fprintf(warnings, "Couldn't remove %s: %v.\n", path, err)
		}
	}
}
