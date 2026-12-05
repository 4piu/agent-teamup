package parentexit

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

const environment = "TEAMUP_PARENT_PIPE_FD"

// WithoutMarker returns the command environment without an inherited pipe marker.
func WithoutMarker(command *exec.Cmd) []string {
	return slices.DeleteFunc(command.Environ(), func(entry string) bool {
		return strings.HasPrefix(entry, environment+"=")
	})
}

// Attach appends the read end to the command's existing inherited files.
func Attach(command *exec.Cmd) (*Pipe, error) {
	reader, writer, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("create parent-exit pipe: %w", err)
	}
	fd := 3 + len(command.ExtraFiles)
	command.ExtraFiles = append(command.ExtraFiles, reader)
	command.Env = append(WithoutMarker(command), environment+"="+strconv.Itoa(fd))
	return &Pipe{reader: reader, writer: writer}, nil
}

// Notify returns a context canceled when the inherited pipe reaches EOF.
// The caller must stop watching once its normal shutdown begins.
func Notify(ctx context.Context) (context.Context, func(), error) {
	value, present := os.LookupEnv(environment)
	if !present {
		return ctx, func() {}, nil
	}
	if err := os.Unsetenv(environment); err != nil {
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
	// Make the inherited pipe pollable so closing it also stops a blocked read.
	if err := unix.SetNonblock(fd, true); err != nil {
		return nil, nil, fmt.Errorf("configure parent-exit pipe: %w", err)
	}
	file := os.NewFile(uintptr(fd), "parent-exit")
	watched, cancel := context.WithCancel(ctx)
	go func() {
		defer file.Close()
		var probe [1]byte
		for {
			_, err := file.Read(probe[:])
			if errors.Is(err, io.EOF) {
				cancel()
			}
			if err != nil {
				return
			}
		}
	}()
	return watched, func() {
		cancel()
		_ = file.Close()
	}, nil
}
