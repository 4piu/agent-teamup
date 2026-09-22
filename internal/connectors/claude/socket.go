//go:build linux

package claude

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const (
	claudeMessagingSocketEnvironment = "CLAUDE_CODE_MESSAGING_SOCKET"
	claudeMessagingTokenEnvironment  = "CLAUDE_CODE_MESSAGING_TOKEN"
	socketSubmitTimeout              = 5 * time.Second
	maximumSocketPathBytes           = 4096
	maximumSocketTokenBytes          = 4096
)

// SocketSubmitter writes one native user message to the exact per-session
// inbox inherited by Claude's MCP child. The socket protocol has no reply; the
// caller must wait for the correlated root UserPromptSubmit hook.
type SocketSubmitter struct {
	path     string
	token    string
	endpoint os.FileInfo
}

func NewSocketSubmitterFromEnvironment(getenv func(string) string) (*SocketSubmitter, error) {
	if getenv == nil {
		return nil, errors.New("environment reader is required")
	}
	path := strings.TrimPrefix(getenv(claudeMessagingSocketEnvironment), "uds:")
	token := getenv(claudeMessagingTokenEnvironment)
	if path == "" || len(path) > maximumSocketPathBytes || !filepath.IsAbs(path) || filepath.Clean(path) != path ||
		token == "" || len(token) > maximumSocketTokenBytes || strings.IndexByte(token, 0) >= 0 {
		return nil, errors.New("Claude messaging socket environment is unavailable or invalid")
	}
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSocket == 0 || info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("Claude messaging endpoint is not a Unix socket")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Geteuid()) {
		return nil, errors.New("Claude messaging socket belongs to another user")
	}
	return &SocketSubmitter{path: path, token: token, endpoint: info}, nil
}

func (submitter *SocketSubmitter) Submit(ctx context.Context, prompt string) error {
	if prompt == "" || len(prompt) > driverMaximumText || strings.IndexByte(prompt, 0) >= 0 {
		return &DriverError{Operation: "validate-socket-input", DefiniteNoEffect: true, Cause: errors.New("invalid bounded native prompt")}
	}
	current, err := os.Lstat(submitter.path)
	if err != nil || current.Mode()&os.ModeSocket == 0 || !os.SameFile(submitter.endpoint, current) {
		return &DriverError{Operation: "verify-socket", DefiniteNoEffect: true, Cause: errors.New("bound Claude messaging socket changed or disappeared")}
	}
	dialCtx, cancel := context.WithTimeout(ctx, socketSubmitTimeout)
	defer cancel()
	connection, err := (&net.Dialer{}).DialContext(dialCtx, "unix", submitter.path)
	if err != nil {
		return &DriverError{Operation: "connect-socket", DefiniteNoEffect: true, Cause: err}
	}
	defer connection.Close()
	unixConnection, ok := connection.(*net.UnixConn)
	if !ok {
		return &DriverError{Operation: "verify-peer", DefiniteNoEffect: true, Cause: errors.New("Claude messaging connection is not Unix-domain")}
	}
	peer, err := unixPeerCredentials(unixConnection)
	if err != nil || peer == nil || peer.Uid != uint32(os.Geteuid()) || !processDescendsFrom(os.Getpid(), int(peer.Pid)) {
		return &DriverError{Operation: "verify-peer", DefiniteNoEffect: true, Cause: errors.New("Claude messaging peer is not the owning ancestor")}
	}
	deadline := time.Now().Add(socketSubmitTimeout)
	if callerDeadline, ok := ctx.Deadline(); ok && callerDeadline.Before(deadline) {
		deadline = callerDeadline
	}
	if err = connection.SetWriteDeadline(deadline); err != nil {
		return &DriverError{Operation: "prepare-socket", DefiniteNoEffect: true, Cause: err}
	}
	auth, err := json.Marshal(map[string]any{"type": "auth", "token": submitter.token})
	if err != nil {
		return &DriverError{Operation: "encode-auth", DefiniteNoEffect: true, Cause: err}
	}
	message, err := json.Marshal(map[string]any{
		"type": "user", "message": map[string]any{"role": "user", "content": prompt},
	})
	if err != nil {
		return &DriverError{Operation: "encode-message", DefiniteNoEffect: true, Cause: err}
	}
	writer := bufio.NewWriter(connection)
	if _, err = writer.Write(append(auth, '\n')); err != nil {
		return &DriverError{Operation: "write-auth", DefiniteNoEffect: true, Cause: err}
	}
	if _, err = writer.Write(append(message, '\n')); err != nil {
		return &DriverError{Operation: "write-message", OutcomeUnknown: true, Cause: err}
	}
	if err = writer.Flush(); err != nil {
		return &DriverError{Operation: "flush-message", OutcomeUnknown: true, Cause: err}
	}
	return nil
}

var _ TerminalSubmitter = (*SocketSubmitter)(nil)

func unixPeerCredentials(connection *net.UnixConn) (*syscall.Ucred, error) {
	raw, err := connection.SyscallConn()
	if err != nil {
		return nil, err
	}
	var credentials *syscall.Ucred
	var controlErr error
	if err = raw.Control(func(fd uintptr) {
		credentials, controlErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		return nil, err
	}
	return credentials, controlErr
}
