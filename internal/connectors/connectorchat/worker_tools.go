package connectorchat

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/4piu/agent-teamup/internal/settings"
)

// Tools for a coordinator to read a managed worker's conversation and to send
// it a direct message. Each is a service command on the session manager,
// submitted on the attached agent session, so the core's own caller check
// (the resolved role and the session's authorization) decides who may; the
// tool adds no authority of its own.

const (
	ToolWorkerConversation = "worker_conversation"
	ToolWorkerMessage      = "worker_message"
	ToolWorkerAdd          = "worker_add"
	ToolWorkerRemove       = "worker_remove"
	ToolWorkerClear        = "worker_clear"
	ToolWorkerCompact      = "worker_compact"

	workerServicePlugin = "teamup.session-manager"
)

// WorkerTools lists the managed-worker tools in registration order.
var WorkerTools = []string{ToolWorkerConversation, ToolWorkerMessage, ToolWorkerAdd, ToolWorkerRemove, ToolWorkerClear, ToolWorkerCompact}

var workerDescriptions = map[string]string{
	ToolWorkerAdd:          "Add a managed worker (coordinators only). Takes the worker.spawn inputs, or worker.enroll inputs when native_conversation_id is supplied. Reuse the exact idempotency_key and inputs after a lost response.",
	ToolWorkerRemove:       "Remove a managed worker (coordinators only). Takes worker.remove inputs including conversation keep, archive or delete and its confirmation. Reuse the exact idempotency_key and inputs after a lost response.",
	ToolWorkerClear:        "Clear an idle worker's conversation (coordinators only), preserving its member, name, settings and history. A running worker starts again with a new conversation and normal onboarding. Takes binding_id, expected_revision and idempotency_key; reuse that key after a lost response.",
	ToolWorkerCompact:      "Compact an idle worker's conversation once using its app's native compaction (coordinators only). Apps without native compaction refuse; use Clear instead. Takes binding_id, expected_revision and idempotency_key; reuse that key after a lost response.",
	ToolWorkerConversation: "For coordinators: read a managed worker's conversation or processes. view \"conversation\" (the default) reads native history joined to Teamup's turn log; \"turns\" reads the turn log alone; \"item\" reads one item; \"processes\" reads a separate bounded process snapshot. Conversation pages hold at most 50 turns; process pages at most 200 rows. Continue either with next_cursor. Non-coordinators are refused.",
	ToolWorkerMessage:      "For coordinators: send a managed worker a direct message (not a room message). It waits behind a running turn and never interrupts one. action \"send\" (the default) takes binding_id, text and idempotency_key; \"cancel\" takes a pending turn_id; \"resend\" takes an uncertain turn_id plus a new idempotency_key; \"discard\" takes an uncertain turn_id. Non-coordinators are refused.",
}

// WorkerCommandWait is how long a worker tool waits for its command to finish
// before it reports the command as still running. The command is not stopped;
// repeating the call with the same idempotency_key finds it again.
var WorkerCommandWait = 30 * time.Second

// workerPollInterval is the pause before the first read of a command's state;
// it doubles up to workerPollCeiling.
var (
	workerPollInterval = 100 * time.Millisecond
	workerPollCeiling  = time.Second
)

// WorkerToolDescription returns the model-facing description of a worker tool.
func WorkerToolDescription(name string) string { return workerDescriptions[name] }

// WorkerConversationInput reads a managed worker's conversation.
type WorkerConversationInput struct {
	BindingID string `json:"binding_id" jsonschema:"the worker's binding ID"`
	View      string `json:"view,omitempty" jsonschema:"conversation (default), turns, item, or processes"`
	Limit     int    `json:"limit,omitempty" jsonschema:"records per page; 1 to 50 for turns, 1 to 200 for processes"`
	Cursor    string `json:"cursor,omitempty" jsonschema:"next_cursor from a conversation, turns, or processes page"`
	TurnKey   string `json:"turn_key,omitempty" jsonschema:"the turn's key from a page; item only"`
	ItemID    string `json:"item_id,omitempty" jsonschema:"the item's ID from a page; item only"`
}

