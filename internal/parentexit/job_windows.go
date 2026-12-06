package parentexit

import (
	"errors"
	"fmt"
	"os/exec"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var resumeProcess = windows.NewLazySystemDLL("ntdll.dll").NewProc("NtResumeProcess")

type ownedProcess struct {
	job  windows.Handle
	pipe *Pipe
}

var jobs = struct {
	sync.Mutex
	children map[*exec.Cmd]ownedProcess
}{children: make(map[*exec.Cmd]ownedProcess)}

// StartOwned puts a suspended child in a kill-on-close job before it can run.
// Only the launcher allows its core child to detach a background server.
func StartOwned(command *exec.Cmd, pipe *Pipe, allowBreakaway bool, start func(*exec.Cmd) error) error {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return err
	}
	started := false
	defer func() {
		if !started {
			_ = windows.CloseHandle(job)
		}
	}()
	limits := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if allowBreakaway {
		limits.BasicLimitInformation.LimitFlags |= windows.JOB_OBJECT_LIMIT_BREAKAWAY_OK
	}
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil {
		return err
	}
	if command.SysProcAttr == nil {
		command.SysProcAttr = &syscall.SysProcAttr{}
	}
	command.SysProcAttr.CreationFlags |= windows.CREATE_SUSPENDED
	if err := start(command); err != nil {
		return err
	}
	process, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE|windows.PROCESS_SUSPEND_RESUME, false, uint32(command.Process.Pid))
	if err == nil {
		defer windows.CloseHandle(process)
		err = windows.AssignProcessToJobObject(job, process)
	}
	if err == nil {
		result, _, _ := resumeProcess.Call(uintptr(process))
		if result != 0 {
			err = fmt.Errorf("resume child: %w", windows.NTStatus(result))
		}
	}
	if err != nil {
		_ = command.Process.Kill()
		_ = command.Wait()
		return err
	}
	jobs.Lock()
	jobs.children[command] = ownedProcess{job: job, pipe: pipe}
	jobs.Unlock()
	started = true
	return nil
}

func WaitOwned(command *exec.Cmd) error {
	err := command.Wait()
	jobs.Lock()
	child, ok := jobs.children[command]
	delete(jobs.children, command)
	jobs.Unlock()
	if ok {
		err = errors.Join(err, windows.CloseHandle(child.job))
	}
	return err
}

func SignalOwned(command *exec.Cmd) error {
	jobs.Lock()
	child := jobs.children[command]
	jobs.Unlock()
	child.pipe.Close()
	return nil
}

func TerminateOwned(command *exec.Cmd) error {
	jobs.Lock()
	defer jobs.Unlock()
	if child, ok := jobs.children[command]; ok {
		return windows.TerminateJobObject(child.job, 1)
	}
	return nil
}
