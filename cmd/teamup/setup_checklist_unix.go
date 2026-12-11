//go:build !windows

package main

import "os"

func setupChecklistOutput(_ *os.File) (func() error, error) {
	return func() error { return nil }, nil
}
