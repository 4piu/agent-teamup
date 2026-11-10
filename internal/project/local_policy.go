package project

import "path/filepath"

// LocalPolicy is the project identity and installation policy needed by the room.
type LocalPolicy struct {
	ProjectID string
	Protected bool
}

// ReadLocalPolicy reads the exact project's current policy using the strict
// project-file reader, including its ownership, mode and symlink checks.
func ReadLocalPolicy(root string) (LocalPolicy, error) {
	document, err := ReadBinding(filepath.Join(root, ".teamup", "project.json"))
	if err != nil {
		return LocalPolicy{}, err
	}
	return LocalPolicy{ProjectID: document.ProjectID, Protected: document.Protected}, nil
}
