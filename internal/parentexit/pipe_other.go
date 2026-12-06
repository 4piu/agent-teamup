//go:build !darwin && !windows

package parentexit

import (
	"context"
	"os/exec"
)

// Attach is unnecessary on platforms using an operating-system parent signal.
func Attach(*exec.Cmd) (*Pipe, error) { return nil, nil }

// Notify keeps the existing signals on platforms without a parent pipe.
func Notify(ctx context.Context) (context.Context, func(), error) {
	return ctx, func() {}, nil
}
