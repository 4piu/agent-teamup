package adapter

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// ScriptProgramError identifies a Windows launcher that would reparse arguments.
type ScriptProgramError struct {
	App  string
	Path string
}

func (err *ScriptProgramError) Error() string {
	return fmt.Sprintf("%s's program is a script (%s); install %s's Windows program.", err.App, err.Path, err.App)
}

// CheckAppProgram leaves normal executable discovery and launch errors to Go.
func CheckAppProgram(app, path, fallback string) error {
	if runtime.GOOS != "windows" {
		return nil
	}
	if path == "" {
		path = fallback
	}
	if resolved, err := exec.LookPath(path); err == nil {
		path = resolved
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".cmd", ".bat":
		err := &ScriptProgramError{App: app, Path: path}
		return &UserActionError{Text: err.Error(), Err: err}
	default:
		return nil
	}
}
