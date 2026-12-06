package copilotadapter

import "github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"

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
		_ = c.cmd.Terminate()
		<-c.done
	})
}
