package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// liveRoster holds the structural identities of a disposable live room: its
// single human, its single global channel and, once attached, its single BYOC
// agent. Display names and descriptions are never used to find them.
type liveRoster struct {
	humanID  string
	agentID  string
	globalID string
}

func decodeLiveRoster(members, channels []byte, wantAgent bool) (liveRoster, error) {
	var memberPage struct {
		Members []struct {
			ID          string  `json:"id"`
			Kind        string  `json:"kind"`
			ControlMode *string `json:"control_mode"`
		} `json:"members"`
	}
	var channelPage struct {
		Channels []struct {
			ID     string `json:"id"`
			Global bool   `json:"global"`
		} `json:"channels"`
	}
	if err := json.Unmarshal(members, &memberPage); err != nil {
		return liveRoster{}, fmt.Errorf("decode members: %w", err)
	}
	if err := json.Unmarshal(channels, &channelPage); err != nil {
		return liveRoster{}, fmt.Errorf("decode channels: %w", err)
	}
	var roster liveRoster
	var humans, agents, globals int
	for _, member := range memberPage.Members {
		switch member.Kind {
		case "human":
			humans++
			roster.humanID = member.ID
		case "agent":
			agents++
			if member.ControlMode == nil || *member.ControlMode != "byoc" {
				return liveRoster{}, fmt.Errorf("agent %s is not BYOC", member.ID)
			}
			roster.agentID = member.ID
		}
	}
	for _, channel := range channelPage.Channels {
		if channel.Global {
			globals++
			roster.globalID = channel.ID
		}
	}
	wantAgents := 0
	if wantAgent {
		wantAgents = 1
	}
	if humans != 1 || agents != wantAgents || globals != 1 {
		return liveRoster{}, fmt.Errorf("room has %d humans, %d agents, %d global channels; want 1, %d, 1", humans, agents, globals, wantAgents)
	}
	if roster.humanID == "" || roster.globalID == "" || (wantAgent && roster.agentID == "") {
		return liveRoster{}, fmt.Errorf("room identity has an empty ID: %+v", roster)
	}
	return roster, nil
}

type liveMessage struct {
	ID                 string   `json:"id"`
	SenderMemberID     string   `json:"sender_member_id"`
	ChannelID          string   `json:"channel_id"`
	RecipientMemberIDs []string `json:"recipient_member_ids"`
	ReplyToMessageID   *string  `json:"reply_to_message_id"`
	ReadState          []struct {
		MemberID string          `json:"member_id"`
		SeenAt   json.RawMessage `json:"seen_at"`
	} `json:"read_state"`
	Content struct {
		Text string `json:"text"`
	} `json:"content"`
}

// findLiveMessage returns the single history message whose content is exactly
// text, and checks its routing. A nil replyTo leaves the reply link unchecked.
func findLiveMessage(history []byte, text, sender, channel string, recipients []string, replyTo *string) (liveMessage, error) {
	var page struct {
		Messages []liveMessage `json:"messages"`
	}
	if err := json.Unmarshal(history, &page); err != nil {
		return liveMessage{}, fmt.Errorf("decode history: %w", err)
	}
	var matches []liveMessage
	for _, message := range page.Messages {
		if message.Content.Text == text {
			matches = append(matches, message)
		}
	}
	if len(matches) != 1 {
		return liveMessage{}, fmt.Errorf("history has %d messages with text %q, want 1", len(matches), text)
	}
	message := matches[0]
	got, want := slices.Clone(message.RecipientMemberIDs), slices.Clone(recipients)
	slices.Sort(got)
	slices.Sort(want)
	switch {
	case message.SenderMemberID != sender:
		return message, fmt.Errorf("%q sender = %s, want %s", text, message.SenderMemberID, sender)
	case message.ChannelID != channel:
		return message, fmt.Errorf("%q channel = %s, want %s", text, message.ChannelID, channel)
	case !slices.Equal(got, want):
		return message, fmt.Errorf("%q recipients = %v, want %v", text, message.RecipientMemberIDs, recipients)
	case replyTo != nil && (message.ReplyToMessageID == nil || *message.ReplyToMessageID != *replyTo):
		return message, fmt.Errorf("%q reply_to_message_id = %v, want %s", text, message.ReplyToMessageID, *replyTo)
	}
	return message, nil
}

// finalLineIs reports whether marker is the last non-empty line of a model
// result. Prose before it is tolerated; the marker is secondary evidence.
func finalLineIs(result, marker string) bool {
	lines := strings.Split(strings.TrimSpace(result), "\n")
	return marker != "" && strings.TrimSpace(lines[len(lines)-1]) == marker
}

