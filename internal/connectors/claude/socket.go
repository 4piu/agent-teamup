//go:build linux || darwin

package claude

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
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
	if prompt == "" || strings.IndexByte(prompt, 0) >= 0 {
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
	if err != nil || peer.uid != uint32(os.Geteuid()) || !connectorchat.ProcessDescendsFrom(os.Getpid(), peer.pid) {
		return &DriverError{Operation: "verify-peer", DefiniteNoEffect: true, Cause: errors.New("Claude messaging peer is not the owning ancestor")}
	}
	deadline := time.Now().Add(socketSubmitTimeout)
	if callerDeadline, ok := ctx.Deadline(); ok && callerDeadline.Before(deadline) {
		deadline = callerDeadline
	}
	if err = connection.SetWriteDeadline(deadline); err != nil {
		return &DriverError{Operation: "prepare-socket", DefiniteNoEffect: true, Cause: err}
	}
	return writeSocketSubmit(connection, submitter.token, prompt)
}

var _ TerminalSubmitter = (*SocketSubmitter)(nil)

type socketPeer struct {
	uid uint32
	pid int
}
