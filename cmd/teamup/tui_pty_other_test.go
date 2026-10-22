//go:build !linux

package main

import "testing"

func runNoArgumentPTY(t *testing.T, _, _ string) {
	t.Helper()
	t.Skip("direct PTY fixture is Linux-only")
}
