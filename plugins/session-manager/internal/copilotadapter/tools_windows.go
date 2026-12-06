package copilotadapter

import (
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
)

type toolsCommand struct {
	*nativeprocess.Command
}

func newToolsCommand(path string, args ...string) *toolsCommand {
	return &toolsCommand{Command: nativeprocess.NewCommand(path, args...)}
}

func (command *toolsCommand) Start() error { return command.StartWithParentPipe() }

func (c *toolChild) stop() {
	if c == nil {
		return
	}
	c.once.Do(func() {
		c.cmd.RequestParentExit()
		timer := time.NewTimer(5 * time.Second)
		defer timer.Stop()
		select {
		case <-c.done:
		case <-timer.C:
			_ = c.cmd.Terminate()
			<-c.done
		}
	})
}
