package nativeprocess

import (
	"encoding/binary"
	"errors"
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
		if len(args) != 4 || args[3] != "--ready" || parentFD != 3 {
			return 2
		}
		return runGroupWatcher(parent)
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
	// Join the original group before reaping its leader. The unreaped
	// child's PID prevents reuse even if the app exited during startup.
	watcher, err := startGroupWatcher(parent, ack, app.Process.Pid)
	if err != nil {
		if syscall.Kill(-app.Process.Pid, 0) != syscall.ESRCH {
			fmt.Fprintln(os.Stderr, err)
			_ = syscall.Kill(-app.Process.Pid, syscall.SIGKILL)
			_ = app.Wait()
			return 1
		}
	}
	if ack != nil {
		var launch [12]byte
		binary.BigEndian.PutUint32(launch[:4], uint32(app.Process.Pid))
		if stat, err := LocalObserver().stat(app.Process.Pid); err == nil && stat.group == app.Process.Pid {
			binary.BigEndian.PutUint64(launch[4:], stat.start)
		}
		if _, err := ack.Write(launch[:]); err != nil {
			// The manager closes its lifetime pipe on startup failure.
			_ = app.Wait()
			return 1
		}
	}
	appErr := app.Wait()
	if watcher != nil {
		if appGroupHasOtherMembers(app.Process.Pid, watcher.Process.Pid) {
			// A clean app exit may leave descendants under supervision.
			_ = watcher.Process.Release()
		} else {
			// When the group is finished, report the app exit after the
			// watcher leaves too so callers can prove group absence.
			_ = watcher.Wait()
		}
	}
	return keeperExitCode(appErr)
}

func startGroupWatcher(parent, ack *os.File, group int) (*exec.Cmd, error) {
	executable, err := os.Executable()
	if err != nil {
		return nil, err
	}
	ready, readyWriter, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer ready.Close()
	defer readyWriter.Close()
	if err := ready.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		return nil, err
	}
	watcher := exec.Command(executable, "keep", "--parent-fd", "3", "--watch-group", "--ready")
	watcher.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: group}
	watcher.ExtraFiles = []*os.File{parent, readyWriter}
	if ack != nil {
		// Hold the acknowledgement pipe open until supervision ends so the
		// manager keeps its lifetime pipe after it reaps the keeper.
		watcher.ExtraFiles = append(watcher.ExtraFiles, ack)
	}
	if err := watcher.Start(); err != nil {
		return nil, err
	}
	_ = readyWriter.Close()
	var started [1]byte
	if _, err := io.ReadFull(ready, started[:]); err != nil || started[0] != 1 {
		_ = watcher.Process.Kill()
		_ = watcher.Wait()
		return nil, errors.New("app group watcher did not start")
	}
	return watcher, nil
}

func runGroupWatcher(parent *os.File) int {
	// The watcher is a member throughout both signals, so its own group ID
	// cannot be reused between the last member check and signal delivery.
	group := syscall.Getpgrp()
	if group <= 1 || group == os.Getpid() {
		return 2
	}
	signal.Ignore(syscall.SIGTERM)
	ready := os.NewFile(4, "group watcher readiness")
	_, err := ready.Write([]byte{1})
	_ = ready.Close()
	if err != nil {
		return 1
	}

	managerExited := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, parent)
		close(managerExited)
	}()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	hasMembers := func() bool { return appGroupHasOtherMembers(group, os.Getpid()) }
	for hasMembers() {
		select {
		case <-managerExited:
			stopWatchedGroup(hasMembers, func(signal syscall.Signal) {
				_ = syscall.Kill(-group, signal)
			}, ticker.C, time.After(time.Second))
			return 0
		case <-ticker.C:
		}
	}
	return 0
}

func appGroupHasOtherMembers(group, watcherPID int) bool {
	processes, err := unix.SysctlKinfoProcSlice("kern.proc.pgrp", group)
	if err != nil {
		// The watcher pins this group even if a kernel read fails.
		return true
	}
	const zombie = 5 // XNU SZOMB, sys/proc.h.
	for _, process := range processes {
		if int(process.Proc.P_pid) != watcherPID && process.Proc.P_stat != zombie {
			return true
		}
	}
	return false
}

func stopWatchedGroup(hasMembers func() bool, signal func(syscall.Signal), poll, grace <-chan time.Time) {
	if !hasMembers() {
		return
	}
	signal(syscall.SIGTERM)
	for hasMembers() {
		select {
		case <-grace:
			if hasMembers() {
				signal(syscall.SIGKILL)
			}
			return
		case <-poll:
		}
	}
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
