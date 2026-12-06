//go:build !linux && !darwin && !windows

package webui

// The Web UI reaches the core on Linux, Darwin, and Windows (see peercred_other.go), so no
// other platform runs a second server to exclude.
func acquireServerLock(string, string) (func(), error) { return func() {}, nil }

func validateProjectAfterServerLock(ClientBootstrap) error { return nil }
