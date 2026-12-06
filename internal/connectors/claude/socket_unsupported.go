//go:build !linux && !darwin && !windows

package claude

import (
	"context"
	"errors"
)

type SocketSubmitter struct{}

func NewSocketSubmitterFromEnvironment(func(string) string) (*SocketSubmitter, error) {
	return nil, errors.New("Claude native session messaging is not implemented on this platform")
}

func (*SocketSubmitter) Submit(context.Context, string) error {
	return &DriverError{Operation: "unsupported-platform", DefiniteNoEffect: true, Cause: errors.New("Claude native session messaging is not implemented on this platform")}
}

var _ TerminalSubmitter = (*SocketSubmitter)(nil)
