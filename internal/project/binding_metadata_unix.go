//go:build !windows

package project

import (
	"io/fs"
	"os"
)

func validateBindingMetadata(_ string, _ *os.File, info fs.FileInfo) error {
	return validateBindingOwner(info)
}

func openBinding(path string) (*os.File, error) { return os.Open(path) }
