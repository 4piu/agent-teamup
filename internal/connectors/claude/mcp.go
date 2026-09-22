// Package claude implements the manager-scoped Claude Code connector profile.
package claude

import (
	"context"
	"errors"
	"io"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	AdapterID        = "teamup.claude"
	AdapterVersion   = "1"
	SubjectNamespace = "claude-code/session/v1"
	QueueMethodID    = "claude/queue-message"
	closeTimeout     = 10 * time.Second
)

type Room interface {
	Attachment() connectorchat.Attachment
	EnsureConnected(context.Context) error
	Connected() bool
	Snapshot(context.Context) (map[string]any, error)
	History(context.Context, connectorchat.HistoryRequest, bool) (map[string]any, error)
	Send(context.Context, connectorchat.SendRequest) (map[string]any, error)
	Acknowledge(context.Context, int64) (map[string]any, error)
	TakeInstructionUpdates() []connectorchat.Instruction
	Close(context.Context) error
}

type RoomFactory func(context.Context, string) (Room, error)

// Connector is intentionally binding-scoped. The manager chooses and fences
// expectedSubject before Claude starts; the model's attach argument is checked
// against that value and is never identity evidence by itself.
type Connector struct {
	ctx             context.Context
	expectedSubject string
	factory         RoomFactory

	mu        sync.Mutex
	room      Room
	onboarded bool
	closed    bool
	driver    NativeDriver
	deliver   context.CancelFunc
	deliverWG sync.WaitGroup
}

func NewManagedConnector(ctx context.Context, expectedSubject string, factory RoomFactory) (*Connector, error) {
	return newManagedConnector(ctx, expectedSubject, factory, nil)
}

func NewManagedConnectorWithDriver(ctx context.Context, expectedSubject string, factory RoomFactory, driver NativeDriver) (*Connector, error) {
	if driver == nil {
		return nil, errors.New("Claude native delivery driver is required")
	}
	return newManagedConnector(ctx, expectedSubject, factory, driver)
}

func newManagedConnector(ctx context.Context, expectedSubject string, factory RoomFactory, driver NativeDriver) (*Connector, error) {
	canonical, err := canonicalSubject(expectedSubject)
	if err != nil || canonical != expectedSubject || factory == nil {
		return nil, errors.New("canonical manager-fenced Claude session and room factory are required")
	}
	return &Connector{ctx: ctx, expectedSubject: expectedSubject, factory: factory, driver: driver}, nil
}

func (connector *Connector) NewServer() *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{Name: "teamup-claude", Version: AdapterVersion}, &mcp.ServerOptions{
		Instructions: "Teamup is a project chatroom. This managed Claude session must call attach with the session UUID supplied by its manager before using room tools. Recipients and delivery methods are explicit.",
		Capabilities: &mcp.ServerCapabilities{},
	})
	mcp.AddTool(server, &mcp.Tool{Name: "attach", Description: "Attach this manager-fenced Claude session to its exact Teamup member."}, connector.attach)
	mcp.AddTool(server, &mcp.Tool{Name: "status", Description: "Report this managed Claude session's Teamup attachment and connectivity."}, connector.status)
	connectorchat.AddTools(server, connectorchat.ToolHandlers{
		RoomSnapshot: connector.roomSnapshot, History: connector.history, Inbox: connector.inbox,
		Send: connector.send, Acknowledge: connector.acknowledge, Reply: connector.reply,
	})
	return server
}

type attachInput struct {
	NativeSubject string `json:"native_subject" jsonschema:"exact manager-supplied Claude session UUID"`
}

type attachOutput struct {
	Attached      bool                        `json:"attached"`
	MemberID      string                      `json:"member_id"`
	NativeSubject string                      `json:"native_subject"`
	ChannelIDs    []string                    `json:"channel_ids"`
	Instructions  []connectorchat.Instruction `json:"instructions"`
}

