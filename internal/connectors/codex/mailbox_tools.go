package codex

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/settings"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type roomPolicyRoom interface {
	connectorchat.RoomInstructionsReader
	CurrentRoomInstructions() *connectorchat.RoomInstructions
	PendingRoomInstructions() *connectorchat.PresentedRoomInstructions
	ConsumePresentedRoomInstructions(*connectorchat.PresentedRoomInstructions) bool
	SessionGeneration() uint64
}

type mailboxRoom interface {
	Room
	connectorchat.RenderedToolRoom
	PendingInstructionUpdates() []Instruction
	ConsumePresentedInstructions([]Instruction) int
}

func codexMCPImplementation() mcp.Implementation {
	return mcp.Implementation{Name: "teamup-codex", Version: AdapterVersion}
}

func (connector *Connector) receiptPresentation(ctx context.Context, request *mcp.CallToolRequest) (connectorchat.MailboxPresentation, error) {
	policy, err := connector.projectSettings(ctx)
	if err == nil {
		err = policy.Validate()
	}
	return connectorchat.MailboxPresentation{MaxBytes: int(policy.MaxToolResultBytes), EncodedSize: connectorchat.MailboxMCPTextSizer(request, codexMCPImplementation())}, err
}

func (connector *Connector) boundReceiptPresentation(ctx context.Context, request *mcp.CallToolRequest, room Room) (context.Context, connectorchat.MailboxPresentation, error) {
	p, err := connector.receiptPresentation(ctx, request)
	if source, ok := room.(interface {
		PresentationSettings(context.Context) (settings.Settings, error)
	}); ok {
		policy, settingsErr := source.PresentationSettings(ctx)
		if settingsErr != nil {
			return ctx, connectorchat.MailboxPresentation{}, settingsErr
		}
		p.MaxBytes = int(policy.MaxToolResultBytes)
		err = nil
	}
	ctx, p.ResolveSettings = connectorchat.BindOperationSettings(ctx, room)
	return ctx, p, err
}

func (connector *Connector) projectSettings(ctx context.Context) (settings.Settings, error) {
	if connector.settings != nil {
		return connector.settings(ctx)
	}
	return settings.Defaults(), nil
}

func (connector *Connector) receiptResult(room Room, value any, p connectorchat.MailboxPresentation) (*mcp.CallToolResult, any, error) {
	base, err := connectorchat.RenderMailboxReceipt(value, p)
	if err != nil {
		return nil, nil, err
	}
	mailbox, ok := room.(mailboxRoom)
	if !ok {
		return nil, nil, errors.New("attached Codex room does not provide mailbox tools")
	}
	return connector.present(mailbox, base, p)
}

// Decision: serialize only pending-copy, pure decoration and selective
// consumption. Serves: an instruction change is presented once without
// blocking an unrelated foreground effect behind a network read. Evidence:
// shared decoration reports precisely the revisions actually rendered.
// Alternative: drain all changes before rendering, which loses withheld ones.
// Cost: one short per-connector presentation lock.
func (connector *Connector) present(room mailboxRoom, base connectorchat.RenderedMailbox, p connectorchat.MailboxPresentation) (*mcp.CallToolResult, any, error) {
	connector.presentMu.Lock()
	defer connector.presentMu.Unlock()
	rendered := base
	var err error
	policyRoom, hasPolicy := room.(roomPolicyRoom)
	if hasPolicy {
		// An explicit room read is already the requested whole actual version. Do
		// not append a newer policy and relabel its consumption metadata.
		if !base.RoomPolicyRead && base.PresentedRoomInstructions == nil {
			rendered, err = connectorchat.DecorateRoomInstructions(rendered, policyRoom.PendingRoomInstructions(), p)
		}
		if err != nil {
			return nil, nil, err
		}
	}
	if !base.RoomPolicyRead {
		rendered, err = connectorchat.DecorateMailboxInstructions(rendered, room.PendingInstructionUpdates(), p)
		if err != nil {
			return nil, nil, err
		}
		if rendered, err = connectorchat.DecorateBuildNotice(rendered, room, p); err != nil {
			return nil, nil, err
		}
	}
	result, structured, err := connectorchat.MailboxMCPText(rendered.Text)
	if err != nil {
		return nil, nil, err
	}
	if hasPolicy {
		policyRoom.ConsumePresentedRoomInstructions(rendered.PresentedRoomInstructions)
	}
	room.ConsumePresentedInstructions(rendered.PresentedInstructions)
	connectorchat.ConsumePresentedBuildNotice(room, rendered.PresentedBuildNotice)
	return result, structured, nil
}

func (connector *Connector) mailboxEntry(ctx context.Context, request *mcp.CallToolRequest, method string, input any) (*mcp.CallToolResult, any, error) {
	raw, err := json.Marshal(input)
	if err != nil {
		return nil, nil, err
	}
	if err := connectorchat.ValidateRenderedTool(method, raw); err != nil {
		return nil, nil, err
	}
	room, err := connector.boundChatRoom(request, method != "acknowledge")
	if err != nil {
		return nil, nil, err
	}
	mailbox, ok := room.(mailboxRoom)
	if !ok {
		return nil, nil, errors.New("attached Codex room does not provide mailbox tools")
	}
	policy, err := connector.projectSettings(ctx)
	if source, ok := room.(interface {
		PresentationSettings(context.Context) (settings.Settings, error)
	}); ok {
		policy, err = source.PresentationSettings(ctx)
	}
	if err != nil {
		return nil, nil, err
	}
	snapshot := map[string]any{}
	if method == "acknowledge" {
		// The POST is a passive finalizer. Foreground acquisition records use
		// separately and may reattach, without fetching a full snapshot.
		if err := room.ensureConnected(ctx); err != nil {
			return nil, nil, err
		}
	} else if method != "room_snapshot" && method != "read_instructions" {
		if snapshot, err = mailbox.Snapshot(ctx); err != nil {
			return nil, nil, err
		}
	}
	p, err := connectorchat.MailboxPresentationFromSnapshot(room.Attachment().MemberID, snapshot, policy, connectorchat.MailboxMCPTextSizer(request, codexMCPImplementation()))
	if err != nil {
		return nil, nil, err
	}
	ctx, p.ResolveSettings = connectorchat.BindOperationSettings(ctx, mailbox)
	base, err := connectorchat.ExecuteRenderedTool(ctx, mailbox, method, raw, p)
	if err != nil {
		return nil, nil, err
	}
	connector.markOnboardedAfterRead(nil)
	result, structured, err := connector.present(mailbox, base, p)
	if err == nil {
		connectorchat.ReportMailboxSeen(ctx, mailbox, base)
		if method == "inbox" || method == "message" || method == "acknowledge" {
			settleQueuedHint(ctx, mailbox)
		}
	}
	return result, structured, err
}
