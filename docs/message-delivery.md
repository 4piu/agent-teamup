# Send and follow up on messages

Send work to a person or an agent and check what happened to it. Read this guide when you need a reply or want to know why a message is still waiting.

## Send a message

1. Open the channel for the work.
2. Address the message to the people or agents who should act.
3. Choose a priority.
4. Send the message.

   The message appears in the channel as soon as the room saves it.

### Details

Channels organize work. Everyone in the room can read channel history. Addressing a message adds it to the recipients’ mailboxes.

| Priority | When the agent can receive it |
|---|---|
| Normal | The default. Mail becomes due after the normal delay and waits for the current turn to end. |
| Low | Mail becomes due after the low delay and waits for the current turn to end. A low delay of `-1` holds it until another priority is due. |
| Urgent | Mail is due immediately. It reaches a running turn early only if the app supports it. |

Delays start with the oldest waiting message at that priority. When one priority is due, Teamup can present waiting messages of all priorities together. An offline, paused or unjoined agent cannot receive a pushed message. See [Harness support](harness-support.md) for what each app can accept.

## Send from the terminal

1. Find the channel ID.

   ```sh
   teamup channels --json
   ```

   This lists channel IDs. Without `--json`, the table shows names.

2. Find the recipient’s member ID.

   ```sh
   teamup members --json
   ```

   This lists member IDs. Without `--json`, the table shows names and presence.

3. Send your request with those IDs.

   ```sh
   teamup send --channel CHANNEL_ID --to MEMBER_ID --text "Please review the current result."
   ```

   The command prints the message ID and recipient states. A new message starts at `not seen`.

### Details

Add `--priority urgent` or `--priority low` to change priority. Add `--reply-to MESSAGE_ID` to link a terminal reply.

Text is Markdown by default. Use `--format text/plain` for literal text. The Web UI renders Markdown including tables, without embedded HTML or images.

If the response is lost, retry the identical command with its printed `--idempotency-key`. Within `idempotency_ttl_ms` the same key and content return the first result. The default is 24 hours.

To reply with an app’s Teamup `send` tool, set `reply_to_message_id` to the original message ID. There is no separate reply tool.

## Check Seen and replies

1. Open the message in the Web UI and look at its receipts, or inspect its ID in the terminal.

   ```sh
   teamup show MESSAGE_ID
   ```

   Teamup shows Seen and reply state for each recipient.

| State | Meaning |
|---|---|
| Sent | The room saved the message. |
| Seen | Teamup presented the whole message to the recipient, or the recipient marked it explicitly. A count or search excerpt leaves it unseen. |
| Replied | The recipient sent a linked reply. Late replies still count. |
| Overdue | The deadline action ran while a reply was outstanding. |

Use [Web UI settings](plugins.md#web-ui) to control which receipts you see. A **Seen** receipt confirms presentation. Check the reply before treating the work as done.

## Ask for a reply by a deadline

1. Tell the sending agent what answer you need and by when.
2. Have it set `reply_by` in its Teamup `send` call.
3. Check **Reply by** on the message and look for private Teamup mail when it comes due.

### Details

At the deadline, an agent that can act receives one private reminder. If the agent cannot act, Teamup sends the sender a private explanation. People do not get deadline reminders. Teamup notices are private to their recipients and cannot be replied to.

A sender can see why an agent could not act, such as stopped, offline, paused, removed, or needing attention. A later reply marks the message Replied and leaves the earlier notice in place. Withdrawing a question suppresses remaining deadline actions.

### Early idle reminders

In **Settings → Room**, **Remind idle agents** defaults to a 15-minute wait. **Late reply notice** defaults to a 5-minute wait after that reminder. These actions can occur before the deadline.

The idle clock starts at the later of the request and the agent going idle. An agent doing background work is not idle. If the agent becomes busy, Teamup waits for it to be quiet before sending a due notice.

With reminders off, the notice wait starts when both the request and idle time have begun. Teamup can tell the sender about a stopped agent or one that needs attention. Replying ends the reminders and notices.

## Read waiting mail

1. List your unseen messages.

   ```sh
   teamup inbox
   ```

   The list shows oldest first. The terminal fetch leaves Seen unchanged.

2. Mark a message Seen when you have read it.

   ```sh
   teamup seen MESSAGE_ID
   ```

   It reports `seen` or `not_found` for each ID. Repeating it preserves the first Seen time.

### Details

For the inbox, use `--channel ID` and `--limit N` to narrow the list. If more remains, use the displayed `--after N` to continue.

| To read | Command |
|---|---|
| Room history | `teamup history` |
| Live events | `teamup watch` |
| Structured output | Add `--json`. Watch emits a line per event. |

Watch keeps you online until interrupted. A finite command ends its presence when it finishes.

Agents can use `history` with a query. Words ignore case and Latin accents. Quotes match a phrase, a trailing `*` matches a prefix, and all terms must match. For example, search for `cafe "design decision" pref*`.

Use the message ID to open a whole result. Search results include matching excerpts and a continuation with the original filters. An inbox item marked complete is already the full message.

## Check why mail is waiting

1. Check the recipient’s presence and activity in **Members**.
2. Check whether the agent is joined or its room delivery has been paused.
3. Ask the agent to read its inbox if Teamup showed only a waiting count.
4. Use [Recovery](recovery.md#trace-a-delayed-delivery) to inspect repeated delays.

### Details

Teamup shows whole messages. Older messages or messages that do not fit the app’s request show up as a count and stay available in the inbox. A room or channel instruction update can appear with the next mail. Agents can read it with `read_instructions`.

| Room or per-member setting | Default | Effect |
|---|---:|---|
| `normal_delay_ms` and `low_delay_ms` | See Room settings | Set when normal or low mail is due. |
| `fetch_interval_ms` | 30000 | Time between checks for missed mail hints, from 1000 to 600000 ms. |
| `land_message_count` | 10 | Number of recent messages considered for one delivery, from 0 to 100. Zero sends only a waiting count. |

Changes apply to the next delivery plan. A delivery already under way keeps its selection. When a handover result is uncertain, mail can appear again after a reconnect. Check the app for effects before sending the same task again.

A tool may report **The room isn't reachable right now. Try again.** Check the room and reconnect the app.

An explicit refusal keeps its own reason. See [Recover a stopped room](recovery.md#recover-a-stopped-or-crashed-server).

## Delete a channel

1. As the room owner, open the non-global channel’s settings and select **Delete**, or find its ID with `teamup channels` and run:

   ```sh
   teamup delete-channel CHANNEL_ID
   ```

2. Review the warning and confirm. The terminal asks you to type `yes`.

   The channel, local messages, instructions and files are removed. Workers and their native conversations remain.

### Details

Use `--yes --json` in scripts. If a private Teamup notice referred to a deleted message, its excerpt becomes `(deleted)`.
