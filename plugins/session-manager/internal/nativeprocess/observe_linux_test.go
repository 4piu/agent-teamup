//go:build linux

package nativeprocess

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func testObserver(t *testing.T) Observer {
	t.Helper()
	root := t.TempDir()
	observer := Observer{ProcRoot: root, BootIDPath: filepath.Join(root, "boot"), GroupExists: func(int) (bool, error) { return false, nil }}
	if err := os.WriteFile(observer.BootIDPath, []byte("boot-one\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return observer
}

func writeStat(t *testing.T, observer Observer, pid, group int, start uint64, state string) {
	t.Helper()
	fields := make([]string, 20)
	for index := range fields {
		fields[index] = "0"
	}
	fields[0], fields[2], fields[19] = state, fmt.Sprint(group), fmt.Sprint(start)
	directory := filepath.Join(observer.ProcRoot, fmt.Sprint(pid))
	if err := os.MkdirAll(directory, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "stat"), []byte(fmt.Sprintf("%d (wrapper ) with space) %s\n", pid, strings.Join(fields, " "))), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestCaptureExactOwnedProcess(t *testing.T) {
	observer := testObserver(t)
	writeStat(t, observer, 301, 301, 400, "S")
	identity, err := observer.Capture(301)
	if err != nil || identity != (Identity{PID: 301, GroupID: 301, StartTicks: 400, BootID: "boot-one"}) {
		t.Fatalf("capture=%+v err=%v", identity, err)
	}
	writeStat(t, observer, 302, 301, 401, "S")
	if _, err := observer.Capture(302); err == nil {
		t.Fatal("non-group-leader capture accepted")
	}
}

func TestAbsenceDoesNotMistakePIDReuseOrWrapperExit(t *testing.T) {
	observer := testObserver(t)
	identity := Identity{PID: 301, GroupID: 301, StartTicks: 400, BootID: "boot-one"}
	writeStat(t, observer, 301, 301, 400, "S")
	if absent, err := observer.Absent(identity); absent || err != nil {
		t.Fatalf("live absent=%v err=%v", absent, err)
	}
	writeStat(t, observer, 301, 999, 900, "S")
	if absent, err := observer.Absent(identity); !absent || err != nil {
		t.Fatalf("reused absent=%v err=%v", absent, err)
	}
	observer.GroupExists = func(group int) (bool, error) {
		if group != 301 {
			t.Fatalf("group=%d", group)
		}
		return true, nil
	}
	writeStat(t, observer, 302, 301, 401, "S")
	if absent, err := observer.Absent(identity); absent || err != nil {
		t.Fatalf("wrapper child absent=%v err=%v", absent, err)
	}
	writeStat(t, observer, 302, 301, 401, "Z")
	if absent, err := observer.Absent(identity); absent || err != nil {
		t.Fatalf("nonempty group absent=%v err=%v", absent, err)
	}
}

func TestAbsenceRebootAndUnreadableEvidence(t *testing.T) {
	observer := testObserver(t)
	identity := Identity{PID: 301, GroupID: 301, StartTicks: 400, BootID: "old-boot"}
	writeStat(t, observer, 301, 301, 400, "S")
	if absent, err := observer.Absent(identity); !absent || err != nil {
		t.Fatalf("reboot absent=%v err=%v", absent, err)
	}
	identity.BootID = "boot-one"
	if err := os.WriteFile(filepath.Join(observer.ProcRoot, "301", "stat"), []byte("malformed"), 0600); err != nil {
		t.Fatal(err)
	}
	if absent, err := observer.Absent(identity); absent || err == nil {
		t.Fatalf("malformed absent=%v err=%v", absent, err)
	}
	observer.BootIDPath = filepath.Join(observer.ProcRoot, "missing")
	if absent, err := observer.Absent(identity); absent || err == nil {
		t.Fatalf("unreadable boot absent=%v err=%v", absent, err)
	}
}

func TestGroupObservationErrorIsNotAbsence(t *testing.T) {
	observer := testObserver(t)
	observer.GroupExists = func(int) (bool, error) { return false, syscall.EPERM }
	identity := Identity{PID: 301, GroupID: 301, StartTicks: 400, BootID: "boot-one"}
	if absent, err := observer.Absent(identity); absent || err == nil {
		t.Fatalf("permission failure absent=%v err=%v", absent, err)
	}
}

func TestLocalObserverVerifiesRealProcessExit(t *testing.T) {
	command := exec.Command("sleep", "30")
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = command.Process.Kill(); _ = command.Wait() })
	observer := LocalObserver()
	identity, err := observer.Capture(command.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	if absent, err := observer.Absent(identity); absent || err != nil {
		t.Fatalf("live process absent=%v err=%v", absent, err)
	}
	if err := command.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = command.Wait()
	if absent, err := observer.Absent(identity); !absent || err != nil {
		t.Fatalf("exited process absent=%v err=%v", absent, err)
	}
}
