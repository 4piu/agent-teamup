package nativeprocess

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestKeeperManagerProcess(t *testing.T) {
	mode := os.Getenv("TEAMUP_TEST_KEEPER_MANAGER")
	if mode == "" {
		return
	}
	script := `trap "" TERM; /bin/sleep 30 & echo "$$ $!";`
	if mode == "exited-leader" {
		script += " exit 27"
	} else {
		script += " wait"
	}
	command := NewCommand("/bin/sh", "-c", script)
	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	identity := command.Identity()
	if !identity.Valid() || identity.PID != command.PID() {
		t.Fatalf("keeper did not report the launch identity: %+v", identity)
	}
	if current, err := LocalObserver().Capture(command.PID()); err == nil && current != identity {
		t.Fatalf("keeper identity %+v differs from the kernel's %+v", identity, current)
	}
	fmt.Printf("%d %d %s", command.PID(), command.Process.Pid, line)
	waitErr := command.Wait()
	if mode == "exited-leader" {
		var exit *exec.ExitError
		if !errors.As(waitErr, &exit) || exit.ExitCode() != 27 {
			t.Fatalf("keeper returned %v after the app leader exited, want exit 27", waitErr)
		}
		fmt.Println("exit 27")
		// Keep the manager alive until the supervising test kills it.
		time.Sleep(15 * time.Second)
	}
}

func TestKeeperStopsGroupAfterManagerSIGKILL(t *testing.T) {
	testKeeperGroupAfterManagerSIGKILL(t, "live-leader")
}

func TestKeeperStopsGroupWhenAppLeaderExitsFirst(t *testing.T) {
	testKeeperGroupAfterManagerSIGKILL(t, "exited-leader")
}

func testKeeperGroupAfterManagerSIGKILL(t *testing.T, mode string) {
	t.Helper()
	parent := exec.Command(os.Args[0], "-test.run=^TestKeeperManagerProcess$")
	parent.Env = append(os.Environ(), "TEAMUP_TEST_KEEPER_MANAGER="+mode)
	parent.Stderr = os.Stderr
	stdout, err := parent.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := parent.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = parent.Process.Kill()
		_ = parent.Wait()
	}()
	type report struct {
		line string
		err  error
	}
	reports := make(chan report, 2)
	go func() {
		reader := bufio.NewReader(stdout)
		line, err := reader.ReadString('\n')
		reports <- report{line, err}
		if mode == "exited-leader" && err == nil {
			line, err := reader.ReadString('\n')
			reports <- report{line, err}
		}
	}()
	var appPID, keeperPID, launchedPID, descendant int
	select {
	case got := <-reports:
		if n, err := fmt.Sscan(got.line, &appPID, &keeperPID, &launchedPID, &descendant); got.err != nil || err != nil || n != 4 {
			t.Fatalf("keeper setup: %q (%v, %v)", got.line, got.err, err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the test app")
	}
	if appPID <= 0 || appPID != launchedPID || appPID == keeperPID || descendant <= 0 {
		t.Fatalf("app identity mismatch: app=%d keeper=%d shell=%d child=%d", appPID, keeperPID, launchedPID, descendant)
	}
	defer syscall.Kill(-appPID, syscall.SIGKILL)
	if group, err := syscall.Getpgid(descendant); err != nil || group != appPID {
		t.Fatalf("child group=%d want %d: %v", group, appPID, err)
	}
	if mode == "exited-leader" {
		select {
		case got := <-reports:
			if got.err != nil || got.line != "exit 27\n" {
				t.Fatalf("keeper status: %q (%v)", got.line, got.err)
			}
		case <-time.After(time.Second):
			t.Fatal("keeper did not return the app's exit status before the manager was killed")
		}
		if syscall.Kill(appPID, 0) != syscall.ESRCH {
			t.Fatal("app leader was not reaped before the manager was killed")
		}
		if err := syscall.Kill(descendant, 0); err != nil {
			t.Fatalf("clean app exit ended the descendant before manager death: %v", err)
		}
		processes, err := unix.SysctlKinfoProcSlice("kern.proc.pgrp", appPID)
		if err != nil {
			t.Fatal(err)
		}
		// The watcher must own membership after the leader is reaped.
		// Even if the descendant exits at EOF, the group cannot be reused.
		var watcherPID int
		for _, process := range processes {
			pid := int(process.Proc.P_pid)
			if pid != descendant {
				watcherPID = pid
			}
		}
		if len(processes) != 2 || watcherPID <= 0 {
			t.Fatalf("group %d has %d members, want the descendant and its watcher", appPID, len(processes))
		}

	}
	killed := time.Now()
	if err := parent.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	for time.Since(killed) < 2*time.Second {
		if syscall.Kill(-appPID, 0) == syscall.ESRCH {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("app group survived two seconds after the manager died")
}

func TestWatcherChecksForRemainingMembersAtEachSignal(t *testing.T) {
	for _, disappearBefore := range []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL} {
		t.Run(disappearBefore.String(), func(t *testing.T) {
			var sent []syscall.Signal
			polls := 0
			hasMembers := func() bool {
				polls++
				if disappearBefore == syscall.SIGTERM {
					// The last app member left between polling and EOF.
					return false
				}
				// The last app member left as the escalation timer fired.
				return polls < 3
			}
			grace := make(chan time.Time, 1)
			grace <- time.Now()
			stopWatchedGroup(hasMembers, func(signal syscall.Signal) {
				sent = append(sent, signal)
			}, nil, grace)
			if disappearBefore == syscall.SIGTERM && len(sent) != 0 {
				t.Fatalf("sent %v to the empty group at manager EOF", sent)
			}
			if disappearBefore == syscall.SIGKILL && (len(sent) != 1 || sent[0] != syscall.SIGTERM) {
				t.Fatalf("sent %v, want only SIGTERM before the last app member left", sent)
			}
		})
	}
}

func TestKeeperPassesStdioAndExitStatus(t *testing.T) {
	command := NewCommand("/bin/sh", "-c", `read line; echo "$line"; echo "$$" >&2; exit 27`)
	command.Stdin = strings.NewReader("test stdin\n")
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	var exit *exec.ExitError
	if err := command.Wait(); !errors.As(err, &exit) || exit.ExitCode() != 27 {
		t.Fatalf("keeper returned %v, want exit 27", err)
	}
	if stdout.String() != "test stdin\n" || stderr.String() != strconv.Itoa(command.PID())+"\n" {
		t.Fatalf("keeper did not preserve app stdio: stdout=%q stderr=%q", &stdout, &stderr)
	}
}