// WorkerMessageInput sends or settles a direct message to a managed worker.
type WorkerMessageInput struct {
	Action         string `json:"action,omitempty" jsonschema:"send (default), cancel, resend or discard"`
	BindingID      string `json:"binding_id,omitempty" jsonschema:"the worker's binding ID; send only"`
	Text           string `json:"text,omitempty" jsonschema:"the message text; send only"`
	TurnID         string `json:"turn_id,omitempty" jsonschema:"the message's turn ID (trn_...); cancel, resend and discard"`
	IdempotencyKey string `json:"idempotency_key,omitempty" jsonschema:"caller-chosen operation ID; reuse this exact value and text when retrying an uncertain call; send and resend"`
}

// WorkerCall is one worker tool's service command.
type WorkerCall struct {
	Operation string
	Arguments []byte
	// Key is the command's idempotency key. A read gets a fresh one: it
	// changes nothing, so a repeat is a new read.
	Key string
	// Changes is true for the calls that send or settle a message.
	Changes bool
}

var turnIDShape = regexp.MustCompile(`^trn_[0-9a-hjkmnp-tv-z]{26}$`)

// WorkerTool reports whether name is a worker tool.
func WorkerTool(name string) bool {
	for _, tool := range WorkerTools {
		if name == tool {
			return true
		}
	}
	return false
}

func encodeWorker(tool string, raw []byte) (RoomAdminCall, error) {
	var call WorkerCall
	var err error
	switch tool {
	case ToolWorkerAdd, ToolWorkerRemove, ToolWorkerClear, ToolWorkerCompact:
		call, err = encodeWorkerControl(tool, raw)
	case ToolWorkerConversation:
		var input WorkerConversationInput
		if err = decodeRoomAdmin(raw, &input); err == nil {
			call, err = encodeWorkerConversation(input)
		}
	case ToolWorkerMessage:
		var input WorkerMessageInput
		if err = decodeRoomAdmin(raw, &input); err == nil {
			call, err = encodeWorkerMessage(input)
		}
	default:
		err = fmt.Errorf("unknown worker tool %q", tool)
	}
	if err != nil {
		return RoomAdminCall{}, err
	}
	return RoomAdminCall{Tool: tool, Worker: &call}, nil
}

func workerBinding(id string) error {
	if id == "" || len(id) > 128 || strings.ContainsAny(id, "/?# \t\r\n") {
		return errors.New("binding_id must be a worker's binding ID")
	}
	return nil
}

func encodeWorkerConversation(input WorkerConversationInput) (WorkerCall, error) {
	if err := workerBinding(input.BindingID); err != nil {
		return WorkerCall{}, err
	}
	view := input.View
	if view == "" {
		view = "conversation"
	}
	arguments := map[string]any{"binding_id": input.BindingID}
	var operation string
	switch view {
	case "conversation", "turns", "processes":
		operation = "worker.conversation"
		if view == "turns" {
			operation = "worker.turns"
		} else if view == "processes" {
			operation = "worker.processes"
		}
		if input.TurnKey != "" || input.ItemID != "" {
			return WorkerCall{}, errors.New("turn_key and item_id are for view item")
		}
		maximum := 50
		if view == "processes" {
			maximum = 200
		}
		if input.Limit < 0 || input.Limit > maximum {
			return WorkerCall{}, fmt.Errorf("limit must be 1 to %d", maximum)
		}
		if input.Limit > 0 {
			arguments["limit"] = input.Limit
		}
		if input.Cursor != "" {
			if len(input.Cursor) > 2048 {
				return WorkerCall{}, errors.New("cursor is too long")
			}
			arguments["cursor"] = input.Cursor
		}
	case "item":
		operation = "worker.conversation-item"
		if input.Limit != 0 || input.Cursor != "" {
			return WorkerCall{}, errors.New("limit and cursor are for pages, not view item")
		}
		if input.TurnKey == "" || len(input.TurnKey) > 512 || input.ItemID == "" || len(input.ItemID) > 512 {
			return WorkerCall{}, errors.New("view item needs a turn_key and an item_id of at most 512 bytes each")
		}
		arguments["turn_key"], arguments["item_id"] = input.TurnKey, input.ItemID
	default:
		return WorkerCall{}, errors.New("view must be conversation, turns, item or processes")
	}
	body, err := json.Marshal(arguments)
	if err != nil {
		return WorkerCall{}, err
	}
	key, err := freshWorkerKey()
	return WorkerCall{Operation: operation, Arguments: body, Key: key}, err
}

