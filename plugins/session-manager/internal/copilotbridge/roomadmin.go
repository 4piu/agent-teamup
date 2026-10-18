package copilotbridge

import "github.com/modelcontextprotocol/go-sdk/mcp"

// Decision: forward room administration through the existing bound hold.
// Serves: managed coordinators get the same tools as BYOC coordinators.
// Evidence: invoke already preserves the method, arguments and MCP envelope.
// Alternative: a second HTTP client would duplicate attachment ownership.
// Cost: mirrored schemas; the connector validates and core authorizes them.
type createChannelInput struct {
	IdempotencyKey string `json:"idempotency_key"`
	Name           string `json:"name"`
	Description    string `json:"description,omitempty"`
}
type updateChannelInput struct {
	ChannelID        string  `json:"channel_id"`
	ExpectedRevision int64   `json:"expected_revision"`
	Name             *string `json:"name,omitempty"`
	Description      *string `json:"description,omitempty"`
}
type setInstructionInput struct {
	ChannelID        string  `json:"channel_id"`
	ExpectedRevision int64   `json:"expected_revision" jsonschema:"instruction revision, 0 when absent"`
	Text             *string `json:"text"`
}
type setChannelAgentsInput struct {
	ChannelID        string   `json:"channel_id"`
	ExpectedRevision int64    `json:"expected_revision"`
	MemberIDs        []string `json:"member_ids"`
}
type archiveChannelInput struct {
	ChannelID        string `json:"channel_id"`
	ExpectedRevision int64  `json:"expected_revision"`
}
type workerConversationInput struct {
	BindingID string `json:"binding_id"`
	View      string `json:"view,omitempty" jsonschema:"conversation (default), turns, item, or processes"`
	Limit     int    `json:"limit,omitempty" jsonschema:"records per page, 1 to 200; conversation and turns accept at most 50"`
	Cursor    string `json:"cursor,omitempty"`
	TurnKey   string `json:"turn_key,omitempty"`
	ItemID    string `json:"item_id,omitempty"`
}
type workerMessageInput struct {
	Action         string `json:"action,omitempty" jsonschema:"send (default), cancel, resend or discard"`
	BindingID      string `json:"binding_id,omitempty"`
	Text           string `json:"text,omitempty"`
	TurnID         string `json:"turn_id,omitempty"`
	IdempotencyKey string `json:"idempotency_key,omitempty"`
}

func (bridge *Bridge) registerRoomAdminTools(server *mcp.Server) {
	addTool[createChannelInput](bridge, server, "create_channel", "Create a Teamup channel (coordinators only). Reuse the exact idempotency_key and fields after an uncertain response. Set its instruction afterwards with set_instruction at expected_revision 0, and its agents with set_channel_agents.")
	addTool[updateChannelInput](bridge, server, "update_channel", "Rename a channel or change its description (coordinators only). expected_revision is the channel revision from room_snapshot; a stale one is refused, and room_snapshot shows the current values.")
	addTool[setInstructionInput](bridge, server, "set_instruction", "Replace a channel's instruction; empty text clears it (coordinators only). expected_revision is the instruction revision from read_instructions or room_snapshot, 0 when the channel has none; a stale one is refused.")
	addTool[setChannelAgentsInput](bridge, server, "set_channel_agents", "Set exactly which agents are in a channel (coordinators only). member_ids replaces the whole list; an empty list removes all. expected_revision is the channel revision from room_snapshot; a stale one is refused.")
	addTool[archiveChannelInput](bridge, server, "archive_channel", "Archive a channel: it becomes read-only and its history is kept (coordinators only). Deleting a channel is left to the room owner. expected_revision is the channel revision from room_snapshot.")
	addTool[workerConversationInput](bridge, server, "worker_conversation", "For coordinators: read a managed worker's conversation or processes. view \"conversation\" (the default) reads native history joined to Teamup's turn log; \"turns\" reads the turn log alone; \"item\" reads one item; \"processes\" reads a separate bounded process snapshot. Conversation pages hold at most 50 turns; process pages at most 200 rows. Continue either with next_cursor. Non-coordinators are refused.")
	addTool[workerMessageInput](bridge, server, "worker_message", "For coordinators: send a managed worker a direct message (not a room message). It waits behind a running turn and never interrupts one. action \"send\" (the default) takes binding_id, text and idempotency_key; \"cancel\" takes a pending turn_id; \"resend\" takes an uncertain turn_id plus a new idempotency_key; \"discard\" takes an uncertain turn_id. Non-coordinators are refused.")
}

type reactInput struct {
	MessageID      string `json:"message_id" jsonschema:"full msg_ ID of the message"`
	Emoji          string `json:"emoji" jsonschema:"exactly one standard emoji, fully qualified, such as 👍 or ❤️"`
	IdempotencyKey string `json:"idempotency_key" jsonschema:"caller-chosen operation ID; reuse this exact value and the same fields when retrying an uncertain call"`
}
type reactionsInput struct {
	MessageID string `json:"message_id" jsonschema:"full msg_ ID of the message"`
	Emoji     string `json:"emoji,omitempty" jsonschema:"list who reacted with this emoji; omit to list every emoji"`
	Cursor    string `json:"cursor,omitempty" jsonschema:"cursor from the previous reactions page; omit for the first page"`
}

// reactionNotice repeats the shared tool wording: plugins cannot import the
// connector package that defines it.
const reactionNotice = " A reaction notifies and wakes no one, so it is no substitute for a reply someone has to act on."

func (bridge *Bridge) registerReactionTools(server *mcp.Server) {
	addTool[reactInput](bridge, server, "react_add", "Add your emoji reaction to a Teamup message: exactly one standard emoji, fully qualified (❤️ is U+2764 U+FE0F)."+reactionNotice+" Adding one already there changes nothing. Reuse the exact idempotency_key and fields after an uncertain response.")
	addTool[reactInput](bridge, server, "react_remove", "Remove your emoji reaction from a Teamup message. Removing one that is not there changes nothing. Reuse the exact idempotency_key and fields after an uncertain response.")
	addTool[reactionsInput](bridge, server, "reactions", "List a Teamup message's reactions: without emoji, every emoji with its count and first reactors; with emoji, who reacted with it, with member IDs. Follow the returned cursor for more; if the reactions changed meanwhile, start again without it."+reactionNotice)
}
