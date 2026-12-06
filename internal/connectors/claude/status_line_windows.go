package claude

import (
	"context"
	"errors"
	"os/exec"
	"syscall"
	"unsafe"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"golang.org/x/sys/windows"
)

func innerStatusLineCommand(ctx context.Context, inner string) (*exec.Cmd, error) {
	shell, ok := connectorchat.ConnectorParentProgram()
	if !ok {
		return nil, errors.New("could not identify the Claude status-line parent shell")
	}
	return exec.CommandContext(ctx, shell, "-c", inner), nil
}

// Start suspended so the shell cannot spawn any descendants before it is in
// the kill-on-close job. The job owns the entire script even if Claude
// terminates the wrapper.
func startStatusLineCommand(command *exec.Cmd) (func(), error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, err
	}
	limits := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil {
		windows.CloseHandle(job)
		return nil, err
	}
	command.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_SUSPENDED | windows.CREATE_NO_WINDOW,
	}
	command.Cancel = func() error { return windows.TerminateJobObject(job, 1) }
	if err := command.Start(); err != nil {
		windows.CloseHandle(job)
		return nil, err
	}
	pid := uint32(command.Process.Pid)
	process, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, pid)
	if err == nil {
		err = windows.AssignProcessToJobObject(job, process)
	}
	if err == nil {
		err = resumeStatusLineProcess(pid)
	}
	if err != nil {
		_ = command.Process.Kill()
		_ = command.Wait()
		_ = windows.CloseHandle(job)
		if process != 0 {
			_ = windows.CloseHandle(process)
		}
		return nil, err
	}
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		defer windows.CloseHandle(process)
		_, _ = windows.WaitForSingleObject(process, windows.INFINITE)
		_ = windows.TerminateJobObject(job, 1)
	}()
	return func() {
		<-finished
		_ = windows.CloseHandle(job)
	}, nil
}

func resumeStatusLineProcess(pid uint32) error {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(snapshot)
	entry := windows.ThreadEntry32{Size: uint32(unsafe.Sizeof(windows.ThreadEntry32{}))}
	for err = windows.Thread32First(snapshot, &entry); err == nil; err = windows.Thread32Next(snapshot, &entry) {
		if entry.OwnerProcessID == pid {
			thread, err := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, entry.ThreadID)
			if err != nil {
				return err
			}
			defer windows.CloseHandle(thread)
			_, err = windows.ResumeThread(thread)
			return err
		}
	}
	return errors.New("could not find the suspended status-line shell thread")
}
