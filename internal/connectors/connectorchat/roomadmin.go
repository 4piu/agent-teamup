package connectorchat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Room administration for coordinators (owner, 2026-10-13). Each tool is one core request that the core already authorizes for a
// coordinator; the core refuses everyone else. The two worker tools (worker_tools.go) travel the same
// way: one core-authorized call on the agent session, though it takes several requests to follow. Every adapter shares this
// encoding, receipt and refusal, so the tools behave alike on each harness.

const (
	ToolCreateChannel       = "create_channel"
	ToolUpdateChannel       = "update_channel"
	ToolSetInstruction      = "set_instruction"
	ToolSetRoomInstructions = "set_room_instructions"
	ToolSetChannelAgents    = "set_channel_agents"
	ToolArchiveChannel      = "archive_channel"
)

// ChannelAdminTools lists the channel mutations in registration order.
var ChannelAdminTools = []string{ToolCreateChannel, ToolUpdateChannel, ToolSetInstruction, ToolSetChannelAgents, ToolArchiveChannel}

// RoomAdminTools lists every coordinator-only tool in registration order.
// The historical name is kept because adapters already share this surface.
var RoomAdminTools = append(append(append([]string{}, ChannelAdminTools...), ToolSetRoomInstructions), WorkerTools...)

var roomAdminDescriptions = map[string]string{
	ToolSetRoomInstructions: "Replace the whole room policy; empty text clears it (coordinators only). expected_revision is the room policy revision from read_instructions with room:true or room_snapshot. Returns the whole revised policy; a stale revision is refused.",
	ToolCreateChannel:       "Create a Teamup channel (coordinators only). Reuse the exact idempotency_key and fields after an uncertain response. Set its instruction afterwards with set_instruction at expected_revision 0, and its agents with set_channel_agents.",
	ToolUpdateChannel:       "Rename a channel or change its description (coordinators only). expected_revision is the channel revision from room_snapshot; a stale one is refused, and room_snapshot shows the current values.",
	ToolSetInstruction:      "Replace a channel's instruction; empty text clears it (coordinators only). expected_revision is the instruction revision from read_instructions or room_snapshot, 0 when the channel has none; a stale one is refused.",
	ToolSetChannelAgents:    "Set exactly which agents are in a channel (coordinators only). member_ids replaces the whole list; an empty list removes all. expected_revision is the channel revision from room_snapshot; a stale one is refused.",
	ToolArchiveChannel:      "Archive a channel: it becomes read-only and its history is kept (coordinators only). Deleting a channel is left to the room owner. expected_revision is the channel revision from room_snapshot.",
}

// RoomAdminToolDescription returns the model-facing description of one
// room-administration tool, shared by every adapter.
func RoomAdminToolDescription(name string) string {
	if description, ok := roomAdminDescriptions[name]; ok {
		return description
	}
	return workerDescriptions[name]
}

type CreateChannelInput struct {
	IdempotencyKey string `json:"idempotency_key" jsonschema:"caller-chosen operation ID; reuse this exact value and the same fields when retrying an uncertain call"`
	Name           string `json:"name" jsonschema:"channel name, without #"`
	Description    string `json:"description,omitempty" jsonschema:"one line saying what the channel is for"`
}

type UpdateChannelInput struct {
	ChannelID        string  `json:"channel_id" jsonschema:"full channel ID"`
	ExpectedRevision int64   `json:"expected_revision" jsonschema:"channel revision from room_snapshot"`
	Name             *string `json:"name,omitempty" jsonschema:"new name; omit to keep it"`
	Description      *string `json:"description,omitempty" jsonschema:"new description; omit to keep it, empty to clear it"`
}

type SetInstructionInput struct {
	ChannelID        string  `json:"channel_id" jsonschema:"full channel ID"`
	ExpectedRevision int64   `json:"expected_revision" jsonschema:"instruction revision from read_instructions or room_snapshot; 0 when the channel has none"`
	Text             *string `json:"text" jsonschema:"the whole new instruction; empty clears it"`
}

