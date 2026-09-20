// Package codex implements the first Teamup BYOC connector profile.
package codex

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	AdapterID        = "teamup.codex"
	AdapterVersion   = "1"
	SubjectNamespace = "codex/thread-v1"
	QueueMethodID    = "codex/queue-message"
	threadIDMetaKey  = "threadId"
)

// Attachment is the stable Teamup identity created for one native Codex
// thread. Channel and instruction details are added as the room tools land.
type Attachment struct {
	MemberID      string   `json:"member_id"`
	NativeSubject string   `json:"native_subject"`
	ChannelIDs    []string `json:"channel_ids"`
}

// Room is the project chat session owned by this MCP process.
type Room interface {
	Attachment() Attachment
	Close(context.Context) error
}

type roomFactory func(context.Context, string) (Room, error)

// Connector binds exactly one Codex root thread to one Teamup agent session.
type Connector struct {
	ctx     context.Context
	factory roomFactory

	mu      sync.Mutex
	subject string
	room    Room
}

func newConnector(ctx context.Context, factory roomFactory) *Connector {
	return &Connector{ctx: ctx, factory: factory}
}

// NewServer constructs the profile's stdio-compatible MCP server.
func (connector *Connector) NewServer() *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{Name: "teamup-codex", Version: AdapterVersion}, &mcp.ServerOptions{
		Instructions: "Teamup is a project chatroom. Recipients are explicit; delivery success is native queue acceptance, not task completion.",
		Capabilities: &mcp.ServerCapabilities{},
	})
	mcp.AddTool(server, &mcp.Tool{
		Name:        "attach",
		Description: "Attach this exact Codex root thread to its project Teamup room. Normally invoked by the trusted SessionStart hook.",
	}, connector.attach)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "status",
		Description: "Report the Teamup identity bound to this exact Codex root thread.",
	}, connector.status)
	return server
}

type attachInput struct {
	NativeSubject string `json:"native_subject" jsonschema:"canonical Codex root thread UUID"`
	Source        string `json:"source" jsonschema:"Codex SessionStart source"`
}

type attachOutput struct {
	Attached      bool     `json:"attached"`
	MemberID      string   `json:"member_id"`
	NativeSubject string   `json:"native_subject"`
	ChannelIDs    []string `json:"channel_ids"`
}

func (connector *Connector) attach(ctx context.Context, request *mcp.CallToolRequest, input attachInput) (*mcp.CallToolResult, attachOutput, error) {
	trusted, err := trustedThreadID(request)
	if err != nil {
		return nil, attachOutput{}, err
	}
	asserted, err := canonicalThreadID(input.NativeSubject)
	if err != nil || asserted != input.NativeSubject {
		return nil, attachOutput{}, errors.New("native_subject must be a canonical Codex thread UUID")
	}
	if trusted != asserted {
		return nil, attachOutput{}, errors.New("native_subject does not match Codex-owned thread metadata")
	}
	if input.Source == "" || strings.TrimSpace(input.Source) != input.Source || len(input.Source) > 64 {
		return nil, attachOutput{}, errors.New("invalid SessionStart source")
	}

	connector.mu.Lock()
	defer connector.mu.Unlock()
	if connector.subject != "" && connector.subject != trusted {
		return nil, attachOutput{}, errors.New("this MCP process is already bound to another Codex thread")
	}
	if connector.room == nil {
		room, attachErr := connector.factory(connector.ctx, trusted)
		if attachErr != nil {
			return nil, attachOutput{}, fmt.Errorf("attach Teamup room: %w", attachErr)
		}
		connector.subject = trusted
		connector.room = room
	}
	attachment := connector.room.Attachment()
	return nil, attachOutput{
		Attached: true, MemberID: attachment.MemberID, NativeSubject: attachment.NativeSubject,
		ChannelIDs: append([]string(nil), attachment.ChannelIDs...),
	}, nil
}

type statusInput struct{}

type statusOutput struct {
	Attached       bool   `json:"attached"`
	MemberID       string `json:"member_id,omitempty"`
	NativeSubject  string `json:"native_subject,omitempty"`
	DeliveryMethod string `json:"delivery_method,omitempty"`
}

func (connector *Connector) status(_ context.Context, request *mcp.CallToolRequest, _ statusInput) (*mcp.CallToolResult, statusOutput, error) {
	trusted, err := trustedThreadID(request)
	if err != nil {
		return nil, statusOutput{}, err
	}
	connector.mu.Lock()
	defer connector.mu.Unlock()
	if connector.subject == "" || connector.room == nil {
		return nil, statusOutput{}, errors.New("this Codex thread is not attached; run the Teamup SessionStart attach hook")
	}
	if connector.subject != trusted {
		return nil, statusOutput{}, errors.New("Codex-owned thread metadata conflicts with the bound identity")
	}
	attachment := connector.room.Attachment()
	return nil, statusOutput{
		Attached: true, MemberID: attachment.MemberID, NativeSubject: attachment.NativeSubject,
		DeliveryMethod: QueueMethodID,
	}, nil
}

func trustedThreadID(request *mcp.CallToolRequest) (string, error) {
	if request == nil || request.Params == nil {
		return "", errors.New("missing Codex-owned tool metadata")
	}
	raw, ok := request.Params.Meta[threadIDMetaKey]
	if !ok {
		return "", errors.New("missing Codex-owned thread metadata")
	}
	value, ok := raw.(string)
	if !ok {
		return "", errors.New("invalid Codex-owned thread metadata")
	}
	canonical, err := canonicalThreadID(value)
	if err != nil || canonical != value {
		return "", errors.New("Codex-owned thread metadata is not a canonical UUID")
	}
	return canonical, nil
}

func canonicalThreadID(value string) (string, error) {
	parsed, err := uuid.Parse(value)
	if err != nil {
		return "", err
	}
	return parsed.String(), nil
}

// Close releases the Teamup logical session without affecting the Codex
// conversation.
func (connector *Connector) Close(ctx context.Context) error {
	connector.mu.Lock()
	room := connector.room
	connector.room = nil
	connector.mu.Unlock()
	if room == nil {
		return nil
	}
	return room.Close(ctx)
}

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }

// RunMCP serves the Codex connector over the supplied stdio streams.
func RunMCP(ctx context.Context, stdin io.Reader, stdout io.Writer, codexBinary string) error {
	connector := newConnector(ctx, func(ctx context.Context, subject string) (Room, error) {
		return newLocalRoom(ctx, subject, codexBinary)
	})
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), localRequestTimeout)
		defer cancel()
		_ = connector.Close(closeCtx)
	}()
	transport := &mcp.IOTransport{
		Reader: io.NopCloser(stdin), Writer: nopWriteCloser{stdout}, MaxLineLength: 1 << 20,
	}
	return connector.NewServer().Run(ctx, transport)
}
