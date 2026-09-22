// Package copilotbridge provides one credentialed, binding-scoped loopback
// Streamable HTTP MCP endpoint for a managed Copilot ACP session.
package copilotbridge

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/copilotacp"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	maximumToolOutput = 24 << 20
	maximumToolError  = 512
)

type Options struct {
	TeamupExecutable string
	Directory        string
	Environment      []string
}

type AttachEvidence struct {
	SessionID string
	MemberID  string
}

type Bridge struct {
	listener    net.Listener
	server      *http.Server
	token       string
	path        string
	teamup      string
	directory   string
	environment []string

	mu        sync.RWMutex
	sessionID string
	attach    chan AttachEvidence
	done      chan struct{}
	serveErr  error
	closeOnce sync.Once
}

type emptyInput struct{}
type historyInput struct {
	AfterSequence      *int64 `json:"after_sequence,omitempty"`
	AtOrBeforeSequence *int64 `json:"at_or_before_sequence,omitempty"`
	Limit              int    `json:"limit,omitempty"`
	ChannelID          string `json:"channel_id,omitempty"`
	SenderMemberID     string `json:"sender_member_id,omitempty"`
	RecipientMemberID  string `json:"recipient_member_id,omitempty"`
	ReplyToMessageID   string `json:"reply_to_message_id,omitempty"`
	Importance         string `json:"importance,omitempty"`
}
type inboxInput struct {
	AfterSequence      *int64 `json:"after_sequence,omitempty"`
	AtOrBeforeSequence *int64 `json:"at_or_before_sequence,omitempty"`
	Limit              int    `json:"limit,omitempty"`
}
type deliveryInput struct {
	MethodID        string         `json:"method_id"`
	ContractVersion int64          `json:"contract_version"`
	Arguments       map[string]any `json:"arguments"`
}
type sendInput struct {
	IdempotencyKey     string         `json:"idempotency_key"`
	ChannelID          string         `json:"channel_id"`
	RecipientMemberIDs []string       `json:"recipient_member_ids"`
	Text               string         `json:"text"`
	Format             string         `json:"format,omitempty"`
	Importance         string         `json:"importance,omitempty"`
	CorrelationID      string         `json:"correlation_id,omitempty"`
	AllowOfflineAgent  bool           `json:"allow_offline_agent,omitempty"`
	Delivery           *deliveryInput `json:"delivery,omitempty"`
}
type replyInput struct {
	IdempotencyKey     string         `json:"idempotency_key"`
	MessageID          string         `json:"message_id"`
	ChannelID          string         `json:"channel_id"`
	RecipientMemberIDs []string       `json:"recipient_member_ids"`
	Text               string         `json:"text"`
	Format             string         `json:"format,omitempty"`
	Importance         string         `json:"importance,omitempty"`
	CorrelationID      string         `json:"correlation_id,omitempty"`
	AllowOfflineAgent  bool           `json:"allow_offline_agent,omitempty"`
	Delivery           *deliveryInput `json:"delivery,omitempty"`
}
type acknowledgeInput struct {
	ThroughSequence int64 `json:"through_sequence"`
}