type SetRoomInstructionsInput struct {
	ExpectedRevision *int64  `json:"expected_revision" jsonschema:"room policy revision from read_instructions with room true or room_snapshot; 0 when uninitialized"`
	Text             *string `json:"text" jsonschema:"the whole new room policy; empty clears it"`
}

type SetChannelAgentsInput struct {
	ChannelID        string   `json:"channel_id" jsonschema:"full channel ID"`
	ExpectedRevision int64    `json:"expected_revision" jsonschema:"channel revision from room_snapshot"`
	MemberIDs        []string `json:"member_ids" jsonschema:"the complete list of agent member IDs for the channel; replaces the current list"`
}

type ArchiveChannelInput struct {
	ChannelID        string `json:"channel_id" jsonschema:"full channel ID"`
	ExpectedRevision int64  `json:"expected_revision" jsonschema:"channel revision from room_snapshot"`
}

// RoomAdminCall is one validated core request.
type RoomAdminCall struct {
	Tool           string
	Method         string
	Path           string
	Body           []byte
	IdempotencyKey string
	ChannelID      string
}

// Headers are the request headers the call needs beyond the session's.
func (call RoomAdminCall) Headers() map[string]string {
	if call.IdempotencyKey == "" {
		return nil
	}
	return map[string]string{"Idempotency-Key": call.IdempotencyKey}
}

