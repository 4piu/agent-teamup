package teamup

import (
	"os"
	"strconv"

	"golang.org/x/sys/windows"
)

func duplicateBootstrapPipe(reader *os.File) (string, error) {
	process := windows.CurrentProcess()
	var handle windows.Handle
	err := windows.DuplicateHandle(process, windows.Handle(reader.Fd()), process, &handle, 0, false, windows.DUPLICATE_SAME_ACCESS)
	return strconv.FormatUint(uint64(handle), 10), err
}
