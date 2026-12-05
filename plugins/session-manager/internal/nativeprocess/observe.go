//go:build linux || darwin

package nativeprocess

import (
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"
)

type processStat struct {
	start uint64
	group int
	state string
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
	// Decision: ESRCH, like ENOENT, permits checking the captured group.
	// Serves: exact cleanup/recovery; proc stat can return ESRCH on task exit.
	// Alternative: retrying masks the kernel's definite leader-exit evidence.
	// Cost: two accepted stat errors; neither proves group absence by itself.
	if err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ESRCH) {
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

// ErrIdentityMismatch reports that the recorded process ID now belongs to a
// different process. Terminate never signals it.
var ErrIdentityMismatch = errors.New("recorded native process identity no longer matches")

// ownedGroupLive reports whether the recorded owned group may still be
// signalled: either its leader is the recorded process (same start ticks, not
// a zombie), or the leader has exited while the group survives. The kernel
// does not reuse a PID still in use as a process group ID, so a surviving
// group with that ID holds only the original's descendants. A leader PID now
// held by a different process is a mismatch.
func (observer Observer) ownedGroupLive(identity Identity) (bool, error) {
	stat, err := observer.stat(identity.PID)
	if err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ESRCH) {
		return false, fmt.Errorf("inspect native process %d: %w", identity.PID, err)
	}
	if err == nil && stat.start != identity.StartTicks {
		return false, ErrIdentityMismatch
	}
	return true, nil
}

// Terminate stops the owned process group of a recorded identity and proves
// it absent. It signals only after the identity is verified, first SIGTERM
// and then, after grace, SIGKILL, re-verifying before each signal. Absence
// is always proved with Absent, so a surviving wrapper descendant keeps the
// result false.
func (observer Observer) Terminate(identity Identity, grace time.Duration) (bool, error) {
	absent, err := observer.Absent(identity)
	if err != nil || absent {
		return absent, err
	}
	if observer.SignalGroup == nil {
		return false, errors.New("process group signalling is unavailable")
	}
	for _, signal := range []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL} {
		if _, err := observer.ownedGroupLive(identity); err != nil {
			return false, err
		}
		if err := observer.SignalGroup(identity.GroupID, signal); err != nil && !errors.Is(err, syscall.ESRCH) {
			return false, fmt.Errorf("signal owned process group %d: %w", identity.GroupID, err)
		}
		deadline := time.Now().Add(grace)
		for {
			absent, err := observer.Absent(identity)
			if err != nil || absent {
				return absent, err
			}
			if !time.Now().Before(deadline) {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	return false, nil
}
