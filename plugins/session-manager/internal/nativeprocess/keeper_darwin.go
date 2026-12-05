package nativeprocess

import (
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const keeperAckEnv = "TEAMUP_KEEPER_ACK_FD"

// Dispatch before manager bootstrap, including when a controller is launched
// from a package test binary rather than the installed service.
func init() {
	if len(os.Args) >= 2 && os.Args[1] == "keep" {
		os.Exit(runKeeper(os.Args[2:]))
	}
}

func runKeeper(args []string) int {
	if len(args) < 4 || args[0] != "--parent-fd" || (args[2] != "--" && args[2] != "--watch-group") {
		fmt.Fprintln(os.Stderr, "usage: teamup-session-manager keep --parent-fd <n> -- <app> <args…>")
		return 2
	}
	parentFD, err := strconv.Atoi(args[1])
	if err != nil || parentFD < 3 {
		return 2
	}
	var parentStat unix.Stat_t
	if err := unix.Fstat(parentFD, &parentStat); err != nil || parentStat.Mode&unix.S_IFMT != unix.S_IFIFO {
		return 2
	}
	flags, err := unix.FcntlInt(uintptr(parentFD), unix.F_GETFL, 0)
	if err != nil || flags&unix.O_ACCMODE != unix.O_RDONLY {
		return 2
	}
	parent := os.NewFile(uintptr(parentFD), "manager lifetime")
	defer parent.Close()
	syscall.CloseOnExec(parentFD)
	if args[2] == "--watch-group" {
		group, err := strconv.Atoi(args[3])
		if err != nil || len(args) != 4 || group < 1 {
			return 2
		}
		watchKeeperGroup(parent, group)
		return 0
	}

	var ack *os.File
	if value, ok := os.LookupEnv(keeperAckEnv); ok {
		_ = os.Unsetenv(keeperAckEnv)
		fd, err := strconv.Atoi(value)
		if err != nil || fd < 3 || fd == parentFD {
			return 2
		}
		ack = os.NewFile(uintptr(fd), "app pid")
		if ack == nil {
			return 2
		}
		defer ack.Close()
		syscall.CloseOnExec(fd)
	}

	app := exec.Command(args[3], args[4:]...)
	app.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	app.Stdin, app.Stdout, app.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := app.Start(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if ack != nil {
		var pid [4]byte
		binary.BigEndian.PutUint32(pid[:], uint32(app.Process.Pid))
		if _, err := ack.Write(pid[:]); err != nil {
			stopKeeperGroup(app.Process.Pid)
			_ = app.Wait()
			return 1
		}
	}

	parentExited := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, parent)
		close(parentExited)
	}()
	appExited := make(chan error, 1)
	go func() { appExited <- app.Wait() }()

	select {
	case <-parentExited:
		stopKeeperGroup(app.Process.Pid)
		return keeperExitCode(<-appExited)
	case err := <-appExited:
		if syscall.Kill(-app.Process.Pid, 0) != syscall.ESRCH {
			if err := handOffKeeperGroup(parent, ack, app.Process.Pid); err != nil {
				stopKeeperGroup(app.Process.Pid)
			}
		}
		return keeperExitCode(err)
	}
}

// The app's exit status and streams must be available to the manager even
// while descendants from a clean exit remain in the group.
func handOffKeeperGroup(parent, ack *os.File, group int) error {
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	watcher := exec.Command(executable, "keep", "--parent-fd", "3", "--watch-group", strconv.Itoa(group))
	watcher.ExtraFiles = []*os.File{parent}
	if ack != nil {
		// The watcher holds this open until it exits, keeping the manager's
		// lifetime pipe open across the original keeper's exit.
		watcher.ExtraFiles = append(watcher.ExtraFiles, ack)
	}
	if err := watcher.Start(); err != nil {
		return err
	}
	_ = watcher.Process.Release()
	return nil
}

func watchKeeperGroup(parent *os.File, group int) {
	managerExited := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, parent)
		close(managerExited)
	}()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for syscall.Kill(-group, 0) != syscall.ESRCH {
		select {
		case <-managerExited:
			stopKeeperGroup(group)
			return
		case <-ticker.C:
		}
	}
}

func stopKeeperGroup(pid int) {
	if err := syscall.Kill(-pid, syscall.SIGTERM); err == syscall.ESRCH {
		return
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if syscall.Kill(-pid, 0) == syscall.ESRCH {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	_ = syscall.Kill(-pid, syscall.SIGKILL)
}

func keeperExitCode(err error) int {
	if err == nil {
		return 0
	}
	if exit, ok := err.(*exec.ExitError); ok {
		status := exit.Sys().(syscall.WaitStatus)
		if status.Signaled() {
			sig := status.Signal()
			signal.Reset(sig)
			_ = syscall.Kill(os.Getpid(), sig)
			return 128 + int(sig)
		}
		return status.ExitStatus()
	}
	return 1
}
