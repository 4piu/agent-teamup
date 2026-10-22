package copilot

import "github.com/4piu/agent-teamup/internal/connectors/connectorchat"

// Decision: expose the shared coordinator tools on the extension as on MCP.
// Serves: coordinators administer their room without a separate CLI session.
// Evidence: the bridge already carries model tool calls to the bound member.
// Alternative: CLI-only administration loses that identity. Cost: five schemas;
// validation, authority, compact receipts and sizing stay in the shared path.
func roomAdminSchema(tool string) map[string]any {
	text := map[string]any{"type": "string"}
	properties := map[string]any{"channel_id": text, "expected_revision": map[string]any{"type": "integer", "minimum": 1}}
	required := []string{"channel_id", "expected_revision"}
	switch tool {
	case connectorchat.ToolWorkerClear, connectorchat.ToolWorkerCompact:
		properties = map[string]any{"binding_id": text, "expected_revision": map[string]any{"type": "integer", "minimum": 1}, "idempotency_key": text}
		required = []string{"binding_id", "expected_revision", "idempotency_key"}
	case connectorchat.ToolWorkerRemove:
		properties = map[string]any{"binding_id": text, "expected_revision": map[string]any{"type": "integer", "minimum": 1}, "conversation": map[string]any{"type": "string", "enum": []string{"keep", "archive", "delete"}}, "confirm": text, "confirm_upgrade": map[string]any{"type": "object", "additionalProperties": false, "required": []string{"control_id", "revision", "ownership_revision", "acknowledge_external_use"}, "properties": map[string]any{"control_id": text, "revision": map[string]any{"type": "integer", "minimum": 1}, "ownership_revision": map[string]any{"type": "integer", "minimum": 1}, "acknowledge_external_use": map[string]any{"type": "boolean"}}}, "idempotency_key": text}
		required = []string{"binding_id", "expected_revision", "conversation", "idempotency_key"}
	case connectorchat.ToolWorkerAdd:
		properties = map[string]any{"harness_id": text, "model": text, "reasoning_effort": text, "profile_id": text, "native_conversation_id": text, "display_name": text, "description": text, "idempotency_key": text}
		required = []string{"harness_id", "idempotency_key"}
	case connectorchat.ToolSetRoomInstructions:
		properties = map[string]any{"expected_revision": map[string]any{"type": "integer", "minimum": 0}, "text": text}
		required = []string{"expected_revision", "text"}
	case connectorchat.ToolCreateChannel:
		properties = map[string]any{"idempotency_key": map[string]any{"type": "string", "pattern": "^[A-Za-z0-9._~-]{1,128}$"}, "name": text, "description": text}
		required = []string{"idempotency_key", "name"}
	case connectorchat.ToolUpdateChannel:
		properties["name"], properties["description"] = text, text
	case connectorchat.ToolSetInstruction:
		properties["expected_revision"] = map[string]any{"type": "integer", "minimum": 0}
		properties["text"] = text
		required = append(required, "text")
	case connectorchat.ToolSetChannelAgents:
		properties["member_ids"] = map[string]any{"type": "array", "items": text, "uniqueItems": true}
		required = append(required, "member_ids")
	case connectorchat.ToolWorkerConversation:
		properties = map[string]any{
			"binding_id": text,
			"view":       map[string]any{"type": "string", "enum": []string{"conversation", "turns", "item"}},
			"limit":      map[string]any{"type": "integer", "minimum": 1, "maximum": 50},
			"cursor":     text,
			"turn_key":   text,
			"item_id":    text,
		}
		required = []string{"binding_id"}
	case connectorchat.ToolWorkerMessage:
		properties = map[string]any{
			"action":          map[string]any{"type": "string", "enum": []string{"send", "cancel", "resend", "discard"}},
			"binding_id":      text,
			"text":            text,
			"turn_id":         text,
			"idempotency_key": map[string]any{"type": "string", "pattern": "^[A-Za-z0-9._~-]{1,128}$"},
		}
		// The action-specific requirements are enforced by the shared
		// validator. Keep this an empty array rather than nil: JSON Schema's
		// required keyword does not admit null.
		required = []string{}
	}
	return map[string]any{"type": "object", "properties": properties, "required": required, "additionalProperties": false}
}

// reactionSchema is the extension's parameter schema for one reaction tool.
func reactionSchema(tool string) map[string]any {
	text := map[string]any{"type": "string"}
	properties := map[string]any{"message_id": text, "emoji": text}
	required := []string{"message_id", "emoji"}
	switch tool {
	case connectorchat.ToolReactions:
		properties["cursor"] = text
		required = []string{"message_id"}
	default:
		properties["idempotency_key"] = map[string]any{"type": "string", "pattern": "^[A-Za-z0-9._~-]{1,128}$"}
		required = append(required, "idempotency_key")
	}
	return map[string]any{"type": "object", "properties": properties, "required": required, "additionalProperties": false}
}
