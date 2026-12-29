package localruntime

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// ProcessStartTicks returns the process start time in microseconds since the Unix epoch.
func ProcessStartTicks(pid int) (uint64, error) {
	start, _, err := processStat(pid)
	return start, err
}

func processStat(pid int) (uint64, int, error) {
	if pid <= 0 {
		return 0, 0, fmt.Errorf("invalid process pid %d", pid)
	}
	info, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		if errors.Is(err, unix.EIO) || errors.Is(err, unix.ESRCH) {
			return 0, 0, os.ErrNotExist
		}
		return 0, 0, err
	}
	start := info.Proc.P_starttime
	return uint64(start.Sec)*1_000_000 + uint64(start.Usec), int(info.Eproc.Ppid), nil
}
