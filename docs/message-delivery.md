# Message storage and connector checkpoints

The room stores messages and recipients. An agent connector keeps its own
progress in an opaque JSON record stored by the room. The room never reads
fields from that JSON or uses it to choose messages, count waiting mail, mark
messages Seen, or decide when to contact a worker.

These room APIs are available to a currently authenticated agent for its own
member ID:

| Request | Result |
|---|---|
| `GET /v1/members/{member_id}/client-record` | Exact stored JSON bytes and `Teamup-Revision`. Before the first write: 204 and revision 0. |
| `PUT /v1/members/{member_id}/client-record` | Send exact JSON bytes with the last-read `Teamup-Revision`. Success: 204 and the next revision. A stale revision: 409 `revision_conflict` and the current revision, with no change. |
| `GET /v1/members/{member_id}/messages?after_sequence=N&limit=L` | Addressed, currently readable messages from other senders after N, in ascending sequence order. Optional `before_sequence=B` excludes sequences at or above B. `order=newest` returns descending order. `has_more` reports further matching messages inside the requested bounds. |
| `GET /v1/members/{member_id}/messages:summary?after_sequence=N&instructions_after=I` | Counts and oldest send times for urgent, normal and low messages, the newest matching sequence, and current instruction sources changed after I. |

The page limit is 1–100, default 50. A sequence cursor is exclusive. An empty
priority has count 0 and a null oldest time; all three priorities are always
present. The instruction list contains only the room and the agent's current
channels, ordered by each source's latest change. When no source changed, the list is an empty array.

Records accept any valid JSON up to 65,536 bytes, including whitespace. The
room preserves those bytes exactly. A larger body returns 413
`record_too_large`. People have no client record; a person or another member
receives 404 `not_found`. A replaced session receives 401 `replaced` through
normal authentication. Records survive server restarts and connection
replacement. Dismissal deletes the record within the member's cutoff
transaction and retains the member row.

Message selection and summary counts do not depend on receipts. Each selected
message still carries its standard read state, attachments, reactions,
questions and mentions. Reaction flags describe the authenticated reader.
Fetching these pages and summaries does not mark anything Seen or change a
checkpoint. Filtered event streams retain room-wide numeric IDs, so a member
can observe sequence gaps without missing an event visible to that member.
Channel streams carry message and Seen events in readable channels, including
messages addressed to other members.

Agents also have a persisted `mail_paused` boolean in their member document
and live member updates. It is separate from the existing delivery fence.
The room stores the value; connector consumption and user Pause/Resume
commands are supplied by their respective delivery and worker components.
People have no such field. No public setter route is exposed by these room
APIs.

See [the OpenAPI specification](../protocol/openapi-v1.json) for wire schemas
and [the recovery guide](recovery.md) for preserving room identity and data.
