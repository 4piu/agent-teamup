package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"

	"golang.org/x/sys/windows"
)

const parentPipeEnvironment = "TEAMUP_PARENT_PIPE_FD"

var peekNamedPipe = windows.NewLazySystemDLL("kernel32.dll").NewProc("PeekNamedPipe")

func notifyParentExit(ctx context.Context) (context.Context, func(), error) {
	value, present := os.LookupEnv(parentPipeEnvironment)
	if !present {
		return ctx, func() {}, nil
	}
	if err := os.Unsetenv(parentPipeEnvironment); err != nil {
		return nil, nil, fmt.Errorf("consume parent-exit marker: %w", err)
	}
	raw, err := strconv.ParseUint(value, 10, strconv.IntSize)
	if err != nil || raw == 0 || windows.Handle(raw) == windows.InvalidHandle {
		return nil, nil, errors.New("invalid inherited parent-exit descriptor")
	}
	handle := windows.Handle(raw)
	kind, err := windows.GetFileType(handle)
	if err != nil {
		return nil, nil, fmt.Errorf("inspect parent-exit descriptor: %w", err)
	}
	if kind != windows.FILE_TYPE_PIPE {
		return nil, nil, errors.New("parent-exit descriptor is not a pipe")
	}
	// Peek requires read access without consuming data. A closed writer is
	// valid and the first read will then observe EOF.
	if readable, _, err := peekNamedPipe.Call(uintptr(handle), 0, 0, 0, 0, 0); readable == 0 && !errors.Is(err, windows.ERROR_BROKEN_PIPE) {
		return nil, nil, fmt.Errorf("inspect parent-exit pipe read end: %w", err)
	}
	if err := windows.SetHandleInformation(handle, windows.HANDLE_FLAG_INHERIT, 0); err != nil {
		return nil, nil, fmt.Errorf("configure parent-exit pipe: %w", err)
	}
	file := os.NewFile(uintptr(handle), "parent-exit")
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