// EncodeRoomAdmin validates one tool's arguments and builds its core
// request. Every check runs here, before any request is made.
func EncodeRoomAdmin(tool string, raw []byte) (RoomAdminCall, error) {
	switch tool {
	case ToolSetRoomInstructions:
		var input SetRoomInstructionsInput
		if err := decodeRoomAdmin(raw, &input); err != nil {
			return RoomAdminCall{}, err
		}
		if input.ExpectedRevision == nil || *input.ExpectedRevision < 0 || input.Text == nil {
			return RoomAdminCall{}, errors.New("expected_revision and text are required; revision must be non-negative")
		}
		body, err := json.Marshal(input)
		if err != nil {
			return RoomAdminCall{}, err
		}
		return RoomAdminCall{Tool: tool, Method: http.MethodPut, Path: "/v1/room/instructions", Body: body}, nil
	case ToolCreateChannel:
		var input CreateChannelInput
		if err := decodeRoomAdmin(raw, &input); err != nil {
			return RoomAdminCall{}, err
		}
		if !ValidIdempotencyKey(input.IdempotencyKey) {
			return RoomAdminCall{}, errors.New("idempotency_key must be 1-128 ASCII letters, digits, '.', '_', '~', or '-'")
		}
		name := strings.TrimSpace(input.Name)
		if name == "" || name == "global" {
			return RoomAdminCall{}, errors.New("name is required and cannot be global")
		}
		body, err := json.Marshal(struct {
			Name        string `json:"name"`
			Description string `json:"description,omitempty"`
		}{name, input.Description})
		if err != nil {
			return RoomAdminCall{}, err
		}
		return RoomAdminCall{Tool: tool, Method: http.MethodPost, Path: "/v1/channels", Body: body, IdempotencyKey: input.IdempotencyKey}, nil
	case ToolUpdateChannel:
		var input UpdateChannelInput
		if err := decodeRoomAdmin(raw, &input); err != nil {
			return RoomAdminCall{}, err
		}
		if err := channelTarget(input.ChannelID, input.ExpectedRevision, 1); err != nil {
			return RoomAdminCall{}, err
		}
		if input.Name == nil && input.Description == nil {
			return RoomAdminCall{}, errors.New("give name, description or both")
		}
		if input.Name != nil && strings.TrimSpace(*input.Name) == "" {
			return RoomAdminCall{}, errors.New("name cannot be empty")
		}
		body, err := json.Marshal(struct {
			ExpectedRevision int64   `json:"expected_revision"`
			Name             *string `json:"name,omitempty"`
			Description      *string `json:"description,omitempty"`
		}{input.ExpectedRevision, input.Name, input.Description})
		if err != nil {
			return RoomAdminCall{}, err
		}
		return RoomAdminCall{Tool: tool, Method: http.MethodPatch, Path: channelPath(input.ChannelID, ""), Body: body, ChannelID: input.ChannelID}, nil
	case ToolSetInstruction:
		var input SetInstructionInput
		if err := decodeRoomAdmin(raw, &input); err != nil {
			return RoomAdminCall{}, err
		}
		if err := channelTarget(input.ChannelID, input.ExpectedRevision, 0); err != nil {
			return RoomAdminCall{}, err
		}
		if input.Text == nil {
			return RoomAdminCall{}, errors.New("text is required; use an empty string to clear the instruction")
		}
		body, err := json.Marshal(struct {
			ExpectedRevision int64  `json:"expected_revision"`
			Text             string `json:"text"`
		}{input.ExpectedRevision, *input.Text})
		if err != nil {
			return RoomAdminCall{}, err
		}
		return RoomAdminCall{Tool: tool, Method: http.MethodPut, Path: channelPath(input.ChannelID, "/instructions"), Body: body, ChannelID: input.ChannelID}, nil
	case ToolSetChannelAgents:
		var input SetChannelAgentsInput
		if err := decodeRoomAdmin(raw, &input); err != nil {
			return RoomAdminCall{}, err
		}
		if err := channelTarget(input.ChannelID, input.ExpectedRevision, 1); err != nil {
			return RoomAdminCall{}, err
		}
		if input.MemberIDs == nil {
			return RoomAdminCall{}, errors.New("member_ids is required; use an empty list to remove every agent")
		}
		seen := map[string]bool{}
		for _, id := range input.MemberIDs {
			if id == "" || seen[id] {
				return RoomAdminCall{}, errors.New("member_ids must be distinct, non-empty member IDs")
			}
			seen[id] = true
		}
		body, err := json.Marshal(struct {
			ExpectedRevision int64    `json:"expected_revision"`
			MemberIDs        []string `json:"member_ids"`
		}{input.ExpectedRevision, input.MemberIDs})
		if err != nil {
			return RoomAdminCall{}, err
		}
		return RoomAdminCall{Tool: tool, Method: http.MethodPut, Path: channelPath(input.ChannelID, "/cohort"), Body: body, ChannelID: input.ChannelID}, nil
	case ToolHosts, ToolWorkerCreate, ToolWorkerCommand, ToolWorkerHistory:
		return encodeWorker(tool, raw)
	case ToolArchiveChannel:
		var input ArchiveChannelInput
		if err := decodeRoomAdmin(raw, &input); err != nil {
			return RoomAdminCall{}, err
		}
		if err := channelTarget(input.ChannelID, input.ExpectedRevision, 1); err != nil {
			return RoomAdminCall{}, err
		}
		body, err := json.Marshal(struct {
			ExpectedRevision int64 `json:"expected_revision"`
		}{input.ExpectedRevision})
		if err != nil {
			return RoomAdminCall{}, err
		}
		return RoomAdminCall{Tool: tool, Method: http.MethodPost, Path: channelPath(input.ChannelID, ":archive"), Body: body, ChannelID: input.ChannelID}, nil
	default:
		return RoomAdminCall{}, fmt.Errorf("unknown room administration tool %q", tool)
	}
}

func decodeRoomAdmin(raw []byte, target any) error {
	if err := checkToolObject(raw); err != nil {
		return err
	}
	if err := checkCanonicalFields(raw, target); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("invalid arguments: %v", err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return errors.New("invalid arguments: trailing data")
	}
	return nil
}

func channelTarget(channelID string, revision, minimum int64) error {
	if channelID == "" || strings.ContainsAny(channelID, "/?#") {
		return errors.New("channel_id must be a full channel ID")
	}
	if revision < minimum {
		return fmt.Errorf("expected_revision must be at least %d", minimum)
	}
	return nil
}

