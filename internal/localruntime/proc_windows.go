package localruntime

import (
	"errors"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

func ProcessStartTicks(pid int) (uint64, error) {
	handle, err := openProcessForQuery(pid)
	if err != nil {
		return 0, err
	}
	defer windows.CloseHandle(handle)
	return ProcessCreationTime(handle)
}

func processStat(pid int) (uint64, int, error) {
	handle, err := openProcessForQuery(pid)
	if err != nil {
		return 0, 0, err
	}
	defer windows.CloseHandle(handle)
	// Both reads use the same process handle, which retains the kernel's
	// process object even if the process exits between reads.
	var info windows.PROCESS_BASIC_INFORMATION
	size := uint32(unsafe.Sizeof(info))
	if err := windows.NtQueryInformationProcess(handle, windows.ProcessBasicInformation, unsafe.Pointer(&info), size, nil); err != nil {
		return 0, 0, err
	}
	start, err := ProcessCreationTime(handle)
	return start, int(info.InheritedFromUniqueProcessId), err
}

func openProcessForQuery(pid int) (windows.Handle, error) {
	if pid <= 0 || uint64(pid) > 0xffffffff {
		return 0, os.ErrNotExist
	}
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
		return 0, os.ErrNotExist
	}
	return handle, err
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
