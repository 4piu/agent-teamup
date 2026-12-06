//go:build !windows

package teamup

import (
	"os"
	"strconv"
	"syscall"
)

func duplicateBootstrapPipe(reader *os.File) (string, error) {
	fd, err := syscall.Dup(int(reader.Fd()))
	return strconv.Itoa(fd), err
}