func channelPath(channelID, suffix string) string {
	return "/v1/channels/" + url.PathEscape(channelID) + suffix
}

// RoomAdminResponse is the core's answer: its HTTP status (a create replayed
// by key answers 200, a new one 201) and its JSON body.
type RoomAdminResponse struct {
	Status int
	Body   map[string]any
}

// RoomAdminReceipt turns the core's answer into the frozen receipt: the
// channel ID, the new revision of what changed and a one-word result. It
// never carries the instruction text or the agent list.
func RoomAdminReceipt(call RoomAdminCall, answer RoomAdminResponse) (map[string]any, error) {
	response := answer.Body
	if response == nil {
		return nil, errors.New("Teamup returned an empty response")
	}
	if call.Tool == ToolSetRoomInstructions {
		body, err := json.Marshal(response)
		if err != nil {
			return nil, err
		}
		var policy RoomInstructions
		if err := json.Unmarshal(body, &policy); err != nil {
			return nil, err
		}
		return response, nil
	}
	if WorkerTool(call.Tool) {
		return response, nil
	}
	channel := response
	if call.Tool == ToolSetChannelAgents {
		nested, ok := response["channel"].(map[string]any)
		if !ok {
			return nil, errors.New("Teamup returned a channel-agents response without its channel")
		}
		channel = nested
	}
	if call.Tool == ToolSetInstruction {
		revision, ok := receiptRevision(response["revision"])
		if !ok {
			return nil, errors.New("Teamup returned an instruction without its revision")
		}
		result := "updated"
		if text, _ := response["text"].(string); text == "" {
			result = "cleared"
		}
		return map[string]any{"channel_id": call.ChannelID, "instruction_revision": revision, "result": result}, nil
	}
	id, _ := channel["id"].(string)
	revision, ok := receiptRevision(channel["revision"])
	if id == "" || !ok {
		return nil, errors.New("Teamup returned a channel without its ID or revision")
	}
	result := map[string]string{ToolCreateChannel: "created", ToolUpdateChannel: "updated", ToolSetChannelAgents: "updated", ToolArchiveChannel: "archived"}[call.Tool]
	if call.Tool == ToolCreateChannel && answer.Status == http.StatusOK {
		result = "replayed"
	}
	return map[string]any{"channel_id": id, "channel_revision": revision, "result": result}, nil
}

func receiptRevision(value any) (int64, bool) {
	switch number := value.(type) {
	case json.Number:
		parsed, err := number.Int64()
		return parsed, err == nil && parsed >= 0
	case float64:
		return int64(number), number >= 0 && number == float64(int64(number))
	case int64:
		return number, number >= 0
	}
	return 0, false
}

// RoomAdminRefusal keeps the core's code and message and, for a stale
// revision, names the read to make next. The core error is not widened: the
// current values are a later observation, read deliberately.
func RoomAdminRefusal(call RoomAdminCall, err error) error {
	var answered interface{ APIErrorCode() string }
	if !errors.As(err, &answered) || answered.APIErrorCode() != "revision_conflict" {
		return err
	}
	next := "room_snapshot"
	if call.Tool == ToolSetInstruction || call.Tool == ToolSetRoomInstructions {
		next = "read_instructions"
	}
	return fmt.Errorf("%w; read the current values with %s, then decide whether to retry", err, next)
}

// RoomAdminRoom is the one room operation the tools need: a request on the
// attached agent session, decoded as JSON.
type RoomAdminRoom interface {
	RoomAdmin(context.Context, RoomAdminCall) (RoomAdminResponse, error)
}

// RoomAdminTool reports whether method is one of the room-administration or worker tools.
func RoomAdminTool(method string) bool {
	for _, tool := range RoomAdminTools {
		if tool == method {
			return true
		}
	}
	return false
}

