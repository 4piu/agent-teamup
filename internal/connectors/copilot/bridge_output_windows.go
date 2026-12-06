package copilot

import (
	"errors"
	"io"
)

func bridgeOutput(io.Writer) (io.Writer, func(), error) {
	return nil, nil, errors.New("Windows Copilot bridge is unavailable")
}
