package claude

import (
	"context"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/localruntime"
)

const claudePipePrefix = "\\\\.\\pipe\\LOCAL\\"

type SocketSubmitter struct {
	path  string
	token string
}

func NewSocketSubmitterFromEnvironment(getenv func(string) string) (*SocketSubmitter, error) {
	if getenv == nil {
		return nil, errors.New("environment reader is required")
	}
	path, token := getenv(claudeMessagingSocketEnvironment), getenv(claudeMessagingTokenEnvironment)
	name, local := strings.CutPrefix(path, claudePipePrefix)
	if !local || name == "" || len(path) > 256 || strings.ContainsAny(name, "\\/\x00") ||
		token == "" || len(token) > maximumSocketTokenBytes || strings.IndexByte(token, 0) >= 0 {
		return nil, errors.New("Claude messaging socket environment is unavailable or invalid")
	}
	return &SocketSubmitter{path: path, token: token}, nil
}

func verifyClaudePipeAncestor(pid uint32) error {
	if int(pid) == os.Getpid() || !connectorchat.ProcessDescendsFrom(os.Getpid(), int(pid)) {
		return errors.New("Claude messaging peer is not the owning ancestor")
	}
	return nil
}

func (submitter *SocketSubmitter) Submit(ctx context.Context, prompt string) error {
	if prompt == "" || strings.IndexByte(prompt, 0) >= 0 {
		return &DriverError{Operation: "validate-socket-input", DefiniteNoEffect: true, Cause: errors.New("invalid bounded native prompt")}
	}
	dialCtx, cancel := context.WithTimeout(ctx, socketSubmitTimeout)
	defer cancel()
	connection, pid, err := localruntime.DialUserPipe(dialCtx, submitter.path)
	if err != nil {
		var peer *localruntime.PipePeerError
		operation := "connect-socket"
		if errors.As(err, &peer) {
			operation = "verify-peer"
		}
		return &DriverError{Operation: operation, DefiniteNoEffect: true, Cause: err}
	}
	defer connection.Close()
	if err := verifyClaudePipeAncestor(pid); err != nil {
		return &DriverError{Operation: "verify-peer", DefiniteNoEffect: true, Cause: err}
	}
	deadline := time.Now().Add(socketSubmitTimeout)
	if callerDeadline, ok := ctx.Deadline(); ok && callerDeadline.Before(deadline) {
		deadline = callerDeadline
	}
	if err := connection.SetWriteDeadline(deadline); err != nil {
		return &DriverError{Operation: "prepare-socket", DefiniteNoEffect: true, Cause: err}
	}
	return writeSocketSubmit(connection, submitter.token, prompt)
}

var _ TerminalSubmitter = (*SocketSubmitter)(nil)