func Listen(parent context.Context, options Options) (*Bridge, error) {
	if parent == nil || !filepath.IsAbs(options.TeamupExecutable) || filepath.Clean(options.TeamupExecutable) != options.TeamupExecutable {
		return nil, errors.New("absolute Teamup executable and context are required")
	}
	if !filepath.IsAbs(options.Directory) || filepath.Clean(options.Directory) != options.Directory {
		return nil, errors.New("canonical absolute project directory is required")
	}
	info, err := os.Stat(options.TeamupExecutable)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return nil, errors.New("Teamup executable is not an executable regular file")
	}
	token, err := randomToken(32)
	if err != nil {
		return nil, err
	}
	pathToken, err := randomToken(18)
	if err != nil {
		return nil, err
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	bridge := &Bridge{
		listener: listener, token: token, path: "/mcp/" + pathToken,
		teamup: options.TeamupExecutable, directory: options.Directory,
		environment: append([]string(nil), options.Environment...), attach: make(chan AttachEvidence, 1), done: make(chan struct{}),
	}
	mcpServer := mcp.NewServer(&mcp.Implementation{Name: "teamup-copilot-managed", Version: "1"}, nil)
	bridge.registerTools(mcpServer)
	// Copilot 1.0.86 sends the 2025-11-25 protocol marker on every HTTP
	// request. The SDK's stateful transport rejects that marker as a newer
	// per-request shape; stateless mode is sufficient because Teamup exposes
	// only request/response tools and owns binding state outside MCP sessions.
	transport := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return mcpServer }, &mcp.StreamableHTTPOptions{Stateless: true})
	handler := http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != bridge.path || !bridge.authorized(request) {
			http.NotFound(writer, request)
			return
		}
		transport.ServeHTTP(writer, request)
	})
	bridge.server = &http.Server{Handler: handler, ReadHeaderTimeout: 2 * time.Second, IdleTimeout: 30 * time.Second}
	go func() {
		err := bridge.server.Serve(listener)
		if !errors.Is(err, http.ErrServerClosed) {
			bridge.mu.Lock()
			bridge.serveErr = err
			bridge.mu.Unlock()
		}
		close(bridge.done)
	}()
	go func() {
		select {
		case <-parent.Done():
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = bridge.Close(ctx)
		case <-bridge.done:
		}
	}()
	return bridge, nil
}

func (bridge *Bridge) MCPServer() copilotacp.MCPServer {
	return copilotacp.MCPServer{
		Type: "http", Name: "teamup",
		URL:     "http://" + bridge.listener.Addr().String() + bridge.path,
		Headers: []copilotacp.HTTPHeader{{Name: "Authorization", Value: "Bearer " + bridge.token}},
	}
}

func (bridge *Bridge) Bind(sessionID string) error {
	if !copilotacp.ValidSessionID(sessionID) {
		return errors.New("exact Copilot ACP session ID is required")
	}
	bridge.mu.Lock()
	defer bridge.mu.Unlock()
	if bridge.sessionID != "" {
		return errors.New("Copilot bridge is already bound")
	}
	select {
	case <-bridge.done:
		return errors.New("Copilot bridge is closed")
	default:
	}
	bridge.sessionID = sessionID
	return nil
}

func (bridge *Bridge) AwaitAttach(ctx context.Context) (AttachEvidence, error) {
	select {
	case evidence := <-bridge.attach:
		return evidence, nil
	case <-bridge.done:
		return AttachEvidence{}, errors.New("Copilot bridge closed before attachment")
	case <-ctx.Done():
		return AttachEvidence{}, ctx.Err()
	}
}

func (bridge *Bridge) Done() <-chan struct{} { return bridge.done }

func (bridge *Bridge) Close(ctx context.Context) error {
	bridge.closeOnce.Do(func() {
		_ = bridge.server.Shutdown(ctx)
	})
	select {
	case <-bridge.done:
		bridge.mu.RLock()
		err := bridge.serveErr
		bridge.mu.RUnlock()
		return err
	case <-ctx.Done():
		_ = bridge.server.Close()
		return ctx.Err()
	}
}

func (bridge *Bridge) authorized(request *http.Request) bool {
	host, port, err := net.SplitHostPort(request.Host)
	if err != nil || host != "127.0.0.1" || port == "" {
		return false
	}
	remoteHost, _, err := net.SplitHostPort(request.RemoteAddr)
	if err != nil || remoteHost != "127.0.0.1" {
		return false
	}
	wanted := "Bearer " + bridge.token
	provided := request.Header.Get("Authorization")
	return len(provided) == len(wanted) && subtle.ConstantTimeCompare([]byte(provided), []byte(wanted)) == 1
}

