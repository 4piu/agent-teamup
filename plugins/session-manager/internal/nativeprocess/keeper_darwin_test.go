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
	fmt.Printf("%d %d %s", command.PID(), command.Process.Pid, line)
	_ = command.Wait()
	if mode == "exited-leader" {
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
	ready := make(chan report, 1)
	go func() {
		line, err := bufio.NewReader(stdout).ReadString('\n')
		ready <- report{line, err}
	}()
	var appPID, keeperPID, launchedPID, descendant int
	select {
	case got := <-ready:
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
		deadline := time.Now().Add(time.Second)
		for syscall.Kill(keeperPID, 0) != syscall.ESRCH {
			if time.Now().After(deadline) {
				t.Fatal("keeper did not return the app’s exit status before the manager was killed")
			}
			time.Sleep(10 * time.Millisecond)
		}
		if syscall.Kill(appPID, 0) != syscall.ESRCH {
			t.Fatal("app leader was not reaped before the manager was killed")
		}
		if err := syscall.Kill(descendant, 0); err != nil {
			t.Fatalf("clean app exit ended the descendant before manager death: %v", err)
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
