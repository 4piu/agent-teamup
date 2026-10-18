package claudedriver

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	maximumFrame       = 24 << 10
	maximumConnections = 32
	handshakeTimeout   = 2 * time.Second
)

// Server exposes one driver through a private, same-UID Unix socket. Each
// connection carries exactly one request and response; reconnect/replay safety
// is owned by Driver rather than by transport state.
type Server struct {
	listener       *net.UnixListener
	path           string
	driver         *Driver
	ctx            context.Context
	cancel         context.CancelFunc
	limit          chan struct{}
	contextMu      sync.RWMutex
	managedContext *teamup.ManagedContext

	closeOnce sync.Once
	wg        sync.WaitGroup
}

func Listen(ctx context.Context, runtimeDirectory string, driver *Driver) (*Server, error) {
	if ctx == nil || driver == nil {
		return nil, errors.New("driver context and implementation are required")
	}
	if err := validatePrivateDirectory(runtimeDirectory); err != nil {
		return nil, err
	}
	var entropy [16]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return nil, errors.New("generate Claude driver socket name")
	}
	path := filepath.Join(runtimeDirectory, "claude-driver-"+hex.EncodeToString(entropy[:])+".sock")
	if len(path) > 100 {
		return nil, errors.New("Claude driver socket path is too long")
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, errors.New("listen on Claude driver socket")
	}
	listener.SetUnlinkOnClose(true)
	if err = os.Chmod(path, 0o600); err != nil {
		_ = listener.Close()
		return nil, errors.New("protect Claude driver socket")
	}
	serverCtx, cancel := context.WithCancel(ctx)
	server := &Server{listener: listener, path: path, driver: driver, ctx: serverCtx, cancel: cancel, limit: make(chan struct{}, maximumConnections)}
	server.wg.Add(1)
	go server.accept()
	return server, nil
}

func (server *Server) Path() string { return server.path }

// Execute runs one delivery request through the same driver the private socket
// serves, in process: the manager's own direct messages take exactly the path a
// room delivery does, with the same replay protection and recording.
func (server *Server) Execute(ctx context.Context, request Request) Response {
	return server.driver.Execute(ctx, request)
}

func (server *Server) SetManagedContext(value teamup.ManagedContext) error {
	if value.SessionHandle == "" || value.SubjectNamespace != "claude" || value.SubjectValue != server.driver.sessionID || value.Owner.BindingID != server.driver.bindingID || value.Owner.ControlMode != "managed" || value.Owner.Revision < 1 {
		return errors.New("invalid managed Claude bootstrap context")
	}
	server.contextMu.Lock()
	defer server.contextMu.Unlock()
	if server.managedContext != nil && (server.managedContext.SubjectValue != value.SubjectValue || server.managedContext.Owner != value.Owner) {
		return errors.New("managed Claude acquisition changed")
	}
	server.managedContext = &value
	return nil
}

func (server *Server) Close() error {
	var result error
	server.closeOnce.Do(func() {
		server.cancel()
		result = server.listener.Close()
		server.wg.Wait()
	})
	if errors.Is(result, net.ErrClosed) {
		return nil
	}
	return result
}

func (server *Server) accept() {
	defer server.wg.Done()
	for {
		connection, err := server.listener.AcceptUnix()
		if err != nil {
			return
		}
		select {
		case server.limit <- struct{}{}:
			server.wg.Add(1)
			go server.serve(connection)
		default:
			_ = connection.Close()
		}
	}
}

func (server *Server) serve(connection *net.UnixConn) {
	defer server.wg.Done()
	defer func() { <-server.limit }()
	defer connection.Close()
	if err := validatePeerUID(connection); err != nil {
		return
	}
	_ = connection.SetReadDeadline(time.Now().Add(handshakeTimeout))
	reader := bufio.NewReaderSize(connection, maximumFrame+1)
	var request Request
	if err := readFrame(reader, &request); err != nil {
		return
	}
	_ = connection.SetReadDeadline(time.Time{})
	var response Response
	if request.Method == "managed-context" {
		server.contextMu.RLock()
		value := server.managedContext
		server.contextMu.RUnlock()
		response = failure(request, "managed_context_unavailable", "The exact managed acquisition is not armed for room attachment.")
		if request.Version == ProtocolVersion && request.BindingID == server.driver.bindingID && request.NativeSessionID == server.driver.sessionID && request.InputID == "" && request.CommandUUID == "" && request.Text == "" && value != nil {
			response = Response{Version: ProtocolVersion, NativeSessionID: request.NativeSessionID, Outcome: "succeeded", ManagedContext: value}
		}
	} else if request.Method == MethodStatus {
		// Exact binding and session, and nothing else, before reading this
		// driver's own controller; the answer is the controller's view now.
		response = failure(request, "invalid_request", "the private Claude status request was rejected")
		if request.Version == ProtocolVersion && request.BindingID == server.driver.bindingID && request.NativeSessionID == server.driver.sessionID && request.InputID == "" && request.CommandUUID == "" && request.Text == "" {
			response = statusResponse(request.NativeSessionID, server.driver.control.Activity(),
				time.Now().UTC().Format(time.RFC3339Nano), RuntimeFrom(server.driver.control.Runtime()))
		}
	} else {
		response = server.driver.Execute(server.ctx, request)
	}
	_ = connection.SetWriteDeadline(time.Now().Add(handshakeTimeout))
	_ = writeFrame(connection, response)
}

func readFrame(reader *bufio.Reader, target any) error {
	line, err := reader.ReadBytes('\n')
	if err != nil || len(line) == 0 {
		return errors.New("read bounded Claude driver frame")
	}
	decoder := json.NewDecoder(strings.NewReader(string(line)))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(target); err != nil {
		return errors.New("decode Claude driver frame")
	}
	var trailing any
	if err = decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return errors.New("decode trailing Claude driver data")
	}
	return nil
}

// statusResponse is the status answer with the stream's runtime, or with
// the activity alone if the runtime would not fit one bounded frame.
func statusResponse(sessionID, status, observedAt string, runtime *Runtime) Response {
	response := Response{Version: ProtocolVersion, NativeSessionID: sessionID, Outcome: "succeeded",
		Status: status, ObservedAt: observedAt, Runtime: runtime}
	if data, err := json.Marshal(response); err != nil || len(data)+1 > maximumFrame {
		response.Runtime = nil
	}
	return response
}

func writeFrame(writer io.Writer, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return errors.New("encode bounded Claude driver frame")
	}
	data = append(data, '\n')
	for len(data) > 0 {
		written, writeErr := writer.Write(data)
		if writeErr != nil {
			return errors.New("write Claude driver frame")
		}
		if written == 0 {
			return io.ErrShortWrite
		}
		data = data[written:]
	}
	return nil
}

func validatePrivateDirectory(path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return errors.New("Claude driver directory must be canonical and absolute")
	}
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0o077 != 0 {
		return errors.New("Claude driver directory is not private")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Getuid()) {
		return errors.New("Claude driver directory has the wrong owner")
	}
	return nil
}
