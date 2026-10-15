//go:build !linux

package webui

// The Web UI reaches the core only on Linux (see peercred_other.go), so no
// other platform runs a second server to exclude.
func acquireServerLock(string) (func(), error) { return func() {}, nil }