// Decision: worker reads use the actual adapter encoder and halve only the
// manager page limit; an indivisible entry/item becomes a compact too_large
// projection. Serves: bounded model results with a manager-issued continuation.
// Evidence: a legal 50-turn page or 192 KiB item can exceed the project budget.
// Alternative: the mutation receipt renderer returns the over-budget body
// whole. Cost: repeated side-effect-free reads and one explicit omitted record.
func ExecuteWorkerConversationTool(ctx context.Context, room RoomAdminRoom, raw []byte, presentation MailboxPresentation) (RenderedMailbox, error) {
	if room == nil {
		return RenderedMailbox{}, errors.New("valid Teamup room is required")
	}
	if presentation.MaxBytes <= 0 || presentation.EncodedSize == nil {
		return RenderedMailbox{}, errors.New("worker conversation requires a positive byte budget and an output encoder")
	}
	var input WorkerConversationInput
	if err := decodeRoomAdmin(raw, &input); err != nil {
		return RenderedMailbox{}, err
	}
	if _, err := encodeWorkerConversation(input); err != nil {
		return RenderedMailbox{}, err
	}
	view := input.View
	if view == "" {
		view = "conversation"
	}
	limit := input.Limit
	if view != "item" && limit == 0 {
		limit = 20
		if view == "processes" {
			limit = 50
		}
	}
	for {
		attempt := input
		if view != "item" {
			attempt.Limit = limit
		}
		arguments, err := json.Marshal(attempt)
		if err != nil {
			return RenderedMailbox{}, err
		}
		value, err := ExecuteRoomAdmin(ctx, room, ToolWorkerConversation, arguments)
		if err != nil {
			return RenderedMailbox{}, err
		}
		currentPresentation, err := presentation.resolved()
		if err != nil {
			return RenderedMailbox{}, err
		}
		rendered, err := renderWorkerConversationValue(value, currentPresentation)
		if err != nil {
			return RenderedMailbox{}, err
		}
		if rendered.EncodedBytes <= currentPresentation.MaxBytes {
			return rendered, nil
		}
		if view != "item" && limit > 1 {
			limit /= 2
			if limit < 1 {
				limit = 1
			}
			continue
		}
		compact := compactWorkerTooLarge(value, view, rendered.EncodedBytes, currentPresentation.MaxBytes)
		rendered, err = renderWorkerConversationValue(compact, currentPresentation)
		if err != nil {
			return RenderedMailbox{}, err
		}
		if rendered.EncodedBytes > currentPresentation.MaxBytes {
			return RenderedMailbox{}, errors.New("max_tool_result_bytes is too small to report an oversized worker conversation result")
		}
		rendered.Oversized = true
		return rendered, nil
	}
}

func renderWorkerConversationValue(value any, presentation MailboxPresentation) (RenderedMailbox, error) {
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return RenderedMailbox{}, err
	}
	result := RenderedMailbox{Text: strings.TrimSuffix(encoded.String(), "\n")}
	size, err := presentation.EncodedSize(result.Text)
	if err != nil {
		return RenderedMailbox{}, err
	}
	if size < 0 {
		return RenderedMailbox{}, errors.New("model output encoder returned a negative size")
	}
	result.EncodedBytes = size
	return result, nil
}

