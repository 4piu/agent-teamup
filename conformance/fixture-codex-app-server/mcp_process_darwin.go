//go:build darwin

package main

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
)

const parentPipeEnvironment = "TEAMUP_PARENT_PIPE_FD"

func configureOwnedMCP(command *exec.Cmd) (*parentExitPipe, error) {
	reader, writer, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("create parent-exit pipe: %w", err)
	}
	pipe := &parentExitPipe{reader: reader, writer: writer}
	fd := 3 + len(command.ExtraFiles)
	command.ExtraFiles = append(command.ExtraFiles, reader)
	environment := command.Env[:0]
	for _, entry := range command.Env {
		if !strings.HasPrefix(entry, parentPipeEnvironment+"=") {
			environment = append(environment, entry)
		}
	}
	command.Env = append(environment, parentPipeEnvironment+"="+fmt.Sprint(fd))
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return pipe, nil
}
