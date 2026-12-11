// Package localruntime provides OS primitives for coordinating one local
// Teamup runtime per project. It does not start or serve a runtime itself.
package localruntime

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/project"
)

// Paths contains all per-project local paths used by runtime primitives.
type Paths struct {
	ProjectID   string
	ProjectRoot string
	ConfigDir   string
	// SettingsDir is the configuration folder, .teamup/config/.
	SettingsDir     string
	DataDir         string
	StateDir        string
	RuntimeDir      string
	AcquisitionLock string
	LifecycleLock   string
	DescriptorPath  string
	SocketPath      string
}

// ProjectSettingsDir returns a validated project's configuration folder,
// .teamup/config/, without creating state.
func ProjectSettingsDir(projectRoot, projectID string) (string, error) {
	root, err := validateProjectRoot(projectRoot, projectID)
	if err != nil {
		return "", err
	}
	return filepath.Join(root, ".teamup", "config"), nil
}

// AttachmentsDir is where a project's attachment files live: in its data
// directory, beside the room database. A file is named by its attachment ID.
func AttachmentsDir(projectRoot string) string {
	return filepath.Join(projectRoot, ".teamup", "data", "attachments")
}

// ResolvePaths validates the project binding and creates project-local state.
func ResolvePaths(projectRoot, projectID string) (Paths, error) {
	return resolvePaths(projectRoot, projectID, true)
}

func resolvePaths(projectRoot, projectID string, createState bool) (Paths, error) {
	root, err := validateProjectRoot(projectRoot, projectID)
	if err != nil {
		return Paths{}, err
	}
	teamup := filepath.Join(root, ".teamup")
	euid := os.Geteuid()
	if err := prepareProjectDirectories(teamup, euid, createState); err != nil {
		return Paths{}, err
	}
	lockDir, err := PrepareProjectLocks(root, projectID)
	if err != nil {
		return Paths{}, err
	}
	endpoint, err := Endpoint(projectID, euid)
	if err != nil {
		return Paths{}, err
	}
	return Paths{
		ProjectID: projectID, ProjectRoot: root,
		ConfigDir: teamup, SettingsDir: filepath.Join(teamup, "config"), DataDir: filepath.Join(teamup, "data"),
		StateDir: filepath.Join(teamup, "logs"), RuntimeDir: filepath.Join(teamup, "run"),
		AcquisitionLock: filepath.Join(lockDir, "acquisition.lock"),
		LifecycleLock:   filepath.Join(lockDir, "lifecycle.lock"),
		DescriptorPath:  filepath.Join(teamup, "run", "runtime.json"), SocketPath: endpoint,
	}, nil
}

func prepareProjectDirectories(teamup string, euid int, createState bool) error {
	check := ensureSecureDirectory
	if !createState {
		check = validateSecureDirectory
	}
	checkPrograms := project.CheckDirectory
	if createState {
		checkPrograms = project.MakePrivateDirectoryIfAbsent
	}
	for _, directory := range []string{filepath.Join(teamup, "programs"), filepath.Join(teamup, "programs", "plugins")} {
		err := checkPrograms(directory)
		if err != nil && (createState || !errors.Is(err, os.ErrNotExist)) {
			return fmt.Errorf("local runtime: project programs directory %q: %w", directory, err)
		}
	}
	for _, directory := range []string{
		filepath.Join(teamup, "config"),
		filepath.Join(teamup, "data"),
		filepath.Join(teamup, "data", "plugins"),
		filepath.Join(teamup, "programs", "core"),
		filepath.Join(teamup, "logs"),
		filepath.Join(teamup, "run"),
		filepath.Join(teamup, "run", "exchange"),
	} {
		err := check(directory, euid)
		if !createState && errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("local runtime: secure project directory %q: %w", directory, err)
		}
	}
	return nil
}

func validateProjectRoot(projectRoot, projectID string) (string, error) {
	if err := identity.Validate(projectID, "prj"); err != nil {
		return "", fmt.Errorf("local runtime: invalid project ID: %w", err)
	}
	if projectRoot == "" || !filepath.IsAbs(projectRoot) || filepath.Clean(projectRoot) != projectRoot {
		return "", errors.New("local runtime: project root must be canonical and absolute")
	}
	canonical, err := filepath.EvalSymlinks(projectRoot)
	if err != nil {
		return "", fmt.Errorf("local runtime: project root is not canonical: %w", err)
	}
	if canonical != projectRoot {
		return "", errors.New("local runtime: project root is not canonical")
	}
	info, err := os.Stat(projectRoot)
	if err != nil {
		return "", fmt.Errorf("local runtime: inspect project root: %w", err)
	}
	if !info.IsDir() {
		return "", errors.New("local runtime: project root is not a directory")
	}
	teamup := filepath.Join(projectRoot, ".teamup")
	if err := project.CheckDirectory(teamup); err != nil {
		return "", fmt.Errorf("local runtime: unsafe project state directory: %w", err)
	}
	binding, err := project.ReadBinding(filepath.Join(teamup, "project.json"))
	if err != nil {
		return "", fmt.Errorf("local runtime: read project binding: %w", err)
	}
	if binding.ProjectID != projectID {
		return "", errors.New("local runtime: project binding ID does not match selected project")
	}
	return projectRoot, nil
}