func (connector *Connector) attach(_ context.Context, _ *mcp.CallToolRequest, input attachInput) (*mcp.CallToolResult, attachOutput, error) {
	canonical, err := canonicalSubject(input.NativeSubject)
	if err != nil || canonical != input.NativeSubject || input.NativeSubject != connector.expectedSubject {
		return nil, attachOutput{}, errors.New("native_subject does not match the manager-fenced Claude session")
	}
	room, err := connector.bind()
	if err != nil {
		return nil, attachOutput{}, err
	}
	attachment := room.Attachment()
	if initial, ok := room.(interface {
		AcknowledgeInitialInstructions() connectorchat.Attachment
	}); ok {
		attachment = initial.AcknowledgeInitialInstructions()
	}
	if attachment.NativeSubject != connector.expectedSubject || attachment.MemberID == "" {
		return nil, attachOutput{}, errors.New("Teamup room returned mismatched Claude identity")
	}
	if err = connector.startDeliveries(room); err != nil {
		return nil, attachOutput{}, err
	}
	connector.mu.Lock()
	connector.onboarded = true
	connector.mu.Unlock()
	return nil, attachOutput{
		Attached: true, MemberID: attachment.MemberID, NativeSubject: attachment.NativeSubject,
		ChannelIDs: append([]string(nil), attachment.ChannelIDs...), Instructions: append([]connectorchat.Instruction(nil), attachment.Instructions...),
	}, nil
}

type statusInput struct{}
type statusOutput struct {
	Attached           bool                        `json:"attached"`
	Connected          bool                        `json:"connected"`
	MemberID           string                      `json:"member_id,omitempty"`
	NativeSubject      string                      `json:"native_subject,omitempty"`
	DeliveryMethod     string                      `json:"delivery_method,omitempty"`
	InstructionUpdates []connectorchat.Instruction `json:"instruction_updates,omitempty"`
}

func (connector *Connector) status(ctx context.Context, _ *mcp.CallToolRequest, _ statusInput) (*mcp.CallToolResult, statusOutput, error) {
	room, err := connector.boundRoom()
	if err != nil {
		return nil, statusOutput{Attached: false}, nil
	}
	_ = room.EnsureConnected(ctx)
	attachment := room.Attachment()
	deliveryMethod := ""
	connector.mu.Lock()
	if connector.onboarded && connector.deliver != nil {
		deliveryMethod = QueueMethodID
	}
	connector.mu.Unlock()
	return nil, statusOutput{
		Attached:           true,
		Connected:          room.Connected(),
		MemberID:           attachment.MemberID,
		NativeSubject:      attachment.NativeSubject,
		DeliveryMethod:     deliveryMethod,
		InstructionUpdates: room.TakeInstructionUpdates(),
	}, nil
}

func (connector *Connector) startDeliveries(room Room) error {
	if connector.driver == nil {
		return nil
	}
	store, ok := room.(DeliveryStore)
	if !ok {
		return errors.New("managed Claude room does not implement core delivery storage")
	}
	pump, err := NewDeliveryPump(room, store, connector.driver)
	if err != nil {
		return err
	}
	connector.mu.Lock()
	defer connector.mu.Unlock()
	if connector.closed {
		return errors.New("managed Claude connector is closed")
	}
	if connector.deliver != nil {
		return nil
	}
	deliveryCtx, cancel := context.WithCancel(connector.ctx)
	connector.deliver = cancel
	connector.deliverWG.Add(1)
	go func() {
		defer connector.deliverWG.Done()
		pump.Run(deliveryCtx)
	}()
	return nil
}

func (connector *Connector) roomSnapshot(ctx context.Context, _ *mcp.CallToolRequest, _ connectorchat.EmptyInput) (*mcp.CallToolResult, any, error) {
	room, err := connector.onboardedRoom()
	if err != nil {
		return nil, nil, err
	}
	value, err := room.Snapshot(ctx)
	decorate(room, value, err)
	return nil, value, err
}

func (connector *Connector) history(ctx context.Context, _ *mcp.CallToolRequest, input connectorchat.HistoryRequest) (*mcp.CallToolResult, any, error) {
	room, err := connector.onboardedRoom()
	if err != nil {
		return nil, nil, err
	}
	value, err := room.History(ctx, input, false)
	decorate(room, value, err)
	return nil, value, err
}

func (connector *Connector) inbox(ctx context.Context, _ *mcp.CallToolRequest, input connectorchat.InboxRequest) (*mcp.CallToolResult, any, error) {
	room, err := connector.onboardedRoom()
	if err != nil {
		return nil, nil, err
	}
	value, err := room.History(ctx, connectorchat.HistoryRequest{
		AfterSequence:      input.AfterSequence,
		AtOrBeforeSequence: input.AtOrBeforeSequence,
		Limit:              input.Limit,
	}, true)
	decorate(room, value, err)
	return nil, value, err
}

func (connector *Connector) send(ctx context.Context, _ *mcp.CallToolRequest, input connectorchat.SendRequest) (*mcp.CallToolResult, any, error) {
	room, err := connector.onboardedRoom()
	if err != nil {
		return nil, nil, err
	}
	value, err := room.Send(ctx, input)
	decorate(room, value, err)
	return nil, value, err
}

