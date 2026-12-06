//go:build !windows

package teamup

import (
	"errors"
	"fmt"
	"os"
	"strconv"
)

func openBootstrapPipe(value string) (*os.File, error) {
	fd, err := strconv.Atoi(value)
	if err != nil || fd < 3 {
		return nil, fmt.Errorf("%s is missing or invalid", BootstrapFDEnv)
	}
	file := os.NewFile(uintptr(fd), "teamup-bootstrap")
	if file == nil {
		return nil, errors.New("bootstrap descriptor is unavailable")
	}
	return file, nil
}
