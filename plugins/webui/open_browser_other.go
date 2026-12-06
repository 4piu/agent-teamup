//go:build !windows

package webui

import (
	"context"
	"os/exec"
	"runtime"
)

func openDefaultBrowser(ctx context.Context, target string) error {
	opener := "xdg-open"
	if runtime.GOOS == "darwin" {
		opener = "open"
	}
	return exec.CommandContext(ctx, opener, target).Run()
}