func compactWorkerTooLarge(value map[string]any, view string, encodedBytes, budget int) map[string]any {
	tooLarge := map[string]any{"bytes": encodedBytes, "budget": budget}
	if view == "item" {
		return map[string]any{
			"binding_id": value["binding_id"], "turn_key": value["turn_key"],
			"item": nil, "too_large": tooLarge, "unavailable": nil,
		}
	}
	result := map[string]any{
		"binding_id": value["binding_id"], "next_cursor": value["next_cursor"],
		"too_large": tooLarge,
	}
	if view == "turns" {
		result["turns"] = []any{}
		if rows, ok := value["turns"].([]any); ok && len(rows) > 0 {
			if row, ok := rows[0].(map[string]any); ok {
				result["omitted_turn"] = map[string]any{"turn_id": row["turn_id"], "state": row["state"]}
			}
		}
		return result
	}
	if view == "processes" {
		result["rows"] = []any{}
		result["scan_id"], result["scanned_at"], result["os"] = value["scan_id"], value["scanned_at"], value["os"]
		return result
	}
	result["entries"] = []any{}
	if rows, ok := value["entries"].([]any); ok && len(rows) > 0 {
		if row, ok := rows[0].(map[string]any); ok {
			omitted := map[string]any{"source": row["source"], "trigger": row["trigger"], "at": row["at"]}
			if native, ok := row["native"].(map[string]any); ok {
				omitted["turn_key"] = native["key"]
				if items, ok := native["items"].([]any); ok {
					ids := make([]any, 0, min(len(items), 16))
					for _, candidate := range items {
						item, _ := candidate.(map[string]any)
						if id, _ := item["id"].(string); id != "" && len(ids) < 16 {
							ids = append(ids, id)
						}
					}
					omitted["item_ids"] = ids
					if len(items) > len(ids) {
						omitted["more_item_ids"] = len(items) - len(ids)
					}
				}
			}
			result["omitted_entry"] = omitted
		}
	}
	return result
}

func freshWorkerKey() (string, error) {
	var entropy [16]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return "", errors.New("generate request key")
	}
	return "wc-" + hex.EncodeToString(entropy[:]), nil
}

func encodeWorkerMessage(input WorkerMessageInput) (WorkerCall, error) {
	action := input.Action
	if action == "" {
		action = "send"
	}
	invalidKey := errors.New("idempotency_key must be 1-128 ASCII letters, digits, '.', '_', '~', or '-'")
	switch action {
	case "send":
		if input.TurnID != "" {
			return WorkerCall{}, errors.New("turn_id is for cancel, resend and discard")
		}
		if err := workerBinding(input.BindingID); err != nil {
			return WorkerCall{}, err
		}
		if input.Text == "" || !utf8.ValidString(input.Text) || strings.ContainsRune(input.Text, 0) {
			return WorkerCall{}, errors.New("text is required and must be valid text without NUL")
		}
		// The project's max_message_bytes is applied by the session manager;
		// this only keeps a request inside what the transport can carry.
		if len(input.Text) > settings.MaxMessageBytesCeiling {
			return WorkerCall{}, fmt.Errorf("text is longer than the largest max_message_bytes, %d bytes", settings.MaxMessageBytesCeiling)
		}
		if !ValidIdempotencyKey(input.IdempotencyKey) {
			return WorkerCall{}, invalidKey
		}
		body, err := json.Marshal(struct {
			BindingID      string `json:"binding_id"`
			Text           string `json:"text"`
			IdempotencyKey string `json:"idempotency_key"`
		}{input.BindingID, input.Text, input.IdempotencyKey})
		return WorkerCall{Operation: "worker.message", Arguments: body, Key: input.IdempotencyKey, Changes: true}, err
	case "cancel", "discard", "resend":
		if input.BindingID != "" || input.Text != "" {
			return WorkerCall{}, errors.New("binding_id and text are for send")
		}
		if !turnIDShape.MatchString(input.TurnID) {
			return WorkerCall{}, errors.New("turn_id must be a message's turn ID (trn_...)")
		}
		if action == "resend" {
			if !ValidIdempotencyKey(input.IdempotencyKey) {
				return WorkerCall{}, invalidKey
			}
			body, err := json.Marshal(struct {
				TurnID         string `json:"turn_id"`
				IdempotencyKey string `json:"idempotency_key"`
			}{input.TurnID, input.IdempotencyKey})
			return WorkerCall{Operation: "worker.message-resend", Arguments: body, Key: input.IdempotencyKey, Changes: true}, err
		}
		if input.IdempotencyKey != "" {
			return WorkerCall{}, errors.New("idempotency_key is for send and resend")
		}
		body, err := json.Marshal(struct {
			TurnID string `json:"turn_id"`
		}{input.TurnID})
		if err != nil {
			return WorkerCall{}, err
		}
		// A failed state-dependent attempt must not pin every later invocation
		// to the first service command. The manager makes repeated cancel and
		// discard attempts harmless once their target state permits them.
		key, err := freshWorkerKey()
		return WorkerCall{Operation: "worker.message-" + action, Arguments: body, Key: key, Changes: true}, err
	}
	return WorkerCall{}, errors.New("action must be send, cancel, resend or discard")
}

