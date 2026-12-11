package parentexit

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var isProcessInJob = windows.NewLazySystemDLL("kernel32.dll").NewProc("IsProcessInJob")

func processInJob(handle uintptr) (bool, error) {
	var inJob int32
	result, _, err := isProcessInJob.Call(handle, 0, uintptr(unsafe.Pointer(&inJob)))
	if result == 0 {
		return false, err
	}
	return inJob != 0, nil
}

func configureDetached(command *exec.Cmd) error {
	inJob, err := processInJob(uintptr(windows.CurrentProcess()))
	if err != nil {
		return err
	}
	breakaway := true
	if inJob {
		var limits windows.JOBOBJECT_BASIC_LIMIT_INFORMATION
		if err := windows.QueryInformationJobObject(0, windows.JobObjectBasicLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits)), nil); err != nil {
			return err
		}
		breakaway = limits.LimitFlags&(windows.JOB_OBJECT_LIMIT_BREAKAWAY_OK|windows.JOB_OBJECT_LIMIT_SILENT_BREAKAWAY_OK) != 0
	}
	if command.SysProcAttr == nil {
		command.SysProcAttr = &syscall.SysProcAttr{}
	}
	command.SysProcAttr.CreationFlags |= windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP
	if breakaway {
		command.SysProcAttr.CreationFlags |= windows.CREATE_BREAKAWAY_FROM_JOB
	}
	return nil
}

// StartDetached starts a background process and reports its actual job membership.
func StartDetached(command *exec.Cmd) (bool, error) {
	if err := configureDetached(command); err != nil {
		return false, err
	}
	if err := command.Start(); err != nil {
		return false, err
	}
	// The creation flags can let a process leave only part of a nested job chain.
	var bound bool
	var queryErr error
	handleErr := command.Process.WithHandle(func(handle uintptr) {
		bound, queryErr = processInJob(handle)
	})
	if err := errors.Join(handleErr, queryErr); err != nil {
		killErr := command.Process.Kill()
		if errors.Is(killErr, os.ErrProcessDone) {
			killErr = nil
		}
		_ = command.Wait()
		return false, errors.Join(err, killErr)
	}
	return bound, nil
}
