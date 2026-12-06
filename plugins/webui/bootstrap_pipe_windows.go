package webui

import (
	"os"
	"strconv"

	"golang.org/x/sys/windows"
)

func inheritedClientBootstrapFile(value string) *os.File {
	raw, err := strconv.ParseUint(value, 10, strconv.IntSize)
	if err != nil || raw == 0 || windows.Handle(raw) == windows.InvalidHandle {
		return nil
	}
	handle := windows.Handle(raw)
	kind, err := windows.GetFileType(handle)
	if err != nil || kind != windows.FILE_TYPE_PIPE {
		return nil
	}
	if err := windows.SetHandleInformation(handle, windows.HANDLE_FLAG_INHERIT, 0); err != nil {
		return nil
	}
	return os.NewFile(uintptr(handle), "teamup-client-bootstrap")
}
