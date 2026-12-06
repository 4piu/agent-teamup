//go:build !windows

package parentexit

import (
	"errors"
	"os"
	"os/exec"
	"strconv"
)

func Inherit(command *exec.Cmd, file *os.File, key string) error {
	command.Env = append(command.Environ(), key+"="+strconv.Itoa(3+len(command.ExtraFiles)))
	command.ExtraFiles = append(command.ExtraFiles, file)
	return nil
}

func ReadInherited(value, name string) (*os.File, error) {
	fd, err := strconv.Atoi(value)
	if err != nil || fd < 3 {
		return nil, errors.New("invalid inherited pipe descriptor")
	}
	return os.NewFile(uintptr(fd), name), nil
}
