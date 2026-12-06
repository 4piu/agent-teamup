package localruntime

import (
	"fmt"
	"strings"

	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/project"
)

const pipePrefix = `\\.\pipe\teamup-v1-`

func Endpoint(projectID string, _ int) (string, error) {
	if err := identity.Validate(projectID, "prj"); err != nil {
		return "", err
	}
	sid, err := project.CurrentUserSID()
	if err != nil {
		return "", err
	}
	return pipePrefix + sid.String() + "-" + projectID, nil
}

// ManagedLinkPipeName derives the link name from this user's room pipe.
func ManagedLinkPipeName(roomPipe string) (string, error) {
	if err := ValidateSocketPath(roomPipe); err != nil {
		return "", err
	}
	return roomPipe + "-link", nil
}

// ValidateManagedLinkPipeName checks the local user and project in the link name.
func ValidateManagedLinkPipeName(path string) error {
	roomPipe, ok := strings.CutSuffix(path, "-link")
	if !ok {
		return fmt.Errorf("local runtime: invalid managed link pipe name %q", path)
	}
	return ValidateSocketPath(roomPipe)
}

func ValidateEndpoint(projectID string, _ int, path string) error {
	expected, err := Endpoint(projectID, 0)
	if err != nil {
		return err
	}
	if path != expected {
		return fmt.Errorf("local runtime: invalid room pipe name %q", path)
	}
	return nil
}

func ValidateSocketPath(path string) error {
	sid, err := project.CurrentUserSID()
	if err != nil {
		return err
	}
	projectID, ok := strings.CutPrefix(path, pipePrefix+sid.String()+"-")
	if !ok {
		return fmt.Errorf("local runtime: invalid room pipe name %q", path)
	}
	return identity.Validate(projectID, "prj")
}
