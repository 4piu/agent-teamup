//go:build linux || darwin

package localruntime

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// DefaultReadinessTimeout is the core-local startup budget. R1 activation
// orchestration uses this while holding LifecycleLock through its health probe.
const DefaultReadinessTimeout = 10 * time.Second

// Activator is the sole descriptor publisher. It remains valid only while its
// lifecycle lock is held.
type Activator struct {
	paths Paths
	lock  *LifecycleLock
}

// NewActivator binds descriptor publication to an acquired lifecycle lock.
func NewActivator(paths Paths, lock *LifecycleLock) (*Activator, error) {
	if !lock.held() {
		return nil, errors.New("local runtime: activator requires a held lifecycle lock")
	}
	if lock.path != paths.LifecycleLock {
		return nil, errors.New("local runtime: lifecycle lock does not match activation paths")
	}
	if paths.DescriptorPath == "" || filepath.Dir(paths.DescriptorPath) != paths.RuntimeDir {
		return nil, errors.New("local runtime: inconsistent descriptor path")
	}
	if err := validateSecureDirectory(paths.RuntimeDir, os.Geteuid()); err != nil {
		return nil, fmt.Errorf("local runtime: unsafe activation directory: %w", err)
	}
	return &Activator{paths: paths, lock: lock}, nil
}

// Publish atomically replaces runtime.json with a validated 0600 descriptor.
func (activator *Activator) Publish(descriptor Descriptor) error {
	if activator == nil || !activator.lock.held() {
		return errors.New("local runtime: descriptor publication requires the lifecycle lock")
	}
	if descriptor.ProjectID != activator.paths.ProjectID {
		return errors.New("local runtime: descriptor project does not match activation")
	}
	if descriptor.SocketPath != activator.paths.SocketPath {
		return errors.New("local runtime: descriptor socket does not match activation")
	}
	if err := descriptor.Validate(); err != nil {
		return err
	}
	encoded, err := json.Marshal(descriptor)
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')

	temporary, err := os.CreateTemp(activator.paths.RuntimeDir, ".runtime.json.tmp-")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	closed := false
	closeTemporary := func() error {
		if closed {
			return nil
		}
		closed = true
		return temporary.Close()
	}
	defer closeTemporary()
	if err := temporary.Chmod(0o600); err != nil {
		return err
	}
	if _, err := temporary.Write(encoded); err != nil {
		return err
	}
	if err := temporary.Sync(); err != nil {
		return err
	}
	if err := closeTemporary(); err != nil {
		return err
	}
	if err := os.Rename(temporaryPath, activator.paths.DescriptorPath); err != nil {
		return fmt.Errorf("local runtime: publish descriptor: %w", err)
	}
	directory, err := os.Open(activator.paths.RuntimeDir)
	if err != nil {
		return err
	}
	syncErr := directory.Sync()
	closeErr := directory.Close()
	return errors.Join(syncErr, closeErr)
}

// Release releases the lifecycle lock. The stable lock inode is retained.
func (activator *Activator) Release() error {
	if activator == nil {
		return nil
	}
	return activator.lock.Release()
}