func (connector *Connector) acknowledge(ctx context.Context, _ *mcp.CallToolRequest, input connectorchat.AcknowledgeInput) (*mcp.CallToolResult, any, error) {
	room, err := connector.onboardedRoom()
	if err != nil {
		return nil, nil, err
	}
	value, err := room.Acknowledge(ctx, input.ThroughSequence)
	decorate(room, value, err)
	return nil, value, err
}

func (connector *Connector) reply(ctx context.Context, request *mcp.CallToolRequest, input connectorchat.ReplyRequest) (*mcp.CallToolResult, any, error) {
	if input.MessageID == "" {
		return nil, nil, errors.New("message_id is required")
	}
	return connector.send(ctx, request, connectorchat.SendRequest{
		IdempotencyKey:     input.IdempotencyKey,
		ChannelID:          input.ChannelID,
		RecipientMemberIDs: input.RecipientMemberIDs,
		Text:               input.Text,
		Format:             input.Format,
		Importance:         input.Importance,
		ReplyToMessageID:   input.MessageID,
		CorrelationID:      input.CorrelationID,
		AllowOfflineAgent:  input.AllowOfflineAgent,
		Delivery:           input.Delivery,
	})
}

func (connector *Connector) bind() (Room, error) {
	connector.mu.Lock()
	defer connector.mu.Unlock()
	if connector.closed {
		return nil, errors.New("managed Claude connector is closed")
	}
	if connector.room != nil {
		return connector.room, nil
	}
	room, err := connector.factory(connector.ctx, connector.expectedSubject)
	if err != nil {
		return nil, err
	}
	if room == nil {
		return nil, errors.New("Teamup room factory returned no room")
	}
	attachment := room.Attachment()
	if attachment.NativeSubject != connector.expectedSubject || attachment.MemberID == "" {
		closeCtx, cancel := context.WithTimeout(context.Background(), closeTimeout)
		defer cancel()
		_ = room.Close(closeCtx)
		return nil, errors.New("Teamup room returned mismatched Claude identity")
	}
	connector.room = room
	return room, nil
}

func (connector *Connector) boundRoom() (Room, error) {
	connector.mu.Lock()
	defer connector.mu.Unlock()
	if connector.room == nil {
		return nil, errors.New("managed Claude session is not attached")
	}
	return connector.room, nil
}

func (connector *Connector) onboardedRoom() (Room, error) {
	connector.mu.Lock()
	defer connector.mu.Unlock()
	if connector.room == nil || !connector.onboarded {
		return nil, errors.New("Teamup onboarding is not complete; call attach first")
	}
	return connector.room, nil
}

func decorate(room Room, value map[string]any, err error) {
	if err == nil && value != nil {
		if updates := room.TakeInstructionUpdates(); len(updates) > 0 {
			value["instruction_updates"] = updates
		}
	}
}

func canonicalSubject(value string) (string, error) {
	parsed, err := uuid.Parse(value)
	if err != nil {
		return "", err
	}
	return parsed.String(), nil
}

func (connector *Connector) Close(ctx context.Context) error {
	connector.mu.Lock()
	room := connector.room
	deliver := connector.deliver
	connector.room = nil
	connector.onboarded = false
	connector.closed = true
	connector.deliver = nil
	connector.mu.Unlock()
	if deliver != nil {
		deliver()
	}
	done := make(chan struct{})
	go func() {
		connector.deliverWG.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		return ctx.Err()
	}
	if room == nil {
		return nil
	}
	return room.Close(ctx)
}

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }

func (connector *Connector) Run(ctx context.Context, input io.Reader, output io.Writer) error {
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), closeTimeout)
		defer cancel()
		_ = connector.Close(closeCtx)
	}()
	transport := &mcp.IOTransport{Reader: io.NopCloser(input), Writer: nopWriteCloser{output}, MaxLineLength: 1 << 20}
	return connector.NewServer().Run(ctx, transport)
}

// RunManagedMCP serves the request-local connector process configured by the
// session-manager plugin. It is not a BYOC bootstrap surface.
func RunManagedMCP(ctx context.Context, input io.Reader, output io.Writer, sessionID, bindingID, driverSocket string) error {
	driver, err := NewDriverClient(driverSocket, bindingID, sessionID)
	if err != nil {
		return err
	}
	connector, err := NewManagedConnectorWithDriver(ctx, sessionID, func(factoryCtx context.Context, subject string) (Room, error) {
		return NewManagedLocalRoom(factoryCtx, subject)
	}, driver)
	if err != nil {
		return err
	}
	return connector.Run(ctx, input, output)
}
