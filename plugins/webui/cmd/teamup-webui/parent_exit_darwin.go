package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"

	"golang.org/x/sys/unix"
)

const parentPipeEnvironment = "TEAMUP_PARENT_PIPE_FD"

// notifyParentExit watches the core's inherited pipe for EOF. The plugin
// module implements the wire contract without importing the core internals.
func notifyParentExit(ctx context.Context) (context.Context, func(), error) {
	value, present := os.LookupEnv(parentPipeEnvironment)
	if !present {
		return ctx, func() {}, nil
	}
	if err := os.Unsetenv(parentPipeEnvironment); err != nil {
		return nil, nil, fmt.Errorf("consume parent-exit marker: %w", err)
	}
	fd, err := strconv.Atoi(value)
	if err != nil || fd < 3 {
		return nil, nil, errors.New("invalid inherited parent-exit descriptor")
	}
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		return nil, nil, fmt.Errorf("inspect parent-exit descriptor: %w", err)
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFIFO {
		return nil, nil, errors.New("parent-exit descriptor is not a pipe")
	}
	flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFL, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("inspect parent-exit pipe access mode: %w", err)
	}
	if flags&unix.O_ACCMODE != unix.O_RDONLY {
		return nil, nil, errors.New("parent-exit descriptor is not a read end")
	}

	unix.CloseOnExec(fd)
	// A pollable file lets the returned stop function interrupt a blocked read.
	if err := unix.SetNonblock(fd, true); err != nil {
		return nil, nil, fmt.Errorf("configure parent-exit pipe: %w", err)
	}
	file := os.NewFile(uintptr(fd), "parent-exit")
	watched, cancel := context.WithCancel(ctx)
	go func() {
		defer file.Close()
		if _, err := io.Copy(io.Discard, file); err == nil {
			cancel()
		}
	}()
	return watched, func() {
		cancel()
		_ = file.Close()
	}, nil
}
