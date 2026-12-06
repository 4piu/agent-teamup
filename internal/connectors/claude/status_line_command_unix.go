//go:build !windows

package claude

import (
	"context"
	"os/exec"
)

func innerStatusLineCommand(ctx context.Context, inner string) (*exec.Cmd, error) {
	return exec.CommandContext(ctx, "sh", "-c", inner), nil
}

func startStatusLineCommand(command *exec.Cmd) (func(), error) {
	isolateStatusLineCommand(command)
	return func() {}, command.Start()
}
