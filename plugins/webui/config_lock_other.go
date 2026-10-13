//go:build !linux

package webui

// The Web UI reaches the core only on Linux (see peercred_other.go), so no
// other platform runs a second config writer to coordinate with.
func lockDirectory(string) (func(), error) { return func() {}, nil }
