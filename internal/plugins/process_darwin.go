package plugins

import "os/exec"

// The inherited pipe ties a plugin process to its parent on Darwin.
func configureOwnedProcess(*exec.Cmd) {}
