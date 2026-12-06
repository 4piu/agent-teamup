package nativeprocess

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/parentexit"
	"golang.org/x/sys/windows"
)

const TerminateEndsGroup = true

type commandState struct {
	identity Identity
	pipe     *parentexit.Pipe
	watched  chan struct{}
}

// Only jobs this host started are addressable through a recorded identity.
var owned = struct {
	sync.Mutex
	jobs map[Identity]*Command
}{jobs: make(map[Identity]*Command)}

func (command *Command) Start() error {
	return command.startOwned(nil)
}

// StartWithParentPipe also tells a cooperative child when its parent exits.
func (command *Command) StartWithParentPipe() error {
	pipe, err := parentexit.Attach(command.Cmd)
	if err != nil {
		return err
	}
	if err := command.startOwned(pipe); err != nil {
		pipe.Close()
		return err
	}
	pipe.Started()
	return nil
}

func (command *Command) startOwned(pipe *parentexit.Pipe) error {
	switch strings.ToLower(filepath.Ext(command.Path)) {
	case ".bat", ".cmd":
		return fmt.Errorf("refusing to run a Windows script: %s", command.Path)
	}
	if err := parentexit.StartOwned(command.Cmd, pipe, false, (*exec.Cmd).Start); err != nil {
		return err
	}
	command.appPID = command.Process.Pid
	command.pipe = pipe
	if identity, err := LocalObserver().Capture(command.appPID); err == nil {
		command.identity = identity
		owned.Lock()
		owned.jobs[identity] = command
		owned.Unlock()
	}
	// A descendant may keep stdout or stderr open after the leader exits.
	// Start watching before callers try to drain those pipes.
	handle, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(command.PID()))
	if err == nil {
		command.watched = make(chan struct{})
		go func() {
			defer close(command.watched)
			defer windows.CloseHandle(handle)
			if event, err := windows.WaitForSingleObject(handle, windows.INFINITE); err == nil && event == windows.WAIT_OBJECT_0 {
				_ = command.Kill()
			}
		}()
	}
	return nil
}

func (command *Command) Wait() error {
	waitErr := parentexit.WaitOwned(command.Cmd)
	if command.watched != nil {
		<-command.watched
	}
	owned.Lock()
	delete(owned.jobs, command.identity)
	owned.Unlock()
	command.pipe.Close()
	return waitErr
}

func (command *Command) Terminate() error { return command.Kill() }
func (command *Command) Kill() error      { return parentexit.TerminateOwned(command.Cmd) }

func NewGroupProbe(ctx context.Context, path string, args ...string) *Command {
	cmd := exec.CommandContext(ctx, path, args...)
	command := &Command{Cmd: cmd}
	cmd.Cancel = func() error {
		// Cancellation can race the registration of a newly started job.
		// The direct process handle also covers that short interval.
		err := command.Kill()
		processErr := cmd.Process.Kill()
		if errors.Is(processErr, os.ErrProcessDone) {
			processErr = nil
		}
		return errors.Join(err, processErr)
	}
	return command
}

// RequestParentExit closes the lifetime pipe while leaving the job running.
func (command *Command) RequestParentExit() {
	command.pipe.Close()
}

var bootID = strconv.FormatInt(time.Now().Add(-windows.DurationSinceBoot()).Unix(), 10)

func capture(pid int) (Identity, error) {
	start, err := localruntime.ProcessStartTicks(pid)
	if err != nil {
		return Identity{}, err
	}
	return Identity{PID: pid, StartTicks: start, BootID: bootID, GroupID: pid}, nil
}