// executeWorker runs a worker tool: it finds the session manager's service,
// submits the command, and follows it to its end. A refusal keeps the core's
// answer; a command that ends without a result is reported with its code.
func executeWorker(ctx context.Context, room RoomAdminRoom, call RoomAdminCall) (map[string]any, error) {
	worker := call.Worker
	serviceID, version, err := findWorkerService(ctx, room, call.Tool, worker.Operation)
	if err != nil {
		return nil, err
	}
	submitted, err := json.Marshal(struct {
		OperationID      string          `json:"operation_id"`
		OperationVersion int             `json:"operation_version"`
		Arguments        json.RawMessage `json:"arguments"`
	}{worker.Operation, version, worker.Arguments})
	if err != nil {
		return nil, err
	}
	answer, err := room.RoomAdmin(Use(ctx), RoomAdminCall{
		Tool: call.Tool, Method: http.MethodPost, Path: "/v1/services/" + url.PathEscape(serviceID) + "/commands",
		Body: submitted, IdempotencyKey: worker.Key,
	})
	if err != nil {
		return nil, workerUnanswered(worker, err, "")
	}
	command, _ := answer.Body["command"].(map[string]any)
	commandID, _ := command["command_id"].(string)
	if commandID == "" {
		return nil, errors.New("Teamup accepted the command without naming it")
	}
	return followWorkerCommand(ctx, room, call, commandID, command)
}

// workerUnanswered reports a failed exchange. A refusal the core answered
// keeps its code; anything else leaves a change's outcome unknown.
func workerUnanswered(worker *WorkerCall, err error, commandID string) error {
	var answered interface{ APIErrorCode() string }
	if errors.As(err, &answered) || !worker.Changes {
		return err
	}
	where := ""
	if commandID != "" {
		where = " (command " + commandID + ")"
	}
	return fmt.Errorf("outcome unknown: Teamup did not answer%s (%w). %s", where, err, workerUnknownGuidance(worker))
}

func findWorkerService(ctx context.Context, room RoomAdminRoom, tool, operation string) (string, int, error) {
	answer, err := room.RoomAdmin(Use(ctx), RoomAdminCall{Tool: tool, Method: http.MethodGet, Path: "/v1/services"})
	if err != nil {
		return "", 0, fmt.Errorf("could not look up the session manager: %w", err)
	}
	services, _ := answer.Body["services"].([]any)
	present := false
	for _, entry := range services {
		service, _ := entry.(map[string]any)
		if service["plugin_id"] != workerServicePlugin {
			continue
		}
		operations, _ := service["operations"].([]any)
		for _, candidate := range operations {
			published, _ := candidate.(map[string]any)
			if published["id"] != operation {
				continue
			}
			present = true
			serviceID, _ := service["service_id"].(string)
			version, ok := receiptRevision(published["version"])
			if service["availability"] == "ready" && serviceID != "" && ok && version >= 1 {
				return serviceID, int(version), nil
			}
		}
	}
	if present {
		return "", 0, errors.New("the session manager is not ready; try again shortly")
	}
	return "", 0, errors.New("no session manager publishes this operation; managed workers are not available")
}

