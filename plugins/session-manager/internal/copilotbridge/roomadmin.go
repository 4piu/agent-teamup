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

func (bridge *Bridge) registerRoomAdminTools(server *mcp.Server) {
	addTool[createChannelInput](bridge, server, "create_channel", "Create a Teamup channel (coordinators only). Reuse the exact idempotency_key and fields after an uncertain response. Set its instruction afterwards with set_instruction at expected_revision 0, and its agents with set_channel_agents.")
	addTool[updateChannelInput](bridge, server, "update_channel", "Rename a channel or change its description (coordinators only). expected_revision is the channel revision from room_snapshot; a stale one is refused, and room_snapshot shows the current values.")
	addTool[setInstructionInput](bridge, server, "set_instruction", "Replace a channel's instruction; empty text clears it (coordinators only). expected_revision is the instruction revision from read_instructions or room_snapshot, 0 when the channel has none; a stale one is refused.")
	addTool[setChannelAgentsInput](bridge, server, "set_channel_agents", "Set exactly which agents are in a channel (coordinators only). member_ids replaces the whole list; an empty list removes all. expected_revision is the channel revision from room_snapshot; a stale one is refused.")
	addTool[archiveChannelInput](bridge, server, "archive_channel", "Archive a channel: it becomes read-only and its history is kept (coordinators only). Deleting a channel is left to the room owner. expected_revision is the channel revision from room_snapshot.")
}
