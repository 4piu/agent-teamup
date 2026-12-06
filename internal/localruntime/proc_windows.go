package localruntime

import (
	"errors"
	"golang.org/x/sys/windows"
	"os"
)

func ProcessStartTicks(pid int) (uint64, error) {
	if pid <= 0 || uint64(pid) > 0xffffffff {
		return 0, os.ErrNotExist
	}
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
		return 0, os.ErrNotExist
	}
	if err != nil {
		return 0, err
	}
	defer windows.CloseHandle(handle)
	return ProcessCreationTime(handle)
}

func ProcessCreationTime(handle windows.Handle) (uint64, error) {
	var created, exited, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(handle, &created, &exited, &kernel, &user); err != nil {
		return 0, err
	}
	if exited.HighDateTime != 0 || exited.LowDateTime != 0 {
		return 0, os.ErrNotExist
	}
	return uint64(created.HighDateTime)<<32 | uint64(created.LowDateTime), nil
}
