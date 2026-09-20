//go:build aix || darwin || dragonfly || freebsd || linux || netbsd || openbsd || solaris

package project

import (
	"errors"
	"io/fs"
	"os"
	"syscall"
)

func validateBindingOwner(info fs.FileInfo) error {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return errors.New("cannot determine binding owner")
	}
	return validateBindingOwnerID(uint64(stat.Uid), uint64(os.Geteuid()))
}

func validateBindingOwnerID(owner, current uint64) error {
	if owner != current {
		return errors.New("binding is not owned by the current user")
	}
	return nil
}