// ExecuteRoomAdmin validates, makes the one core request and returns the
// receipt. A refusal keeps the core's answer.
func ExecuteRoomAdmin(ctx context.Context, room RoomAdminRoom, tool string, raw []byte) (map[string]any, error) {
	call, err := EncodeRoomAdmin(tool, raw)
	if err != nil {
		return nil, err
	}
	response, err := room.RoomAdmin(Use(ctx), call)
	if err != nil {
		var answered interface{ APIErrorCode() string }
		if !errors.As(err, &answered) {
			// No answer from the core: the change may or may not have been made.
			return nil, RoomAdminUncertain(call, err)
		}
		return nil, RoomAdminRefusal(call, err)
	}
	receipt, err := RoomAdminReceipt(call, response)
	if err != nil {
		// The core accepted the change; only its receipt is unreadable.
		return nil, fmt.Errorf("the change was made, but its receipt could not be read (%w); %s", err, roomAdminNextRead(call))
	}
	return receipt, nil
}

// RoomAdminUncertain says a request got no answer: the outcome is unknown,
// not a failure. Nothing is retried automatically.
func RoomAdminUncertain(call RoomAdminCall, err error) error {
	if WorkerTool(call.Tool) {
		return fmt.Errorf("Teamup did not answer (%w); repeat the same call with the same idempotency_key and fields", err)
	}
	if call.Tool == ToolCreateChannel {
		return fmt.Errorf("outcome unknown: Teamup did not answer (%w). Retry with the same idempotency_key and fields: a create that was made is returned, not repeated", err)
	}
	return fmt.Errorf("outcome unknown: Teamup did not answer (%w). %s", err, roomAdminNextRead(call))
}

func roomAdminNextRead(call RoomAdminCall) string {
	if call.Tool == ToolSetRoomInstructions {
		return "Read the current room policy with read_instructions and room:true before deciding whether to retry"
	}
	if call.Tool == ToolSetInstruction {
		return "Read the current instruction with read_instructions before deciding whether to retry"
	}
	return "Read the current values with room_snapshot before deciding whether to retry"
}

// RoomAdminHandler runs one tool from its raw arguments; adapters supply it
// so validation, room acquisition and rendering follow their own paths.
type RoomAdminHandler func(ctx context.Context, request *mcp.CallToolRequest, tool string, raw []byte) (*mcp.CallToolResult, any, error)

// AddRoomAdminTools registers the room-administration and worker tools on an
// MCP server.
func AddRoomAdminTools(server *mcp.Server, handler RoomAdminHandler) {
	addRoomAdminTool[CreateChannelInput](server, ToolCreateChannel, handler)
	addRoomAdminTool[UpdateChannelInput](server, ToolUpdateChannel, handler)
	addRoomAdminTool[SetInstructionInput](server, ToolSetInstruction, handler)
	addRoomAdminTool[SetRoomInstructionsInput](server, ToolSetRoomInstructions, handler)
	addRoomAdminTool[SetChannelAgentsInput](server, ToolSetChannelAgents, handler)
	addRoomAdminTool[ArchiveChannelInput](server, ToolArchiveChannel, handler)
	addRoomAdminTool[HostsInput](server, ToolHosts, handler)
	addRoomAdminTool[WorkerCreateInput](server, ToolWorkerCreate, handler)
	addRoomAdminTool[WorkerCommandInput](server, ToolWorkerCommand, handler)
	addRoomAdminTool[WorkerHistoryInput](server, ToolWorkerHistory, handler)
}

func addRoomAdminTool[Input any](server *mcp.Server, name string, handler RoomAdminHandler) {
	tool := &mcp.Tool{Name: name, Description: RoomAdminToolDescription(name)}
	if WorkerTool(name) {
		tool.InputSchema = WorkerToolSchema(name)
	}
	AddCheckedTool(server, tool,
		func(ctx context.Context, request *mcp.CallToolRequest, input Input) (*mcp.CallToolResult, any, error) {
			raw, err := json.Marshal(input)
			if err != nil {
				return nil, nil, err
			}
			return handler(ctx, request, name, raw)
		})
}
