//go:build linux || darwin

package copilotadapter

import (
	"os/exec"
	"syscall"
	"time"
)

type toolsCommand = exec.Cmd

func newToolsCommand(path string, args ...string) *toolsCommand {
	return exec.Command(path, args...)
}

func (c *toolChild) stop() {
	if c == nil {
		return
	}
	c.once.Do(func() {
		select {
		case <-c.done:
			return
		default:
		}
		_ = c.cmd.Process.Signal(syscall.SIGTERM)
		timer := time.NewTimer(5 * time.Second)
		defer timer.Stop()
		select {
		case <-c.done:
		case <-timer.C:
			_ = c.cmd.Process.Kill()
			<-c.done
		}
	})
}
