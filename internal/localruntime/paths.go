//go:build linux

// Package localruntime provides Linux primitives for coordinating one local
// Teamup runtime per project. It does not start or serve a runtime itself.
package localruntime

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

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

// ProjectConfigPath returns a validated project's config path without creating state.
func ProjectConfigPath(projectRoot, projectID string) (string, error) {
	root, err := validateProjectRoot(projectRoot, projectID)
	if err != nil {
		return "", err
	}
	return filepath.Join(root, ".teamup", "config.json"), nil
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
	root, err := validateProjectRoot(projectRoot, projectID)
	if err != nil {
		return Paths{}, err
	}
	teamup := filepath.Join(root, ".teamup")
	euid := os.Geteuid()
	for _, directory := range []string{teamup, filepath.Join(teamup, "data"), filepath.Join(teamup, "logs"), filepath.Join(teamup, "run"), filepath.Join(teamup, "exchange")} {
		if err := ensureSecureDirectory(directory, euid); err != nil {
			return Paths{}, fmt.Errorf("local runtime: secure project directory %q: %w", directory, err)
		}
	}
	endpoint, err := AbstractEndpoint(projectID, euid)
	if err != nil {
		return Paths{}, err
	}
	return Paths{
		ProjectID: projectID, ProjectRoot: root,
		ConfigDir: teamup, SettingsDir: filepath.Join(teamup, "config"), DataDir: filepath.Join(teamup, "data"),
		StateDir: filepath.Join(teamup, "logs"), RuntimeDir: filepath.Join(teamup, "run"),
		AcquisitionLock: filepath.Join(teamup, "run", "acquisition.lock"),
		LifecycleLock:   filepath.Join(teamup, "run", "lifecycle.lock"),
		DescriptorPath:  filepath.Join(teamup, "run", "runtime.json"), SocketPath: endpoint,
	}, nil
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
	if err := validateSecureDirectory(teamup, os.Geteuid()); err != nil {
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

// ValidateSocketPath verifies a Linux abstract endpoint (wire name retained).
func ValidateSocketPath(path string) error {
	const prefix = "@teamup-v1-u"
	rest, ok := strings.CutPrefix(path, prefix)
	if !ok {
		return errors.New("local runtime: invalid abstract Unix socket address")
	}
	uidText, projectID, ok := strings.Cut(rest, "-")
	if !ok {
		return errors.New("local runtime: invalid abstract Unix socket address")
	}
	uid, err := strconv.Atoi(uidText)
	if err != nil {
		return fmt.Errorf("local runtime: invalid endpoint UID: %w", err)
	}
	if uid != os.Geteuid() {
		return errors.New("local runtime: abstract endpoint UID does not match effective UID")
	}
	return ValidateAbstractEndpoint(projectID, uid, path)
}

func ensureSecureDirectory(path string, euid int) error {
	created := false
	err := os.Mkdir(path, 0o700)
	if err == nil {
		created = true
	} else if !errors.Is(err, os.ErrExist) {
		return err
	}

	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer syscall.Close(fd)
	if created {
		if err := syscall.Fchmod(fd, 0o700); err != nil {
			return err
		}
	}
	var stat syscall.Stat_t
	if err := syscall.Fstat(fd, &stat); err != nil {
		return err
	}
	return validateSecureStat(path, &stat, euid)
}

func validateSecureDirectory(path string, euid int) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return errors.New("not a real directory")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return errors.New("cannot determine directory ownership")
	}
	return validateSecureStat(path, stat, euid)
}

func validateSecureStat(path string, stat *syscall.Stat_t, euid int) error {
	if stat.Uid != uint32(euid) {
		return fmt.Errorf("%s is not owned by effective UID %d", path, euid)
	}
	if stat.Mode&syscall.S_IFMT != syscall.S_IFDIR {
		return fmt.Errorf("%s is not a directory", path)
	}
	if stat.Mode&0o777 != 0o700 {
		return fmt.Errorf("%s mode is %04o, want 0700", path, stat.Mode&0o777)
	}
	return nil
}
