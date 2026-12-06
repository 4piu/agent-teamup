package nativeprocess

import (
	"errors"
	"os"
	"time"
)

type Observer struct{}

func LocalObserver() Observer { return Observer{} }

func (Observer) Capture(pid int) (Identity, error) { return capture(pid) }

func (Observer) Absent(identity Identity) (bool, error) {
	if !identity.Valid() {
		return false, errors.New("invalid captured native process identity")
	}
	// Windows ownership is keyed by PID and creation time. The reported
	// boot instant is sampled from two clocks and can round differently
	// after the manager restarts.
	identity.BootID = bootID
	owned.Lock()
	command := owned.jobs[identity]
	owned.Unlock()
	if command != nil {
		return false, nil
	}
	current, err := capture(identity.PID)
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	return err == nil && current.StartTicks != identity.StartTicks, err
}

var ErrIdentityMismatch = errors.New("recorded native process identity no longer matches")

func (observer Observer) Terminate(identity Identity, grace time.Duration) (bool, error) {
	absent, err := observer.Absent(identity)
	if err != nil || absent {
		return absent, err
	}
	identity.BootID = bootID
	owned.Lock()
	command := owned.jobs[identity]
	owned.Unlock()
	if command == nil {
		return false, errors.New("process job is not owned by this host")
	}
	if err := command.Terminate(); err != nil {
		return false, err
	}
	deadline := time.Now().Add(grace)
	for {
		absent, err = observer.Absent(identity)
		if err != nil || absent || !time.Now().Before(deadline) {
			return absent, err
		}
		time.Sleep(20 * time.Millisecond)
	}
}
