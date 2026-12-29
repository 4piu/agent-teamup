//go:build linux

package localruntime

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
)

// ProcessStartTicks returns field 22 from Linux /proc/<pid>/stat.
func ProcessStartTicks(pid int) (uint64, error) {
	start, _, err := processStat(pid)
	return start, err
}

func processStat(pid int) (uint64, int, error) {
	if pid <= 0 {
		return 0, 0, errors.New("local runtime: PID must be positive")
	}
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, 0, fmt.Errorf("local runtime: read process stat: %w", err)
	}
	closing := strings.LastIndexByte(string(data), ')')
	if closing < 0 {
		return 0, 0, errors.New("local runtime: malformed process stat")
	}
	fields := strings.Fields(string(data[closing+1:]))
	// fields begins with process state (field 3), so starttime (field 22)
	// is index 19.
	if len(fields) <= 19 {
		return 0, 0, errors.New("local runtime: incomplete process stat")
	}
	ticks, err := strconv.ParseUint(fields[19], 10, 64)
	if err != nil || ticks == 0 {
		return 0, 0, errors.New("local runtime: invalid process start ticks")
	}
	parent, err := strconv.Atoi(fields[1])
	if err != nil || parent < 0 {
		return 0, 0, errors.New("local runtime: invalid parent PID")
	}
	return ticks, parent, nil
}