func (bridge *Bridge) registerTools(server *mcp.Server) {
	addTool[emptyInput](bridge, server, "status", "Attach this exact managed Copilot conversation and report its Teamup identity and context.")
	addTool[emptyInput](bridge, server, "read_instructions", "Read current Teamup channel instructions.")
	addTool[emptyInput](bridge, server, "room_snapshot", "Read current Teamup members, channels, cohorts, instructions, presence, and inbox cursor.")
	addTool[historyInput](bridge, server, "history", "Read bounded Teamup room history.")
	addTool[inboxInput](bridge, server, "inbox", "Read messages explicitly addressed to this member.")
	addTool[sendInput](bridge, server, "send", "Send a Teamup message with explicit channel and recipients.")
	addTool[replyInput](bridge, server, "reply", "Reply to a Teamup message with explicit channel and recipients.")
	addTool[acknowledgeInput](bridge, server, "acknowledge", "Advance this member's addressed-inbox cursor.")
}

func addTool[Input any](bridge *Bridge, server *mcp.Server, method, description string) {
	mcp.AddTool(server, &mcp.Tool{Name: method, Description: description}, func(ctx context.Context, _ *mcp.CallToolRequest, input Input) (*mcp.CallToolResult, any, error) {
		output, err := bridge.invoke(ctx, method, input)
		if err != nil {
			return nil, nil, err
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(output)}}}, nil, nil
	})
}

func (bridge *Bridge) invoke(ctx context.Context, method string, input any) ([]byte, error) {
	bridge.mu.RLock()
	sessionID := bridge.sessionID
	bridge.mu.RUnlock()
	if sessionID == "" {
		return nil, errors.New("Copilot bridge is not bound to a native session")
	}
	encoded, err := json.Marshal(input)
	if err != nil {
		return nil, err
	}
	command := exec.CommandContext(ctx, bridge.teamup, "connector", "copilot", "tool", "--session-id", sessionID, "--method", method)
	command.Dir = bridge.directory
	if bridge.environment != nil {
		command.Env = replaceEnvironment(bridge.environment, "PWD", bridge.directory)
	}
	command.Stdin = bytes.NewReader(encoded)
	var stdout, stderr boundedBuffer
	stdout.limit, stderr.limit = maximumToolOutput, maximumToolError
	command.Stdout, command.Stderr = &stdout, &stderr
	if err = command.Run(); err != nil {
		message := strings.TrimSpace(stderr.String())
		if message == "" {
			message = "Teamup connector tool failed"
		}
		return nil, errors.New(message)
	}
	output := stdout.Bytes()
	if len(output) == 0 || !json.Valid(output) {
		return nil, errors.New("Teamup connector tool returned invalid JSON")
	}
	if method == "status" {
		var status struct {
			MemberID      string `json:"member_id"`
			NativeSubject string `json:"native_subject"`
			Attached      bool   `json:"attached"`
		}
		if json.Unmarshal(output, &status) != nil || !status.Attached || status.MemberID == "" || status.NativeSubject != sessionID {
			return nil, errors.New("Teamup status returned mismatched attachment evidence")
		}
		select {
		case bridge.attach <- AttachEvidence{SessionID: sessionID, MemberID: status.MemberID}:
		default:
		}
	}
	return output, nil
}

func randomToken(size int) (string, error) {
	value := make([]byte, size)
	if _, err := rand.Read(value); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(value), nil
}

func replaceEnvironment(base []string, name, value string) []string {
	result := make([]string, 0, len(base)+1)
	for _, current := range base {
		if strings.SplitN(current, "=", 2)[0] != name {
			result = append(result, current)
		}
	}
	return append(result, name+"="+value)
}

type boundedBuffer struct {
	mu    sync.Mutex
	data  []byte
	limit int
}

func (buffer *boundedBuffer) Write(value []byte) (int, error) {
	buffer.mu.Lock()
	defer buffer.mu.Unlock()
	if remaining := buffer.limit - len(buffer.data); remaining > 0 {
		if len(value) < remaining {
			remaining = len(value)
		}
		buffer.data = append(buffer.data, value[:remaining]...)
	}
	return len(value), nil
}

func (buffer *boundedBuffer) Bytes() []byte {
	buffer.mu.Lock()
	defer buffer.mu.Unlock()
	return append([]byte(nil), buffer.data...)
}

func (buffer *boundedBuffer) String() string { return fmt.Sprintf("%s", buffer.Bytes()) }

var _ io.Writer = (*boundedBuffer)(nil)
