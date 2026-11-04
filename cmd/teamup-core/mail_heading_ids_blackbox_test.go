//go:build linux

package main

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"
)

// Mail heading IDs (contract implementation/2026-10-30-mail-heading-ids-
// contract-claude.md, H-1 to H-3): every landed item's first line carries the
// IDs a reply needs, so a fresh worker can answer with `send` without a
// room_snapshot call.
//
//	channel item:  — <msg id> · #<channel name> (<channel id>) · <name> (<member id>) · <time>
//	room mail:     — <msg id> · private · Teamup · <time>   (no ID: not a reply target)
//
// The route is a real server and two real OpenCode bridges (the same landing prompt
// reaches every app, P4 R-31). A (sender) sends B (recipient) a message with a
// short reply deadline in #global; B's first landing is the channel item
// (HD-1). B does not reply, so at the deadline the room sends B its reminder
// (P5 R-7), which lands as a private item from the room's own sender (HD-2,
// HD-3). A private channel accepts mail only from the room's sender (P5 R-16),
// so the reminder is the one way a private item reaches a member.
const mailHeadingTeamupSenderID = "mem_7f3n8j4q2x6r9t0v5w1y2z3a4b"

var mailHeadingMessageID = regexp.MustCompile(`msg_[0-9a-z]{26}`)

func TestMailHeadingIDsBlackBox(t *testing.T) {
	if testing.Short() {
		t.Skip("process fixture")
	}
	harness := newRuntimeHarness(t)
	projectPath := harness.newProject(t, "mail-heading-ids")
	harness.deferDown(t, projectPath)
	harness.mustRun(t, projectPath, "connector", "opencode", "install")
	harness.mustRun(t, projectPath, "server", "up", "-d")

	room := externalStatus(t, harness, projectPath)
	sender := startOpenCodeBridge(t, harness, projectPath, "ses_sender0123456789abcdefghijkl", room.ProjectID)
	joined, message := clifixBridgeCall(sender, "chat.join", `{"idempotency_key":"hd-sender-join"}`)
	senderID, _ := joined["member_id"].(string)
	if message != "" || senderID == "" {
		t.Fatalf("sender join = %v %q", joined, message)
	}
	recipient := startOpenCodeBridge(t, harness, projectPath, "ses_recipient0123456789abcdefghijkl", room.ProjectID)
	joined, message = clifixBridgeCall(recipient, "chat.join", `{"idempotency_key":"hd-recipient-join"}`)
	recipientID, _ := joined["member_id"].(string)
	if message != "" || recipientID == "" || recipientID == senderID {
		t.Fatalf("recipient join = %v %q", joined, message)
	}
	channelID := blackboxChannelID(t, harness, projectPath, "global")
	senderName := blackboxMemberNameByID(t, harness, projectPath, senderID)
	if senderName == "" {
		t.Fatalf("sender %s has no display name in the roster", senderID)
	}
	if _, why := clifixBridgeCall(recipient, "session.signal", `{"kind":"idle"}`); why != "" {
		t.Fatal(why)
	}

	// A sends B a message that is due in 4 s; B reads it and does not reply.
	sentText, message := clifixBridgeTool(sender, "chat.send", `{"channel_id":"`+channelID+`","recipient_member_ids":["`+recipientID+`"],`+
		`"text":"HD request body","reply_within_ms":4000,"idempotency_key":"hd-request"}`)
	if message != "" {
		t.Fatalf("send = %q", message)
	}
	encoded, _ := json.Marshal(sentText)
	messageID := mailHeadingMessageID.FindString(string(encoded))
	if messageID == "" {
		t.Fatalf("send result carries no message ID: %s", encoded)
	}

	landing := func(what string) string {
		t.Helper()
		deadline := time.After(40 * time.Second)
		for {
			select {
			case line, ok := <-recipient.lines:
				if !ok {
					t.Fatalf("hold closed before the %s landed", what)
				}
				var frame copilotBridgeFrame
				if err := json.Unmarshal([]byte(line), &frame); err != nil {
					t.Fatal(err)
				}
				if frame.Kind != "event" || frame.Method != "mail.land" {
					continue
				}
				var payload clifixLanding
				if err := json.Unmarshal(frame.Payload, &payload); err != nil || !clifixBatch.MatchString(payload.BatchID) {
					t.Fatalf("invalid landing: %s", line)
				}
				result, _ := json.Marshal(map[string]any{"version": 1, "kind": "event", "method": "mail.land_result", "payload": map[string]string{"batch_id": payload.BatchID, "outcome": "accepted"}})
				recipient.write(string(result))
				return payload.Prompt
			case <-deadline:
				t.Fatalf("the %s did not land within 40 s", what)
			}
		}
	}
	requestLanding := landing("request")
	reminderLanding := landing("deadline reminder")

	// itemLine returns the first line of the item for id, or "".
	itemLine := func(text, id string) string {
		for _, line := range strings.Split(text, "\n") {
			if strings.HasPrefix(line, "— "+id+" · ") {
				return line
			}
		}
		return ""
	}

	t.Run("HD-1 channel item", func(t *testing.T) {
		want := "— " + messageID + " · #global (" + channelID + ") · " + senderName + " (" + senderID + ") · "
		if line := itemLine(requestLanding, messageID); !strings.HasPrefix(line, want) {
			t.Fatalf("channel item heading = %q, want prefix %q\nlanding: %q", line, want, requestLanding)
		}
	})

	reminderID := ""
	for _, line := range strings.Split(reminderLanding, "\n") {
		if strings.HasPrefix(line, "— msg_") {
			reminderID = mailHeadingMessageID.FindString(line)
			break
		}
	}
	if reminderID == "" || reminderID == messageID || !strings.Contains(reminderLanding, "Reply owed to") {
		t.Fatalf("the second landing is not the room's reply reminder: %q", reminderLanding)
	}

	t.Run("HD-2 private item", func(t *testing.T) {
		line := itemLine(reminderLanding, reminderID)
		if !strings.HasPrefix(line, "— "+reminderID+" · private · ") || strings.Contains(line, "#") {
			t.Fatalf("private item heading = %q, want `— <id> · private · ` and no `#`", line)
		}
	})

	// The room's sender is named by its sender label and has no ID: it is not
	// a reply target (the room refuses system members as recipients).
	t.Run("HD-3 room mail", func(t *testing.T) {
		want := "— " + reminderID + " · private · Teamup · "
		line := itemLine(reminderLanding, reminderID)
		if !strings.HasPrefix(line, want) || strings.Contains(line, mailHeadingTeamupSenderID) {
			t.Fatalf("room mail heading = %q, want prefix %q and no member ID", line, want)
		}
	})

	sender.close()
	recipient.close()
}

func blackboxMemberNameByID(t *testing.T, harness *runtimeHarness, projectPath, id string) string {
	t.Helper()
	var page struct {
		Members []struct {
			ID          string `json:"id"`
			DisplayName string `json:"display_name"`
		} `json:"members"`
	}
	if err := json.Unmarshal([]byte(harness.mustRun(t, projectPath, "chat", "members", "--json")), &page); err != nil {
		t.Fatal(err)
	}
	for _, member := range page.Members {
		if member.ID == id {
			return member.DisplayName
		}
	}
	return ""
}
