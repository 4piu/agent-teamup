package connectorchat

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/4piu/agent-teamup/protocol"
)

const (
	ToolHosts         = "hosts"
	ToolWorkerCreate  = "worker_create"
	ToolWorkerCommand = "worker_command"
	ToolWorkerHistory = "worker_history"
)

var WorkerTools = []string{ToolHosts, ToolWorkerCreate, ToolWorkerCommand, ToolWorkerHistory}
var workerDescriptions = map[string]string{
	ToolHosts:         "Connected machines that can run workers, with what each app on them offers.",
	ToolWorkerCreate:  "Create a worker, or add an existing conversation as one (coordinators only). Returns the admitted command at once, without waiting for the host. Reuse the exact idempotency_key and fields after an uncertain response.",
	ToolWorkerCommand: "Pause, resume, start, stop, clear, compact, change the model, stop the task, or remove a worker (coordinators only). Returns the admitted command at once; worker_history shows later outcomes. Reuse the exact idempotency_key and fields after an uncertain response.",
	ToolWorkerHistory: "A worker's commands, newest first (coordinators only).",
}

func WorkerToolDescription(name string) string { return workerDescriptions[name] }
func WorkerTool(name string) bool {
	for _, tool := range WorkerTools {
		if name == tool {
			return true
		}
	}
	return false
}

type HostsInput struct{}
type WorkerCreateInput struct {
	Kind           string         `json:"kind"`
	Args           map[string]any `json:"args"`
	IdempotencyKey string         `json:"idempotency_key"`
}
type WorkerCommandInput struct {
	MemberID       string         `json:"member_id"`
	Kind           string         `json:"kind"`
	Args           map[string]any `json:"args"`
	IdempotencyKey string         `json:"idempotency_key"`
}
type WorkerHistoryInput struct {
	MemberID string `json:"member_id"`
	Limit    int    `json:"limit,omitempty"`
	Before   string `json:"before,omitempty"`
}

// WorkerToolSchema uses the committed interface for the P6 inputs. The full
// cross-app tool generator is P4f; no app maintains its own worker schema.
func WorkerToolSchema(tool string) map[string]any {
	var document map[string]any
	if err := json.Unmarshal(protocol.OpenAPIV1, &document); err != nil {
		panic(err)
	}
	schemas := document["components"].(map[string]any)["schemas"].(map[string]any)
	var expand func(any) any
	expand = func(value any) any {
		switch v := value.(type) {
		case map[string]any:
			if ref, ok := v["$ref"].(string); ok {
				return expand(schemas[strings.TrimPrefix(ref, "#/components/schemas/")])
			}
			out := map[string]any{}
			for k, item := range v {
				out[k] = expand(item)
			}
			return out
		case []any:
			out := make([]any, len(v))
			for i, item := range v {
				out[i] = expand(item)
			}
			return out
		default:
			return v
		}
	}
	schema := map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{}, "required": []any{}}
	switch tool {
	case ToolWorkerCreate:
		schema = expand(schemas["CreateWorkerRequest"]).(map[string]any)
	case ToolWorkerCommand:
		schema = expand(schemas["WorkerCommandRequest"]).(map[string]any)
		schema["properties"].(map[string]any)["member_id"] = expand(schemas["MemberID"])
		schema["required"] = append(schema["required"].([]any), "member_id")
	case ToolWorkerHistory:
		schema["properties"] = map[string]any{"member_id": expand(schemas["MemberID"]), "limit": map[string]any{"type": "integer", "minimum": 1, "maximum": 100}, "before": expand(schemas["CommandID"])}
		schema["required"] = []any{"member_id"}
	}
	return schema
}

func encodeWorker(tool string, raw []byte) (RoomAdminCall, error) {
	call := RoomAdminCall{Tool: tool}
	switch tool {
	case ToolHosts:
		var input HostsInput
		if err := decodeRoomAdmin(raw, &input); err != nil {
			return call, err
		}
		call.Method = http.MethodGet
		call.Path = "/v1/hosts"
	case ToolWorkerCreate:
		var input WorkerCreateInput
		if err := decodeRoomAdmin(raw, &input); err != nil {
			return call, err
		}
		if input.Kind != "create" && input.Kind != "add_existing" {
			return call, errors.New("kind must be create or add_existing")
		}
		if input.Args == nil {
			return call, errors.New("args is required")
		}
		if err := ValidateJoinKey(input.IdempotencyKey); err != nil {
			return call, err
		}
		call.Method = http.MethodPost
		call.Path = "/v1/workers"
		body, err := json.Marshal(input)
		call.Body = body
		return call, err
	case ToolWorkerCommand:
		var input WorkerCommandInput
		if err := decodeRoomAdmin(raw, &input); err != nil {
			return call, err
		}
		if !safeWorkerMember(input.MemberID) {
			return call, errors.New("member_id is required")
		}
		switch input.Kind {
		case "pause", "resume", "start", "stop", "clear", "compact", "change_model", "stop_task", "remove":
		default:
			return call, errors.New("unsupported worker command kind")
		}
		if input.Args == nil {
			return call, errors.New("args is required")
		}
		if err := ValidateJoinKey(input.IdempotencyKey); err != nil {
			return call, err
		}
		call.Method = http.MethodPost
		call.Path = "/v1/workers/" + url.PathEscape(input.MemberID) + "/commands"
		body, err := json.Marshal(WorkerCreateInput{Kind: input.Kind, Args: input.Args, IdempotencyKey: input.IdempotencyKey})
		call.Body = body
		return call, err
	case ToolWorkerHistory:
		var input WorkerHistoryInput
		if err := decodeRoomAdmin(raw, &input); err != nil {
			return call, err
		}
		if err := checkExplicitLimit(raw); err != nil {
			return call, err
		}
		if !safeWorkerMember(input.MemberID) {
			return call, errors.New("member_id is required")
		}
		if input.Limit < 0 || input.Limit > 100 {
			return call, errors.New("limit must be 1-100")
		}
		query := url.Values{}
		if input.Limit > 0 {
			query.Set("limit", strconv.Itoa(input.Limit))
		}
		if input.Before != "" {
			query.Set("before", input.Before)
		}
		call.Method = http.MethodGet
		call.Path = "/v1/workers/" + url.PathEscape(input.MemberID) + "/commands"
		if len(query) > 0 {
			call.Path += "?" + query.Encode()
		}
	default:
		return call, fmt.Errorf("unknown worker tool %q", tool)
	}
	return call, nil
}
func safeWorkerMember(id string) bool {
	return strings.HasPrefix(id, "mem_") && !strings.ContainsAny(id, "/?# \t\r\n")
}

func workerReceiptText(receipt any) (string, bool) {
	value, ok := receipt.(map[string]any)
	if !ok {
		return "", false
	}
	if command, ok := value["command"].(map[string]any); ok && value["member_id"] != nil {
		id, _ := command["command_id"].(string)
		args, _ := command["args"].(map[string]any)
		name, _ := args["display_name"].(string)
		if id != "" && name != "" {
			return "Creating " + name + "… (" + id + ")", true
		}
	}
	id, _ := value["command_id"].(string)
	kind, _ := value["kind"].(string)
	state, _ := value["state"].(string)
	if id == "" || kind == "" {
		return "", false
	}
	switch state {
	case "pending", "done", "refused", "failed", "unknown":
	default:
		return "", false
	}
	text := kind + ": " + state
	if result, ok := value["result_text"].(string); ok && result != "" {
		text += " · " + result
	}
	return text, true
}
