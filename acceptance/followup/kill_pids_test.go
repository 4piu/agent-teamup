//go:build acceptance && (workerhost || managedagents)

package followup

import "syscall"

// killPIDs stops the listed processes; both the worker-host and the managed-agent cases use it.
func killPIDs(pids ...int) {
	for _, pid := range pids {
		if pid > 0 {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
}
