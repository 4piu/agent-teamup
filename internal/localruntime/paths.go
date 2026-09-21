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
)

const maxUnixSocketPathBytes = 107

// Paths contains all per-project local paths used by runtime primitives.
type Paths struct {
	ProjectID      string
	ConfigDir      string
	DataDir        string
	StateDir       string
	RuntimeDir     string
	LifecycleLock  string
	DescriptorPath string
	SocketPath     string
}

// ResolveUserConfigDir returns the private user-level Teamup configuration
// directory used for state that is not owned by one project, such as the
// plugin registration index.
func ResolveUserConfigDir() (string, error) {
	configBase, err := xdgBase("XDG_CONFIG_HOME", filepath.Join(".config"))
	if err != nil {
		return "", err
	}
	return resolvePrivateUserDirectory(configBase, "config")
}

// ResolveUserDataDir returns the private user-level Teamup data directory.
// User-registry reference checks use it to locate project SQLite databases
// without resolving or creating any one project runtime.
func ResolveUserDataDir() (string, error) {
	dataBase, err := xdgBase("XDG_DATA_HOME", filepath.Join(".local", "share"))
	if err != nil {
		return "", err
	}
	return resolvePrivateUserDirectory(dataBase, "data")
}

// ProjectConfigPath returns the project configuration path without creating or
// validating any directory. Read-only inspection uses this instead of
// ResolvePaths so an absent Teamup setup remains absent.
func ProjectConfigPath(projectID string) (string, error) {
	if err := identity.Validate(projectID, "prj"); err != nil {
		return "", fmt.Errorf("local runtime: invalid project ID: %w", err)
	}
	configBase, err := xdgBase("XDG_CONFIG_HOME", filepath.Join(".config"))
	if err != nil {
		return "", err
	}
	return filepath.Join(configBase, "teamup", "projects", projectID, "config.json"), nil
}

func resolvePrivateUserDirectory(base, kind string) (string, error) {
	if err := os.MkdirAll(base, 0o700); err != nil {
		return "", fmt.Errorf("local runtime: create user %s root: %w", kind, err)
	}
	canonical, err := filepath.EvalSymlinks(base)
	if err != nil {
		return "", fmt.Errorf("local runtime: resolve user %s root: %w", kind, err)
	}
	canonical = filepath.Clean(canonical)
	if err := validateUserConfigChain(canonical, os.Geteuid()); err != nil {
		return "", fmt.Errorf("local runtime: unsafe user %s root: %w", kind, err)
	}
	directory := filepath.Join(canonical, "teamup")
	if err := ensureSecureDirectory(directory, os.Geteuid()); err != nil {
		return "", fmt.Errorf("local runtime: secure user %s directory: %w", kind, err)
	}
	return directory, nil
}

func validateUserConfigChain(path string, euid int) error {
	current := path
	base := true
	for {
		info, err := os.Lstat(current)
		if err != nil {
			return err
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%s is not a real directory", current)
		}
		if base && stat.Uid != uint32(euid) {
			return fmt.Errorf("%s is not owned by effective UID %d", current, euid)
		}
		if info.Mode().Perm()&0o022 != 0 && info.Mode()&os.ModeSticky == 0 {
			return fmt.Errorf("%s permits unsafe group/world writes", current)
		}
		parent := filepath.Dir(current)
		if parent == current {
			return nil
		}
		current = parent
		base = false
	}
}

// ResolvePaths resolves XDG paths and creates the secure runtime directories.
func ResolvePaths(projectID string) (Paths, error) {
	if err := identity.Validate(projectID, "prj"); err != nil {
		return Paths{}, fmt.Errorf("local runtime: invalid project ID: %w", err)
	}

	configBase, err := xdgBase("XDG_CONFIG_HOME", filepath.Join(".config"))
	if err != nil {
		return Paths{}, err
	}
	dataBase, err := xdgBase("XDG_DATA_HOME", filepath.Join(".local", "share"))
	if err != nil {
		return Paths{}, err
	}
	stateBase, err := xdgBase("XDG_STATE_HOME", filepath.Join(".local", "state"))
	if err != nil {
		return Paths{}, err
	}

	euid := os.Geteuid()
	runtimeBase := os.Getenv("XDG_RUNTIME_DIR")
	if !filepath.IsAbs(runtimeBase) || validateSecureDirectory(runtimeBase, euid) != nil {
		if err := validateStickyTemporaryDirectory("/tmp"); err != nil {
			return Paths{}, err
		}
		runtimeBase = "/tmp/teamup-runtime-" + strconv.Itoa(euid)
		if err := ensureSecureDirectory(runtimeBase, euid); err != nil {
			return Paths{}, fmt.Errorf("local runtime: secure fallback root: %w", err)
		}
	}

	teamupRuntime := filepath.Join(runtimeBase, "teamup")
	if err := ensureSecureDirectory(teamupRuntime, euid); err != nil {
		return Paths{}, fmt.Errorf("local runtime: secure Teamup directory: %w", err)
	}
	projectRuntime := filepath.Join(teamupRuntime, projectID)
	if err := ensureSecureDirectory(projectRuntime, euid); err != nil {
		return Paths{}, fmt.Errorf("local runtime: secure project directory: %w", err)
	}

	paths := Paths{
		ProjectID:      projectID,
		ConfigDir:      filepath.Join(configBase, "teamup", "projects", projectID),
		DataDir:        filepath.Join(dataBase, "teamup", "projects", projectID),
		StateDir:       filepath.Join(stateBase, "teamup", "projects", projectID),
		RuntimeDir:     projectRuntime,
		LifecycleLock:  filepath.Join(projectRuntime, "lifecycle.lock"),
		DescriptorPath: filepath.Join(projectRuntime, "runtime.json"),
		SocketPath:     filepath.Join(projectRuntime, "server.sock"),
	}
	if err := ValidateSocketPath(paths.SocketPath); err != nil {
		return Paths{}, err
	}
	return paths, nil
}

func xdgBase(variable, fallback string) (string, error) {
	if configured := os.Getenv(variable); filepath.IsAbs(configured) {
		return filepath.Clean(configured), nil
	}
	home := os.Getenv("HOME")
	if !filepath.IsAbs(home) {
		return "", fmt.Errorf("local runtime: HOME must be absolute when %s is unset or relative", variable)
	}
	return filepath.Join(filepath.Clean(home), fallback), nil
}

// ValidateSocketPath verifies a pathname Unix socket fits Linux sockaddr_un.
func ValidateSocketPath(path string) error {
	if !filepath.IsAbs(path) {
		return errors.New("local runtime: Unix socket path must be absolute")
	}
	if strings.IndexByte(path, 0) >= 0 {
		return errors.New("local runtime: Unix socket path contains NUL")
	}
	if len(path) > maxUnixSocketPathBytes {
		return fmt.Errorf("local runtime: Unix socket path is %d bytes; maximum is %d", len(path), maxUnixSocketPathBytes)
	}
	return nil
}

func validateStickyTemporaryDirectory(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("local runtime: inspect temporary directory: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return errors.New("local runtime: /tmp is not a real directory")
	}
	if info.Mode()&os.ModeSticky == 0 {
		return errors.New("local runtime: /tmp is not sticky")
	}
	return nil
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
