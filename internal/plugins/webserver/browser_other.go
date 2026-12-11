//go:build !windows

package webserver

import (
	"context"
	"os/exec"
	"runtime"
)

func OpenBrowser(ctx context.Context, target string) error {
	opener := "xdg-open"
	if runtime.GOOS == "darwin" {
		opener = "open"
	}
	return exec.CommandContext(ctx, opener, target).Run()
}
