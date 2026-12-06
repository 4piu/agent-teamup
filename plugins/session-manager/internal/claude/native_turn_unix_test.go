//go:build !windows

// A clean Unix close leaves the native process group alone.

package claude

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A stream that simply ends is not a violation: a normal Close leaves a
// background process in the group running, as before.
func TestCleanCloseLeavesTheGroupAlone(t *testing.T) {
	directory := privateDir(t)
	pidfile := filepath.Join(directory, "background.pid")
	controller, err := Launch(testContext(t), LaunchOptions{
		Executable: "/bin/sh", Args: []string{"-c", `sleep 30 >/dev/null 2>&1 </dev/null & echo $! >"$0"; cat >/dev/null`, pidfile},
		Directory: directory, CloseGrace: 500 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	var background int
	deadline := time.Now().Add(3 * time.Second)
	for {
		data, _ := os.ReadFile(pidfile)
		if background, err = strconv.Atoi(strings.TrimSpace(string(data))); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("background process did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Cleanup(func() { _ = syscall.Kill(background, syscall.SIGKILL) })
	if err := controller.Close(testContext(t)); err != nil {
		t.Fatal(err)
	}
	<-controller.Done()
	// Give a stray termination its whole grace period to show itself.
	time.Sleep(time.Second)
	if err := syscall.Kill(background, 0); err != nil {
		t.Fatalf("a clean close ended the background process: %v", err)
	}
}

func expectNativeExit(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for syscall.Kill(-pid, 0) == nil {
		if time.Now().After(deadline) {
			out, _ := exec.Command("sh", "-c", "ps -eo pid,ppid,pgid,stat,cmd | awk -v g="+strconv.Itoa(pid)+" 'NR==1 || $3==g'").CombinedOutput()
			t.Fatalf("native process group survived the failed stream:\n%s", out)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
