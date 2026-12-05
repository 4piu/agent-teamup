package nativeprocess

import (
	"errors"
	"os"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// Observer reads process identity and group liveness from the Darwin kernel.
type Observer struct {
	GroupExists func(int) (bool, error)
	SignalGroup func(int, syscall.Signal) error
}

func LocalObserver() Observer {
	return Observer{GroupExists: groupExists,
		SignalGroup: func(group int, signal syscall.Signal) error { return syscall.Kill(-group, signal) }}
}

func (Observer) bootID() (string, error) {
	id, err := unix.Sysctl("kern.bootsessionuuid")
	if err != nil {
		return "", err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return "", errors.New("empty boot identity")
	}
	return id, nil
}

// DarwinStartTicks represents kern.proc's process start time in Unix microseconds.
func DarwinStartTicks(start unix.Timeval) uint64 {
	if start.Sec <= 0 || start.Usec < 0 || start.Usec >= 1000000 {
		return 0
	}
	return uint64(start.Sec)*1000000 + uint64(start.Usec)
}

func (Observer) stat(pid int) (processStat, error) {
	processes, err := unix.SysctlKinfoProcSlice("kern.proc.pid", pid)
	if err != nil {
		return processStat{}, err
	}
	if len(processes) == 0 {
		return processStat{}, os.ErrNotExist
	}
	if len(processes) != 1 || int(processes[0].Proc.P_pid) != pid {
		return processStat{}, errors.New("invalid process record")
	}
	process := processes[0]
	start := DarwinStartTicks(process.Proc.P_starttime)
	if start == 0 || process.Eproc.Pgid <= 0 {
		return processStat{}, errors.New("invalid process identity")
	}
	state := ""
	const zombie = 5 // XNU SZOMB, sys/proc.h.
	if process.Proc.P_stat == zombie {
		state = "Z"
	}
	return processStat{start: start, group: int(process.Eproc.Pgid), state: state}, nil
}