func workerTerminal(state string) bool {
	switch state {
	case "succeeded", "failed", "outcome_unknown", "cancelled", "forced":
		return true
	}
	return false
}

func followWorkerCommand(ctx context.Context, room RoomAdminRoom, call RoomAdminCall, commandID string, command map[string]any) (map[string]any, error) {
	deadline := time.Now().Add(WorkerCommandWait)
	pause := workerPollInterval
	for {
		state, _ := command["state"].(string)
		if workerTerminal(state) {
			return workerOutcome(call.Worker, commandID, state, command)
		}
		if !time.Now().Before(deadline) {
			return map[string]any{
				"command_id": commandID, "state": "running",
				"next": "the command has not finished yet;" + workerRepeatNote(call.Worker),
			}, nil
		}
		timer := time.NewTimer(pause)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, workerUnanswered(call.Worker, ctx.Err(), commandID)
		case <-timer.C:
		}
		if pause *= 2; pause > workerPollCeiling {
			pause = workerPollCeiling
		}
		answer, err := room.RoomAdmin(Use(ctx), RoomAdminCall{Tool: call.Tool, Method: http.MethodGet, Path: "/v1/service-commands/" + url.PathEscape(commandID)})
		if err != nil {
			return nil, workerUnanswered(call.Worker, err, commandID)
		}
		next, _ := answer.Body["command"].(map[string]any)
		if next == nil {
			return nil, errors.New("Teamup returned a command without its record")
		}
		command = next
	}
}

func workerRepeatNote(worker *WorkerCall) string {
	return " " + workerRepeatInstruction(worker)
}

func workerRepeatInstruction(worker *WorkerCall) string {
	switch worker.Operation {
	case "worker.message", "worker.message-resend":
		return "repeat the call with the same idempotency_key and fields to see its outcome"
	case "worker.message-cancel", "worker.message-discard":
		return "make a fresh call with the same action and turn_id; manager state rules make duplicate attempts harmless"
	default:
		return "repeat the same call to see its outcome"
	}
}

func workerUnknownGuidance(worker *WorkerCall) string {
	switch worker.Operation {
	case "worker.message-cancel", "worker.message-discard":
		return workerRepeatInstruction(worker) + ". The fresh call submits a new command"
	default:
		return workerRepeatInstruction(worker) + ": it finds the command again rather than making a second one"
	}
}

func workerOutcome(worker *WorkerCall, commandID, state string, command map[string]any) (map[string]any, error) {
	code, _ := command["terminal_code"].(string)
	summary, _ := command["terminal_summary"].(string)
	switch state {
	case "succeeded":
		result, ok := command["result"].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("command %s succeeded without a readable result", commandID)
		}
		return result, nil
	case "failed":
		return nil, workerFailure(code, summary)
	case "outcome_unknown":
		if worker.Changes {
			return nil, fmt.Errorf("outcome unknown (command %s): the manager could not tell whether it took effect. Read the worker with worker_conversation before deciding whether to repeat it", commandID)
		}
		return nil, workerFailure(code, summary)
	default:
		return nil, fmt.Errorf("the command ended %s%s", state, workerFailureTail(code, summary))
	}
}

func workerFailure(code, summary string) error {
	if code == "" {
		code = "failed"
	}
	if summary == "" {
		return errors.New(code)
	}
	return fmt.Errorf("%s: %s", code, summary)
}

func workerFailureTail(code, summary string) string {
	if code == "" && summary == "" {
		return ""
	}
	return " (" + workerFailure(code, summary).Error() + ")"
}
