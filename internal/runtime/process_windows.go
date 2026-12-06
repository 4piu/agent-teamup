package runtime

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"

	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/parentexit"
	"github.com/4piu/agent-teamup/internal/project"
	"golang.org/x/sys/windows"
)

func configureServerChildCommand(command *exec.Cmd, workingDirectory string, foreground bool) {
	command.Dir = workingDirectory
	if !foreground {
		command.Env = parentexit.WithoutMarker(command)
		command.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_BREAKAWAY_FROM_JOB}
	}
}

func startServerCommand(command *exec.Cmd, pipe *parentexit.Pipe, foreground bool, _ string) error {
	if foreground {
		return parentexit.StartOwned(command, pipe, false, (*exec.Cmd).Start)
	}
	if err := command.Start(); err != nil {
		var path *os.PathError
		if errors.As(err, &path) {
			err = path.Err
		}
		return fmt.Errorf("local runtime: the room can't run detached from this terminal: %w", err)
	}
	return nil
}

func childExited(pid int) bool {
	_, err := localruntime.ProcessStartTicks(pid)
	return err != nil
}

func isUnboundEndpoint(err error) bool {
	return errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) || errors.Is(err, windows.ERROR_PIPE_NOT_CONNECTED)
}

func signalIdentifiedProcess(descriptor localruntime.Descriptor, _ syscall.Signal) error {
	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.PROCESS_TERMINATE, false, uint32(descriptor.PID))
	if err != nil {
		return err
	}
	defer windows.CloseHandle(process)
	ticks, err := localruntime.ProcessCreationTime(process)
	if err != nil {
		return err
	}
	if ticks != descriptor.ProcessStartTicks {
		return errors.New("refusing to signal process with mismatched start identity")
	}
	return windows.TerminateProcess(process, 1)
}

func checkExecutableDirectory(path string) error { return project.CheckPrivatePath(path, true) }

func openServerLogFile(path string) (*os.File, error) {
	return project.OpenPrivatePath(path, windows.GENERIC_READ|windows.FILE_APPEND_DATA, windows.OPEN_ALWAYS, false)
}
