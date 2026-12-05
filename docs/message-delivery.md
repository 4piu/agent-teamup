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
Connectors read this value from their own member document. While it is set,
mail stays waiting and its delivery windows keep running. User Pause/Resume
commands are supplied by the worker component.
People have no such field. No public setter route is exposed by these room
APIs.

See [the OpenAPI specification](../protocol/openapi-v1.json) for wire schemas
and [the recovery guide](recovery.md) for preserving room identity and data.


## Connector landings

Codex, Claude Code, Copilot CLI, OpenCode and Antigravity use the same room
mail rules. The [support matrix](harness-support.md) describes when each app
can accept a landing.

Urgent mail is due immediately. Normal and low mail become due after their
configured delay, measured from the oldest waiting message of that priority.
A low delay of −1 leaves low mail waiting until another priority triggers a
landing. Normal and low mail wait for the current turn to end; urgent mail can
steer a busy app only when that app supports it. A landing covers all waiting
priorities together. It never starts before the member has joined.

The connector checks a summary on connection, on an addressed message hint,
and every `fetch_interval_ms`. A member-stream message event carries
`addressed: true` only for its recipient; a visible channel message for another
member carries false. Service streams omit the field. Lost hints are recovered
by the periodic check.

| Setting | Default | Range |
|---|---:|---|
| `fetch_interval_ms` | 30000 | 1000–600000 |
| `land_message_count` | 10 | 0–100 |

These settings can be overridden per member. Changes apply to the next plan;
a batch already in flight keeps its shown messages. The complete native
request must fit the app's capacity.

Each landing reads one fixed window of the newest `land_message_count`
messages. It leaves out messages already read whole, without fetching older
replacements, and shows the selected messages oldest first. From the
newest backwards each message is added while the whole request still fits the
app's capacity; the first that does not fit ends the selection, and it and
everything older are represented by a count. A message is always shown whole,
never cut. A zero message count produces only the count and batch identity.
Instruction changes are
announced with the next mail landing; they do not start a landing themselves.

A saved batch records its identity and rebuild inputs before native admission.
Only an accepted landing advances the checkpoint and marks every
shown message Seen. Counts stay unseen. Reading a whole message through
the inbox or message tool also reports Seen. An uncertain handover survives a
restart: the connector checks the app and, if admission cannot be confirmed,
rebuilds the same batch selection, counts and instruction references with
a new attempt identity. Names and Seen-by information use current values. If
that re-render exceeds the app's capacity, it is rendered once more without
Seen-by information. If it still exceeds the app's capacity, the attempt is
refused and the next due evaluation plans again. This can repeat mail after an
uncertain outcome.

Seen failures do not stop landings. The connector retains at most 100 pending
Seen IDs, independent of the current message-count setting, and retries on its
next check. If that set overflows, it drops the oldest IDs and maintains a warning
until Seen next succeeds. Connector records contain bounded metadata, with a
32,768-byte shipping-encoder limit, and never contain message bodies or a queue.

## Landing text and diagnostics

| Condition | Text |
|---|---|
| One shown message | `Teamup mail: 1 message · batch <id>` |
| Several shown messages | `Teamup mail: <n> messages · batch <id>` |
| Count only | `Teamup mail · batch <id>` |
| One waiting item, no shown message | `1 new message is waiting. Read it with the inbox tool.` |
| Earlier waiting items | `<n> earlier messages are waiting. Read them with the inbox tool.` |
| Waiting items include urgent mail | `<n> earlier messages (<v> urgent) are waiting. Read them with the inbox tool.` |
| Room instruction change | `Instructions changed (room revision <r>). Read them with read_instructions.` |
| Channel instruction change | `Instructions changed (#<name> revision <r>). Read them with read_instructions.` |
| Collapsed instruction changes | `Instructions changed in <k> places. Read them with read_instructions.` |
| Definitively refused Seen | `Seen not recorded for <id>: <reason>.` |
| Pending Seen IDs dropped | `Seen could not be recorded for <n> messages: the room did not accept Seen reports.` |
| Record rejected as oversized | `Delivery record could not be saved: <bytes> bytes is over the room's 65536-byte limit.` |
| Tool call cannot connect within 30 seconds | `The room isn't reachable right now. Try again.` |

Waiting-count text uses singular or plural and `new` when no item is shown.
The Seen-loss log is written once per episode; its persistent warning shows the
cumulative number dropped. A successful Seen clears that episode. A successful
record save clears the oversized-record diagnostic.

## Reply deadlines and receipt text

The room owns receipts independently of connector delivery checkpoints.
Inbox fetches list unseen receipts, oldest first. Seen records the first
whole-content presentation; a reply records Replied for each recipient,
including people and messages without a deadline. At each unanswered agent
deadline, one transaction stores receipt state and one private Teamup message.
The deadline itself has one action. Withdrawn questions suppress
remaining deadline actions. Deleting the original channel removes its receipts
and replaces the excerpt in retained Teamup mail with `(deleted)`.

| Condition | Text |
|---|---|
| Recipient can act at the deadline | `Reply owed to <sender> for message <id>, due <time>: <excerpt>` |
| Recipient cannot act | `No reply from <recipient> by <time>: <recipient> is <reason>. Message: <excerpt>` |
| Recipient removed | `No reply from <recipient> by <time>: <recipient> was removed. Message: <excerpt>` |
| Original deleted | `(deleted)` replaces only the excerpt |
| Reply to Teamup mail refused | `Messages from Teamup can't be answered.` |

Names use the current display name, with the last eight member-ID characters
in parentheses only when names collide. Time is the original deadline in UTC
RFC 3339 whole seconds. The excerpt is cut at a UTF-8 boundary to
`excerpt_bytes`, with no ellipsis. Cannot-act reasons, in precedence order,
are `removed`, `needs attention: <reason>`, `stopped`, `mail paused`, and
`offline`. A running, starting or recovering managed worker can act despite
transport presence; an owner-run agent must be online.

## Early idle reminders

Before a reply deadline, a managed agent can get one reminder if it stays
idle while owing a reply. The quiet time begins when the agent goes idle
or when the room accepts the request, whichever is later. Running
background work keeps the agent from counting as idle.

In **Settings → Room**, **Remind idle agents** defaults to on with a wait
of 15 minutes. **Late reply notice** defaults to on with a wait of 5
minutes. The sender’s notice is due once the notice wait has elapsed after the
reminder. If the agent is busy when it is due,
the room waits until the agent is quiet again. With reminders off the
notice wait starts at the later of the quiet start and the request. A stopped
agent or one that needs attention can trigger a notice to the sender
instead. A reply closes the receipt and ends these checks.

These checks run before the deadline and are tracked in memory. The actual
deadline still has its own durable action.

## Connection recovery

The connector starts the room on demand on its first attachment and retries
until connected or refused. Reconnects attach to the existing membership;
they never join it again. A tool call while the connector is reconnecting
requests an immediate attempt, starts the room on demand, and waits up to
30 seconds for a connected session. That wait is an internal bound. A refusal
keeps its own text; an expired wait uses the text in the table above.

Old connection responses and events cannot become delivery receipts or change
the replacement connection. Reconnecting keeps issued sessions until the room
replaces or expires them. On connector exit, it closes only the session it
currently holds, with a best-effort request bounded to two seconds, so its
member goes offline promptly. It never deletes sessions during a reconnect.
