# C-27/B1 person-stream coverage gap

Read-only coverage audit at tester d54b66dc against P4a-1 reviewer B1 (`logs/P4/A28/review/p4a1-code-review-claude-reviewer-2.md`). No builds, tests or runtime probes.

**Gap: yes.** Existing C-28 (`p4a_queries_test.go`, TestP4aC28FilteredReplayAndLive) opens agent M/N streams and interprets addressing for those viewers. The C-27 inherited integration list explicitly makes the person a recipient; its unread-navigation.spec.ts message fixture likewise uses recipient_member_ids:[human_self]. Neither asserts that an actual person viewer receives messages sent between *other* members in a channel the person can read. The reviewer found precisely that missing property. This audit preceded P4 A34; the channel-visibility ruling now also corrects C-28 as documented below.

## Draft slice supplement

`TestP4aC27PersonStreamIncludesOtherMembersChannelMessages` uses the existing real-room/HTTP/SSE harness. It is a room-side slice supplement, not a replacement for C-27's real page/inbox/read-state/record integration case.

- Bootstrap the attached human operator; heartbeat session JSON proves acting_member_id and role, and member lookup proves that viewer is human and distinct from sender/recipient.
- Enroll two scripted agents A/B, used only to send and report Seen. No native app/model or agent-viewer stream is involved.
- A sends to B alone in the global channel. A normal person GET confirms readability, sender, channel and the exact recipient list excluding the viewer. B's Seen POST must return200.
- For replay, record the person's cursor before target message/Seen and an addressed-to-person barrier. Open the **person's** stream at that cursor. The barrier must arrive first as a setup/stream-health positive control; the same stream must also contain the A-to-B message.accepted and message.read_state.updated envelopes for that target ID.
- Repeat for a stream opened before the live target/Seen/barrier. Each event assertion has a5s deadline and logs IDs/phase plus raw frames on first failure.
- Missing barrier is setup failure; barrier present but A-to-B message/Seen absent is P4A_PRODUCT_FAILURE. Shared cleanup cancels both ledgers and stops only the owned scratch room. No guessed negative visibility rule, no agent-visibility arm, no product edit.

Fail-first is held for Delivery's separate explicit grant. Nothing has run. If replay fails first, the live arm remains unreached and is not claimed. No old case/oracle is weakened; the ordinary90/105s driver caps apply to this new TestP4a case.

## A34 correction to C-28

P4 A34 explicitly rules (a): agents and people receive channel message and Seen events whether addressed or not. This corrects C-28's wrong reading; private mail is P5 and is not represented by an N-only recipient list in the global channel.

C-28 now requires its N-only global message in M's replay and live stream, and requires Seen for both phases' unaddressed messages. X remains hidden because M is outside its cohort; its negative message/Seen checks remain. Existing order, roster, instructions, join and config checks remain. The shared addressed-message query fixture and C-28b summary expectations remain unchanged: this amendment changes stream visibility, not mailbox addressing.

The person-viewer supplement above remains committed unchanged. No builds or cases have run at this head. Fail-first requested on badc22b3 for the single corrected C-28 case, once, with the person case held unless separately granted.

## A35 current-membership correction

P4 A35 corrects the pre-join replay reading: visibility follows current membership, the same as channel history. C-28 still excludes X messages/Seen before joining. After M joins X, replay from the original cursor requires both pre-join X messages plus the joined message, and the existing pre-join Seen event. After all unchanged roster/instruction/config checks, M leaves X; a fresh replay from that same old cursor must hide every X message/Seen again, behind an addressed global barrier. Other assertions and the person supplement are unchanged. This is a corrected wrong reading under A35, not a loosening. No build or test run; Codex-Go-Dev-3 owns the granted rerun on 39d9a154.
