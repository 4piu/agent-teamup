package codex

import (
	"context"
	"encoding/json"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/settings"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func (router *byocRouter) projectSettings(ctx context.Context) (settings.Settings, error) {
	if router.settings != nil {
		return router.settings(ctx)
	}
	return settings.Defaults(), nil
}

func (router *byocRouter) receipt(ctx context.Context, request *mcp.CallToolRequest, effect func(context.Context, pushRoom) (map[string]any, error)) (*mcp.CallToolResult, any, error) {
	return router.receiptWithProblems(ctx, request, effect, false, nil)
}

func (router *byocRouter) receiptWithProblems(ctx context.Context, request *mcp.CallToolRequest, effect func(context.Context, pushRoom) (map[string]any, error), problems bool, bound *connectorchat.StatusBound) (*mcp.CallToolResult, any, error) {
	ctx, slot, finish, err := router.begin(ctx, request)
	if err != nil {
		return nil, nil, err
	}
	defer finish()
	var p connectorchat.MailboxPresentation
	var room pushRoom
	value, err := router.callInSlot(ctx, slot, true, "", func(ctx context.Context, captured pushRoom) (map[string]any, error) {
		room = captured
		if bound != nil {
			// The status call's connection wait ends here; its room reads share
			// one budget from now on.
			if err := bound.Connected(ctx, captured); err != nil {
				return nil, err
			}
			_ = captured.ensureConnected(ctx)
		}
		policy, settingsErr := router.projectSettings(ctx)
		if source, ok := room.(interface {
			PresentationSettings(context.Context) (settings.Settings, error)
		}); ok {
			policy, settingsErr = source.PresentationSettings(ctx)
		}
		if settingsErr != nil {
			return nil, settingsErr
		}
		ctx, resolve := connectorchat.BindOperationSettings(ctx, room)
		p = connectorchat.MailboxPresentation{MaxBytes: int(policy.MaxToolResultBytes), EncodedSize: connectorchat.MailboxMCPTextSizer(request, codexMCPImplementation()), ResolveSettings: resolve}
		return effect(ctx, captured)
	})
	if err != nil {
		return nil, nil, err
	}
	base, err := connectorchat.RenderMailboxReceipt(value, p)
	if problems {
		base, err = renderStatusReceipt(value, room, p)
	}
	if err != nil {
		return nil, nil, err
	}
	return router.present(slot, room, base, p)
}

// Decision: read pages contain the shared projection, while status and effect
// receipts retain attachment ownership and cleanup diagnostics. Serves:
// independently pageable reads measured in their actual output frame.
// Evidence: cleanup diagnostics are known only after the foreground operation.
// Alternative: append them to an already measured page, breaking its budget.
// Cost: status is the ownership view; completed cleanup errors remain pending
// for a later receipt and Close rather than being attached to every read.
func (router *byocRouter) mailboxEntry(ctx context.Context, request *mcp.CallToolRequest, method string, input any) (*mcp.CallToolResult, any, error) {
	raw, err := json.Marshal(input)
	if err != nil {
		return nil, nil, err
	}
	if err := connectorchat.ValidateRenderedTool(method, raw); err != nil {
		return nil, nil, err
	}
	ctx, slot, finish, err := router.begin(ctx, request)
	if err != nil {
		return nil, nil, err
	}
	defer finish()
	var room pushRoom
	var base connectorchat.RenderedMailbox
	var p connectorchat.MailboxPresentation
	var result *mcp.CallToolResult
	var structured any
	_, err = router.callInSlot(ctx, slot, false, "", func(ctx context.Context, captured pushRoom) (map[string]any, error) {
		room = captured
		policy, settingsErr := router.projectSettings(ctx)
		if source, ok := room.(interface {
			PresentationSettings(context.Context) (settings.Settings, error)
		}); ok {
			policy, settingsErr = source.PresentationSettings(ctx)
		}
		if settingsErr != nil {
			return nil, settingsErr
		}
		snapshot := map[string]any{}
		if method != "room_snapshot" && method != "read_instructions" {
			if snapshot, err = room.Snapshot(ctx); err != nil {
				return nil, err
			}
		}
		p, err = connectorchat.MailboxPresentationFromSnapshot(room.Attachment().MemberID, snapshot, policy, connectorchat.MailboxMCPTextSizer(request, codexMCPImplementation()))
		if err != nil {
			return nil, err
		}
		ctx, p.ResolveSettings = connectorchat.BindOperationSettings(ctx, room)
		base, err = connectorchat.ExecuteRenderedTool(ctx, room, method, raw, p)
		if err != nil {
			return nil, err
		}
		// A pull-only borrow is closed by callInSlot on return. Finalize and
		// report while this captured session is still alive, never on a successor.
		slot.cache.capture(room)
		result, structured, err = router.present(slot, room, base, p)
		if err != nil {
			return nil, err
		}
		connectorchat.ReportMailboxSeen(ctx, room, base)
		return map[string]any{}, nil
	})
	if err != nil {
		return nil, nil, err
	}
	return result, structured, nil
}

func (router *byocRouter) present(slot *threadSlot, room pushRoom, base connectorchat.RenderedMailbox, p connectorchat.MailboxPresentation) (*mcp.CallToolResult, any, error) {
	// slot.gate spans the whole call. cache.mu additionally serializes against
	// retirement's capture, without holding it across network work.
	rendered, output, err := slot.cache.present(base, p)
	if err != nil {
		return nil, nil, err
	}
	room.ConsumePresentedInstructions(rendered.PresentedInstructions)
	return output, nil, nil
}
