//go:build linux || darwin

package codex

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"syscall"
)

const attachDescriptorFormatVersion = 1

var (
	attachBindingPattern    = regexp.MustCompile(`^bnd_[0-9a-f]{32}$`)
	attachGenerationPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

// AttachDescriptor is a private, live-only route from one binding to the
// manager-owned Codex App Server. It contains no native conversation ID or
// provider credential.
type AttachDescriptor struct {
	FormatVersion int    `json:"format_version"`
	BindingID     string `json:"binding_id"`
	Generation    string `json:"generation"`
	ManagerPID    int    `json:"manager_pid"`
	SocketPath    string `json:"socket_path"`
	SocketDevice  uint64 `json:"socket_device"`
	SocketInode   uint64 `json:"socket_inode"`
	CodexBinary   string `json:"codex_binary"`
	CodexVersion  string `json:"codex_version"`
	Workspace     string `json:"workspace"`
}

// AttachRegistry stores only ephemeral descriptors next to the configured
// manager state path. The state database itself remains the durable authority.
type AttachRegistry struct {
	root string
}

type AttachLease struct {
	path       string
	generation string
	closeOnce  sync.Once
	closeErr   error
}

func NewAttachRegistry(statePath string) (*AttachRegistry, error) {
	if statePath == "" || !filepath.IsAbs(statePath) || filepath.Clean(statePath) != statePath {
		return nil, errors.New("canonical absolute manager state path is required")
	}
	return &AttachRegistry{root: statePath + ".runtime"}, nil
}

func (registry *AttachRegistry) Publish(bindingID, socketPath, codexBinary, codexVersion, workspace string, processDone <-chan struct{}) (*AttachLease, error) {
	if registry == nil || !attachBindingPattern.MatchString(bindingID) || processDone == nil {
		return nil, errors.New("binding identity and process lifetime are required")
	}
	if err := validatePrivateUnixSocket(socketPath); err != nil {
		return nil, err
	}
	if err := validateAttachExecutable(codexBinary); err != nil {
		return nil, err
	}
	if validateCanonicalDirectory(workspace) != nil {
		return nil, errors.New("canonical workspace is required")
	}
	if err := registry.ensureRoot(); err != nil {
		return nil, err
	}
	generation, err := newAttachGeneration()
	if err != nil {
		return nil, err
	}
	device, inode, err := unixIdentity(socketPath)
	if err != nil {
		return nil, err
	}
	descriptor := AttachDescriptor{
		FormatVersion: attachDescriptorFormatVersion, BindingID: bindingID, Generation: generation,
		ManagerPID: os.Getpid(), SocketPath: socketPath, SocketDevice: device, SocketInode: inode,
		CodexBinary: codexBinary, CodexVersion: codexVersion, Workspace: workspace,
	}
	path := registry.descriptorPath(bindingID)
	if existing, loadErr := loadAttachDescriptorFile(path, true); loadErr == nil && existing.Generation != generation {
		return nil, errors.New("a live attach descriptor already exists for the binding")
	} else if loadErr != nil && !errors.Is(loadErr, os.ErrNotExist) {
		if removeErr := os.Remove(path); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			return nil, errors.New("replace stale attach descriptor")
		}
	}
	if err = writeAttachDescriptor(path, descriptor); err != nil {
		return nil, err
	}
	lease := &AttachLease{path: path, generation: generation}
	go func() {
		<-processDone
		_ = lease.Close()
	}()
	return lease, nil
}

func (registry *AttachRegistry) Load(bindingID string) (AttachDescriptor, error) {
	if registry == nil || !attachBindingPattern.MatchString(bindingID) {
		return AttachDescriptor{}, errors.New("valid binding identity is required")
	}
	if err := registry.validateRoot(); err != nil {
		return AttachDescriptor{}, err
	}
	return loadAttachDescriptorFile(registry.descriptorPath(bindingID), true)
}

func (registry *AttachRegistry) descriptorPath(bindingID string) string {
	return filepath.Join(registry.root, bindingID+".json")
}

func (registry *AttachRegistry) ensureRoot() error {
	if err := os.Mkdir(registry.root, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return errors.New("create private attach registry")
	}
	return registry.validateRoot()
}