func TestDecodeLiveRosterIsStructural(t *testing.T) {
	channels := []byte(`{"channels":[{"id":"chn_g","name":"renamed","global":true},{"id":"chn_x","global":false}]}`)
	byoc := `"control_mode":"byoc"`
	for _, test := range []struct {
		name, members string
		wantAgent     bool
		want          liveRoster
		fails         bool
	}{
		{name: "before attach", members: `{"members":[{"id":"mem_h","kind":"human","display_name":"Claude 1234"}]}`,
			want: liveRoster{humanID: "mem_h", globalID: "chn_g"}},
		{name: "attached", members: `{"members":[{"id":"mem_h","kind":"human"},{"id":"mem_a","kind":"agent",` + byoc + `,"display_name":"Owner"}]}`,
			wantAgent: true, want: liveRoster{humanID: "mem_h", agentID: "mem_a", globalID: "chn_g"}},
		{name: "agent too early", members: `{"members":[{"id":"mem_h","kind":"human"},{"id":"mem_a","kind":"agent",` + byoc + `}]}`, fails: true},
		{name: "two agents", members: `{"members":[{"id":"mem_h","kind":"human"},{"id":"mem_a","kind":"agent",` + byoc + `},{"id":"mem_b","kind":"agent",` + byoc + `}]}`, wantAgent: true, fails: true},
		{name: "managed agent", members: `{"members":[{"id":"mem_h","kind":"human"},{"id":"mem_a","kind":"agent","control_mode":"managed"}]}`, wantAgent: true, fails: true},
		{name: "human without ID", members: `{"members":[{"kind":"human"}]}`, fails: true},
		{name: "agent without ID", members: `{"members":[{"id":"mem_h","kind":"human"},{"kind":"agent",` + byoc + `}]}`, wantAgent: true, fails: true},
		{name: "no human", members: `{"members":[{"id":"mem_a","kind":"agent",` + byoc + `}]}`, wantAgent: true, fails: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := decodeLiveRoster([]byte(test.members), channels, test.wantAgent)
			if test.fails != (err != nil) || (!test.fails && got != test.want) {
				t.Fatalf("roster = %+v, %v", got, err)
			}
		})
	}
	if _, err := decodeLiveRoster([]byte(`{"members":[{"id":"mem_h","kind":"human"}]}`), []byte(`{"channels":[{"id":"chn_g","global":false}]}`), false); err == nil {
		t.Fatal("room without a global channel accepted")
	}
	if _, err := decodeLiveRoster([]byte(`{"members":[{"id":"mem_h","kind":"human"}]}`), []byte(`{"channels":[{"global":true}]}`), false); err == nil {
		t.Fatal("global channel without ID accepted")
	}
}

func TestFindLiveMessageChecksRoutingAndReplyLink(t *testing.T) {
	request := "msg_req"
	other := "msg_other"
	message := func(text, sender, channel, recipients, replyTo string) string {
		link := "null"
		if replyTo != "" {
			link = `"` + replyTo + `"`
		}
		return fmt.Sprintf(`{"id":"msg_%s_%s","sender_member_id":%q,"channel_id":%q,"recipient_member_ids":[%s],"reply_to_message_id":%s,"content":{"text":%q}}`,
			sender, channel, sender, channel, recipients, link, text)
	}
	history := func(messages ...string) []byte {
		return []byte(`{"messages":[` + strings.Join(messages, ",") + `]}`)
	}
	for _, test := range []struct {
		name    string
		history []byte
		replyTo *string
		fails   bool
	}{
		{name: "exact reply", history: history(message("REPLY", "mem_a", "chn_g", `"mem_h"`, request)), replyTo: &request},
		{name: "link unchecked", history: history(message("REPLY", "mem_a", "chn_g", `"mem_h"`, ""))},
		{name: "wrong sender", history: history(message("REPLY", "mem_h", "chn_g", `"mem_h"`, request)), replyTo: &request, fails: true},
		{name: "wrong channel", history: history(message("REPLY", "mem_a", "chn_x", `"mem_h"`, request)), replyTo: &request, fails: true},
		{name: "extra recipient", history: history(message("REPLY", "mem_a", "chn_g", `"mem_h","mem_z"`, request)), replyTo: &request, fails: true},
		{name: "missing link", history: history(message("REPLY", "mem_a", "chn_g", `"mem_h"`, "")), replyTo: &request, fails: true},
		{name: "wrong link", history: history(message("REPLY", "mem_a", "chn_g", `"mem_h"`, other)), replyTo: &request, fails: true},
		{name: "duplicate", history: history(message("REPLY", "mem_a", "chn_g", `"mem_h"`, request), message("REPLY", "mem_a", "chn_g", `"mem_h"`, request)), replyTo: &request, fails: true},
		{name: "no match", history: history(message("REPLY extra", "mem_a", "chn_g", `"mem_h"`, request)), replyTo: &request, fails: true},
		{name: "text only in another field", history: history(message("other", "mem_a", "chn_g", `"mem_h"`, "REPLY")), replyTo: &request, fails: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := findLiveMessage(test.history, "REPLY", "mem_a", "chn_g", []string{"mem_h"}, test.replyTo)
			if test.fails != (err != nil) {
				t.Fatalf("err = %v, want failure %v", err, test.fails)
			}
		})
	}
}

func TestFinalLineIsMarker(t *testing.T) {
	for result, want := range map[string]bool{
		"CLAUDE_OK":                         true,
		"All tools succeeded.\n\nCLAUDE_OK": true,
		"CLAUDE_OK\n":                       true,
		"CLAUDE_OK\nDone.":                  false,
		"The marker is CLAUDE_OK":           false,
		"":                                  false,
	} {
		if got := finalLineIs(result, "CLAUDE_OK"); got != want {
			t.Errorf("finalLineIs(%q) = %v, want %v", result, got, want)
		}
	}
}
