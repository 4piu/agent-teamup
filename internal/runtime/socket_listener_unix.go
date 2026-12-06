//go:build linux || darwin

package runtime

import (
	"context"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/4piu/agent-teamup/internal/localruntime"
)

func verifiedProjectListener(listener *net.UnixListener) net.Listener {
	return &verifiedListener{UnixListener: listener}
}

type verifiedListener struct{ *net.UnixListener }

func (listener *verifiedListener) Accept() (net.Conn, error) {
	for {
		connection, err := listener.AcceptUnix()
		if err != nil {
			return nil, err
		}
		if err := localruntime.VerifyAcceptedPeer(connection); err != nil {
			connection.Close()
			continue
		}
		return connection, nil
	}
}

func reconcileUnpublishedSocket(ctx context.Context, resolved resolvedProject) error {
	path := resolved.paths.SocketPath
	if err := validateSocket(path); err != nil {
		return err
	}
	probeContext, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	health, healthErr := getHealth(probeContext, path)
	if connectionRefused(healthErr) {
		return cleanupSocket(path)
	}
	if healthErr == nil {
		if err := checkHealthRoot(resolved, health); err != nil {
			return err
		}
		return errors.New("live server endpoint exists without a published descriptor")
	}
	return fmt.Errorf("ambiguous unpublished server endpoint: %w", healthErr)
}

func reconcileStaleSocket(ctx context.Context, resolved resolvedProject) error {
	path := resolved.paths.SocketPath
	if err := validateSocket(path); err != nil {
		return err
	}
	probeContext, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	health, healthErr := getHealth(probeContext, path)
	if healthErr == nil {
		if err := checkHealthRoot(resolved, health); err != nil {
			return err
		}
		return errors.New("stale descriptor points at a responding socket; refusing cleanup")
	}
	if !connectionRefused(healthErr) {
		return fmt.Errorf("ambiguous stale server socket: %w", healthErr)
	}
	return nil
}
