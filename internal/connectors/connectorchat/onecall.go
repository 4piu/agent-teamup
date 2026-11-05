package connectorchat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/4piu/agent-teamup/internal/settings"
)

// A maximal text can expand sixfold in JSON; the remaining request contains
// at most 128 recipient IDs, one reply ID and the fixed request fields.
const MaximumToolInputBytes = 6*settings.MaxMessageBytesCeiling + 64<<10

var ErrUnsupportedToolMethod = errors.New("unsupported Teamup tool method; reinstall the project's Teamup connector and reload the harness MCP or extension")

// ToolRoom is the raw operation surface. It never drains instruction changes;
// presentation belongs to the caller and its actual output encoder.
type ToolRoom interface {
	Attachment() Attachment
	Connected() bool
	Snapshot(context.Context) (map[string]any, error)
	Send(context.Context, SendRequest) (map[string]any, error)
	TakeInstructionUpdates() []Instruction
	Close(context.Context) error
}

type oneCallMailboxRoom interface {
	ToolRoom
	RenderedToolRoom
	EnsureConnected(context.Context) error
	PresentationSettings(context.Context) (settings.Settings, error)
	PendingInstructionUpdates() []Instruction
	ConsumePresentedInstructions([]Instruction) int
	RoomInstructionsReader
	PendingRoomInstructions() *PresentedRoomInstructions
	ConsumePresentedRoomInstructions(*PresentedRoomInstructions) bool
}

type ToolRoomFactory func(context.Context) (ToolRoom, error)

// RunOneCall validates before attachment, presents one JSON string and closes
// its logical session. The harness presents that string verbatim as tool text.
// Decision: use the same projections and selective decoration as persistent
// tools. Serves: bounded output and explicit per-entry acknowledgment on every
// path. Evidence: the old isolated path still used a removed cursor endpoint.
// Alternative: keep a second tool protocol. Cost: a room presentation contract
// and one encoder measurement, with no native effect or background worker.
func RunOneCall(ctx context.Context, input io.Reader, output io.Writer, method string, factory ToolRoomFactory) error {
	if !ValidOneCallMethod(method) {
		return ErrUnsupportedToolMethod
	}
	if factory == nil {
		return errors.New("Teamup room factory is required")
	}
	raw, err := io.ReadAll(io.LimitReader(input, MaximumToolInputBytes+1))
	if err != nil {
		return err
	}
	if len(raw) > MaximumToolInputBytes {
		return errors.New("Teamup tool input exceeds the maximum encoded message request")
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		raw = []byte("{}")
	}
	if err := ValidateToolInput(method, raw); err != nil {
		return err
	}
	callRoom, err := factory(ctx)
	if err != nil {
		return err
	}
	if callRoom == nil {
		return errors.New("valid Teamup room is required")
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = callRoom.Close(closeCtx)
	}()
	room, ok := callRoom.(oneCallMailboxRoom)
	if !ok {
		return errors.New("Teamup room does not provide mailbox presentation")
	}
	policy, err := room.PresentationSettings(ctx)
	if err != nil {
		return err
	}
	if err := policy.Validate(); err != nil {
		return err
	}
	size := func(text string) (int, error) {
		var encoded bytes.Buffer
		encoder := json.NewEncoder(&encoded)
		encoder.SetEscapeHTML(false)
		err := encoder.Encode(text)
		return encoded.Len(), err
	}
	snapshot := map[string]any{}
	if method == "inbox" || method == "message" || method == "history" {
		if snapshot, err = room.Snapshot(ctx); err != nil {
			return err
		}
	}
	p, err := MailboxPresentationFromSnapshot(room.Attachment().MemberID, snapshot, policy, size)
	if err != nil {
		return err
	}
	ctx, p.ResolveSettings = BindOperationSettings(ctx, room)
	var base RenderedMailbox
	if RenderedToolMethod(method) {
		base, err = ExecuteRenderedTool(ctx, room, method, raw, p)
	} else {
		var receipt map[string]any
		receipt, err = ExecuteTool(ctx, room, method, raw)
		if err == nil {
			base, err = RenderMailboxReceipt(receipt, p)
		}
	}
	if err != nil {
		return err
	}
	result := base
	if !base.RoomPolicyRead && base.PresentedRoomInstructions == nil {
		result, err = DecorateRoomInstructions(result, room.PendingRoomInstructions(), p)
		if err != nil {
			return err
		}
	}
	if !base.RoomPolicyRead {
		result, err = DecorateMailboxInstructions(result, room.PendingInstructionUpdates(), p)
		if err != nil {
			return err
		}
		if result, err = DecorateBuildNotice(result, room, p); err != nil {
			return err
		}
	}
	encoder := json.NewEncoder(output)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(result.Text); err != nil {
		return err
	}
	room.ConsumePresentedInstructions(result.PresentedInstructions)
	room.ConsumePresentedRoomInstructions(result.PresentedRoomInstructions)
	ConsumePresentedBuildNotice(room, result.PresentedBuildNotice)
	ReportMailboxSeen(ctx, room, result)
	return nil
}

