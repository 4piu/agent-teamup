//go:build linux

package processfacts

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
)

func TestModelFreeRootGoneLeftoverIsEscaped(t *testing.T) {
	workspace := t.TempDir()
	binding := "bnd_model_free_leftover_0123456789"
	command := exec.Command("/bin/sh", "-c", "sleep 30 >/dev/null 2>&1 & echo $!")
	command.Dir = workspace
	command.Env = append(os.Environ(), BindingEnvironment+"="+binding)
	output, err := command.Output()
	if err != nil {
		t.Fatal(err)
	}
	child, err := strconv.Atoi(strings.TrimSpace(string(output)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = syscall.Kill(child, syscall.SIGKILL)
		for i := 0; i < 50; i++ {
			if syscall.Kill(child, 0) != nil {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	})
	// The launching shell has exited, so there is intentionally no live root.
	scanner := Scanner{Reader: LinuxReader{}}
	deadline := time.Now().Add(3 * time.Second)
	for {
		snapshots, scanErr := scanner.Scan([]Target{{BindingID: binding, Workspace: workspace, Adapter: "stand-in", Version: "model-free", Root: nativeprocess.Identity{PID: command.Process.Pid, StartTicks: 1}}})
		if scanErr != nil {
			t.Fatal(scanErr)
		}
		rows := snapshots[binding].Rows
		for _, row := range rows {
			if row.PID == child && row.Relation == "escaped" {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("leftover pid %d not found; rows=%v", child, rows)
		}
		select {
		case <-context.Background().Done():
			return
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func TestIntegrationUsesNoReservedIncidentPort(t *testing.T) {
	if strings.Contains(fmt.Sprint(os.Args), "4179") {
		t.Fatal("integration must not use port 4179")
	}
}
