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
}

func LocalObserver() Observer {
	return Observer{ProcRoot: "/proc", BootIDPath: "/proc/sys/kernel/random/boot_id", GroupExists: groupExists}
}

func groupExists(group int) (bool, error) {
	err := syscall.Kill(-group, 0)
	if errors.Is(err, syscall.ESRCH) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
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

type processStat struct {
	start uint64
	group int
	state string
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

func (observer Observer) Capture(pid int) (Identity, error) {
	if pid <= 0 {
		return Identity{}, errors.New("invalid native process PID")
	}
	boot, err := observer.bootID()
	if err != nil {
		return Identity{}, err
	}
	stat, err := observer.stat(pid)
	if err != nil {
		return Identity{}, fmt.Errorf("read native process %d: %w", pid, err)
	}
	identity := Identity{PID: pid, StartTicks: stat.start, BootID: boot, GroupID: stat.group}
	if !identity.Valid() {
		return Identity{}, errors.New("native controller must lead its owned process group")
	}
	return identity, nil
}

// Absent checks both the captured controller and its owned process group.
// A surviving wrapper descendant prevents handback even after the leader exits.
// Observation errors never mean absence; this method never signals a process.
func (observer Observer) Absent(identity Identity) (bool, error) {
	if !identity.Valid() {
		return false, errors.New("invalid captured native process identity")
	}
	boot, err := observer.bootID()
	if err != nil {
		return false, err
	}
	if boot != identity.BootID {
		return true, nil
	}
	stat, err := observer.stat(identity.PID)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("inspect native process %d: %w", identity.PID, err)
	}
	if err == nil && stat.start == identity.StartTicks && stat.state != "Z" && stat.state != "X" {
		return false, nil
	}
	if observer.GroupExists == nil {
		return false, errors.New("owned process group observer is unavailable")
	}
	exists, err := observer.GroupExists(identity.GroupID)
	if err != nil {
		return false, fmt.Errorf("inspect owned process group %d: %w", identity.GroupID, err)
	}
	return !exists, nil
}
