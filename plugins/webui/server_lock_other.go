//go:build !linux && !darwin

package webui

// The Web UI reaches the core on Linux and darwin (see peercred_other.go), so no
// other platform runs a second server to exclude.
func acquireServerLock(string) (func(), error) { return func() {}, nil }
