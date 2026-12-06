//go:build linux || darwin

package localruntime

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// ReadDescriptor securely reads a regular, owner-private runtime.json.
func ReadDescriptor(path string) (Descriptor, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return Descriptor{}, fmt.Errorf("local runtime: open descriptor %q: %w", path, err)
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	var stat syscall.Stat_t
	if err := syscall.Fstat(fd, &stat); err != nil {
		return Descriptor{}, err
	}
	if err := validateDescriptorMetadata(&stat, uint32(os.Geteuid())); err != nil {
		return Descriptor{}, err
	}
	if stat.Size > maxDescriptorBytes {
		return Descriptor{}, errors.New("local runtime: descriptor exceeds size limit")
	}
	descriptor, err := DecodeDescriptor(file)
	if err != nil {
		return Descriptor{}, fmt.Errorf("local runtime: invalid descriptor %q: %w", path, err)
	}
	return descriptor, nil
}

func validateDescriptorMetadata(stat *syscall.Stat_t, euid uint32) error {
	if stat.Mode&syscall.S_IFMT != syscall.S_IFREG {
		return errors.New("local runtime: descriptor is not a regular file")
	}
	if stat.Uid != euid {
		return errors.New("local runtime: descriptor has wrong owner")
	}
	if stat.Mode&0o077 != 0 {
		return errors.New("local runtime: descriptor has group or other permissions")
	}
	return nil
}
