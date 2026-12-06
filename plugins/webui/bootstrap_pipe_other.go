//go:build !windows

package webui

import (
	"os"
	"strconv"
)

func inheritedClientBootstrapFile(value string) *os.File {
	fd, err := strconv.Atoi(value)
	if err != nil || fd < 3 {
		return nil
	}
	return os.NewFile(uintptr(fd), "teamup-client-bootstrap")
}
