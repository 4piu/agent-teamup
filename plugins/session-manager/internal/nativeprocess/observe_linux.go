//go:build linux

package nativeprocess

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// Observer reads kernel process evidence. Alternate roots are used by tests.
type Observer struct {
	ProcRoot    string
	BootIDPath  string
	GroupExists func(int) (bool, error)
	// SignalGroup signals a whole process group; only Terminate uses it.
	SignalGroup func(int, syscall.Signal) error
}

func LocalObserver() Observer {
	return Observer{ProcRoot: "/proc", BootIDPath: "/proc/sys/kernel/random/boot_id", GroupExists: groupExists,
		SignalGroup: func(group int, signal syscall.Signal) error { return syscall.Kill(-group, signal) }}
}

func (observer Observer) bootID() (string, error) {
	data, err := os.ReadFile(observer.BootIDPath)
	if err != nil {
		return "", fmt.Errorf("read boot identity: %w", err)
	}
	id := strings.TrimSpace(string(data))
	if id == "" {
		return "", errors.New("empty boot identity")
	}
	return id, nil
}

func (observer Observer) stat(pid int) (processStat, error) {
	data, err := os.ReadFile(filepath.Join(observer.ProcRoot, strconv.Itoa(pid), "stat"))
	if err != nil {
		return processStat{}, err
	}
	closing := strings.LastIndexByte(string(data), ')')
	if closing < 0 {
		return processStat{}, errors.New("malformed process stat")
	}
	fields := strings.Fields(string(data[closing+1:]))
	if len(fields) <= 19 {
		return processStat{}, errors.New("incomplete process stat")
	}
	group, err := strconv.Atoi(fields[2])
	if err != nil || group <= 0 {
		return processStat{}, errors.New("invalid process group")
	}
	start, err := strconv.ParseUint(fields[19], 10, 64)
	if err != nil || start == 0 {
		return processStat{}, errors.New("invalid process start ticks")
	}
	return processStat{start: start, group: group, state: fields[0]}, nil
}