func (registry *AttachRegistry) validateRoot() error {
	resolved, err := filepath.EvalSymlinks(registry.root)
	if err != nil || resolved != registry.root {
		return errors.New("attach registry must be canonical")
	}
	info, err := os.Lstat(registry.root)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm()&0o077 != 0 || !ownedByCurrentUser(info) {
		return errors.New("attach registry must be a private same-user directory")
	}
	return nil
}

func (lease *AttachLease) Close() error {
	if lease == nil {
		return nil
	}
	lease.closeOnce.Do(func() {
		descriptor, err := readAttachDescriptorFile(lease.path)
		if errors.Is(err, os.ErrNotExist) {
			return
		}
		if err != nil {
			lease.closeErr = err
			return
		}
		if descriptor.Generation != lease.generation {
			return
		}
		if err = os.Remove(lease.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			lease.closeErr = err
		}
	})
	return lease.closeErr
}

func writeAttachDescriptor(path string, descriptor AttachDescriptor) error {
	data, err := json.Marshal(descriptor)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	temporary, err := os.CreateTemp(filepath.Dir(path), ".attach-*")
	if err != nil {
		return errors.New("create temporary attach descriptor")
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
		_, err = temporary.Write(data)
	}
	if err == nil {
		err = temporary.Sync()
	}
	if closeErr := temporary.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return errors.New("write attach descriptor")
	}
	if err = os.Rename(temporaryPath, path); err != nil {
		return errors.New("publish attach descriptor")
	}
	committed = true
	return nil
}

func loadAttachDescriptorFile(path string, validateLive bool) (AttachDescriptor, error) {
	descriptor, err := readAttachDescriptorFile(path)
	if err != nil {
		return AttachDescriptor{}, err
	}
	if descriptor.ManagerPID <= 1 || validateAttachExecutable(descriptor.CodexBinary) != nil ||
		validateCanonicalDirectory(descriptor.Workspace) != nil {
		return AttachDescriptor{}, errors.New("attach descriptor is invalid")
	}
	if !validateLive {
		return descriptor, nil
	}
	if err = syscall.Kill(descriptor.ManagerPID, 0); err != nil {
		return AttachDescriptor{}, errors.New("attach descriptor manager is not live")
	}
	if err = validatePrivateUnixSocket(descriptor.SocketPath); err != nil {
		return AttachDescriptor{}, err
	}
	device, inode, err := unixIdentity(descriptor.SocketPath)
	if err != nil || device != descriptor.SocketDevice || inode != descriptor.SocketInode {
		return AttachDescriptor{}, errors.New("attach descriptor socket identity changed")
	}
	return descriptor, nil
}

func readAttachDescriptorFile(path string) (AttachDescriptor, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return AttachDescriptor{}, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 || !ownedByCurrentUser(info) {
		return AttachDescriptor{}, errors.New("attach descriptor must be a private same-user regular file")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return AttachDescriptor{}, err
	}
	if len(data) == 0 || len(data) > 16<<10 {
		return AttachDescriptor{}, errors.New("attach descriptor has an invalid size")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var descriptor AttachDescriptor
	if err = decoder.Decode(&descriptor); err != nil {
		return AttachDescriptor{}, errors.New("decode attach descriptor")
	}
	var trailing any
	if err = decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return AttachDescriptor{}, errors.New("attach descriptor has trailing data")
	}
	if descriptor.FormatVersion != attachDescriptorFormatVersion || !attachBindingPattern.MatchString(descriptor.BindingID) ||
		!attachGenerationPattern.MatchString(descriptor.Generation) {
		return AttachDescriptor{}, errors.New("attach descriptor is invalid")
	}
	if filepath.Base(path) != descriptor.BindingID+".json" {
		return AttachDescriptor{}, errors.New("attach descriptor binding does not match its path")
	}
	return descriptor, nil
}

func validateAttachExecutable(path string) error {
	if path == "" || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return errors.New("Codex executable must be canonical and absolute")
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return errors.New("Codex executable must be an executable regular file")
	}
	return nil
}

func unixIdentity(path string) (uint64, uint64, error) {
	// Codex may expose a private Unix socket through a private symlink. Pin
	// the socket itself, not the symlink inode, so retargeting is detected.
	info, err := os.Stat(path)
	if err != nil {
		return 0, 0, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, fmt.Errorf("Unix identity is unavailable")
	}
	return uint64(stat.Dev), stat.Ino, nil
}

func newAttachGeneration() (string, error) {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(value[:]), nil
}
