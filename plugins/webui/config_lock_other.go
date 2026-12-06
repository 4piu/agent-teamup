//go:build !linux && !darwin && !windows

package webui

// The Web UI reaches the core on Linux, Darwin, and Windows (see peercred_other.go), so no
// other platform runs a second config writer to coordinate with.
func lockDirectory(string, string) (func(), error) { return func() {}, nil }
