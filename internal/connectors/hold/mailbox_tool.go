package hold

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/runtime"
	"github.com/4piu/agent-teamup/internal/settings"
)

// mailboxToolRoom is what the hold's mailbox tools need from a room.
type mailboxToolRoom interface {
	connectorchat.MailboxEntryRoom
	connectorchat.MailboxHistoryRoom
	Attachment() connectorchat.Attachment
	Snapshot(context.Context) (map[string]any, error)
}

// holdProjectSettings reads the project at the working directory, the same
// project the hold's room discovers.
var holdProjectSettings = func(ctx context.Context) (settings.Settings, error) {
	return runtime.ProjectSettings(ctx, "")
}

// errProjectionPending refuses unprojected reads that would not fit one
// result; their paged projections are not in this build.
var errProjectionPending = errors.New("Teamup cannot page this read in this build: its result exceeds max_tool_result_bytes")

// mailboxEntryMethod names the tools rendered as text by the shared renderers.
func mailboxEntryMethod(method string) bool {
	return method == "inbox" || method == "message" || method == "acknowledge" || method == "history"
}

// unprojectedRead names the structured reads that are not yet paged.
func unprojectedRead(method string) bool {
	return method == "room_snapshot" || method == "read_instructions"
}

func validateRenderedTool(method string, raw []byte) error {
	if method == "history" {
		return connectorchat.ValidateMailboxHistoryTool(raw)
	}
	return connectorchat.ValidateMailboxEntryTool(method, raw)
}

// encodeHoldJSON encodes like the hold stream: JSON without HTML escaping.
func encodeHoldJSON(value any) (json.RawMessage, error) {
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(encoded.Bytes(), []byte("\n")), nil
}

// toolResponseSize measures the tool_response frame line that carries result.
func toolResponseSize(id uint64, result any) (int, error) {
	encoded, err := encodeHoldJSON(result)
	if err != nil {
		return 0, err
	}
	frame, err := encodeHoldJSON(managedFrame{Kind: "tool_response", ID: id, Result: encoded})
	return len(frame) + 1, err
}

// executeMailboxTool runs inbox, message, acknowledge and history through the
// shared renderers. The result is the rendered text as a JSON string, which plugins
// present verbatim, measured in the exact tool_response frame carrying it.
func executeMailboxTool(ctx context.Context, room mailboxToolRoom, id uint64, method string, raw []byte) (json.RawMessage, error) {
	if err := validateRenderedTool(method, raw); err != nil {
		return nil, err
	}
	policy, err := holdProjectSettings(ctx)
	if err != nil {
		return nil, err
	}
	// Acknowledging renders only its receipt, so it reads no names.
	snapshot := map[string]any{}
	if method != "acknowledge" {
		if snapshot, err = room.Snapshot(ctx); err != nil {
			return nil, err
		}
	}
	presentation, err := connectorchat.MailboxPresentationFromSnapshot(room.Attachment().MemberID, snapshot, policy,
		func(text string) (int, error) { return toolResponseSize(id, text) })
	if err != nil {
		return nil, err
	}
	var rendered connectorchat.RenderedMailbox
	if method == "history" {
		rendered, err = connectorchat.ExecuteMailboxHistoryTool(ctx, room, raw, presentation)
	} else {
		rendered, err = connectorchat.ExecuteMailboxEntryTool(ctx, room, method, raw, presentation)
	}
	if err != nil {
		return nil, err
	}
	return encodeHoldJSON(rendered.Text)
}

// largestFrameID bounds every tool request ID: plugins issue JavaScript safe
// integers, so a frame measured with it is never smaller than the real one.
const largestFrameID = 1<<53 - 1

// boundUnprojected refuses an unprojected read whose tool_response frame
// would exceed the configured result budget.
func boundUnprojected(ctx context.Context, id uint64, method string, value any) error {
	if !unprojectedRead(method) {
		return nil
	}
	policy, err := holdProjectSettings(ctx)
	if err != nil {
		return err
	}
	size, err := toolResponseSize(id, value)
	if err != nil {
		return err
	}
	if int64(size) > policy.MaxToolResultBytes {
		return errProjectionPending
	}
	return nil
}
