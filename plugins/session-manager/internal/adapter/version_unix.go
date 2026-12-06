//go:build linux || darwin

package adapter

import (
	"context"
	"os/exec"
	"time"
)

func versionOutput(ctx context.Context, binary, project string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, binary, "--version")
	cmd.Dir = project
	cmd.WaitDelay = 100 * time.Millisecond
	return cmd.Output()
}