// ExecuteTool executes only raw identity/status and mutation operations. It
// never presents or consumes instruction changes; rendered reads and explicit
// acknowledgments use ExecuteRenderedTool with the caller's actual encoder.
func ExecuteTool(ctx context.Context, room ToolRoom, method string, raw []byte) (map[string]any, error) {
	if !ValidOneCallMethod(method) || RenderedToolMethod(method) {
		return nil, ErrUnsupportedToolMethod
	}
	if room == nil {
		return nil, errors.New("valid Teamup room is required")
	}
	if err := ValidateToolInput(method, raw); err != nil {
		return nil, err
	}
	switch method {
	case "status":
		attachment := room.Attachment()
		return map[string]any{"attached": true, "connected": room.Connected(), "member_id": attachment.MemberID,
			"authority_epoch": attachment.AuthorityEpoch, "native_subject": attachment.NativeSubject}, nil
	case "send":
		var request SendRequest
		_ = decodeOneCallInput(raw, &request)
		return room.Send(ctx, request)
	case "leave":
		var request LeaveInput
		_ = decodeOneCallInput(raw, &request)
		return ExecuteLeave(ctx, room, request)
	}
	if RoomAdminTool(method) {
		admin, ok := room.(RoomAdminRoom)
		if !ok {
			return nil, errors.New("Teamup room does not provide room administration")
		}
		return ExecuteRoomAdmin(ctx, admin, method, raw)
	}
	return nil, ErrUnsupportedToolMethod
}

// ValidateToolInput checks a tool call before any room acquisition.
func ValidateToolInput(method string, raw []byte) error {
	return validateOneCallInput(method, raw)
}

func validateOneCallInput(method string, raw []byte) error {
	if len(raw) == 0 || len(raw) > MaximumToolInputBytes {
		return errors.New("Teamup tool input must be bounded JSON")
	}
	if RenderedToolMethod(method) {
		return ValidateRenderedTool(method, raw)
	}
	switch method {
	case "join":
		var request JoinRequest
		if err := decodeOneCallInput(raw, &request); err != nil {
			return err
		}
		return ValidateJoinKey(request.IdempotencyKey)
	case "status":
		return decodeOneCallInput(raw, &EmptyInput{})
	case "send":
		var request SendRequest
		if err := decodeOneCallInput(raw, &request); err != nil {
			return err
		}
		return ValidateSend(request)
	case "leave":
		return ValidateLeavePayload(raw)
	}
	if RoomAdminTool(method) {
		_, err := EncodeRoomAdmin(method, raw)
		return err
	}
	return ErrUnsupportedToolMethod
}

func decodeOneCallInput(raw []byte, target any) error {
	if err := checkToolObject(raw); err != nil {
		return err
	}
	if err := checkCanonicalFields(raw, target); err != nil {
		return err
	}
	switch target.(type) {
	case *HistoryRequest, *MailboxRequest, *QuestionBatchesRequest, *WorkerHistoryInput:
		if err := checkExplicitLimit(raw); err != nil {
			return err
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("decode Teamup tool input: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return errors.New("Teamup tool input has trailing JSON data")
	}
	return nil
}

func ValidOneCallMethod(value string) bool {
	return RenderedToolMethod(value) || value == "status" || value == "send" || value == "leave" || RoomAdminTool(value)
}

// checkToolObject also rejects null, which encoding/json accepts into structs.
func checkToolObject(raw []byte) error {
	if len(raw) == 0 || len(raw) > MaximumToolInputBytes {
		return errors.New("Teamup tool input must be bounded JSON")
	}
	if trimmed := bytes.TrimSpace(raw); len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("Teamup tool input must be a JSON object")
	}
	return nil
}

func checkExplicitLimit(raw []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	if value, set := fields["limit"]; set {
		var limit int
		if bytes.Equal(bytes.TrimSpace(value), []byte("null")) || json.Unmarshal(value, &limit) != nil || limit < 1 || limit > 100 {
			return errors.New("limit must be between 1 and 100 when set")
		}
	}
	return nil
}
