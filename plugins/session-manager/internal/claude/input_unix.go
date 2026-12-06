//go:build linux || darwin

package claude

import (
	"io"
	"os/exec"
)

func inputPipe(command *exec.Cmd) (io.WriteCloser, func(), error) {
	writer, err := command.StdinPipe()
	return writer, func() {}, err
}
