package claude

import (
	"errors"
	"os/exec"
)

func lockSessionRecord(string, bool) (func(), error) {
	return nil, errors.New("Windows connector records are unavailable")
}
func sessionProcessExists(int) bool      { return false }
func isolateStatusLineCommand(*exec.Cmd) {}
