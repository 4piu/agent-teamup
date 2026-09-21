package commands

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/4piu/agent-teamup/plugins/discord-bridge/internal/discord"
	"github.com/4piu/agent-teamup/plugins/discord-bridge/internal/teamup"
)

func TestEscapeDiscordNeutralizesFormattingMentionsAndStructure(t *testing.T) {
	input := "@everyone <@123> #channel **bold** _italic_ [link](https://example.test) `code`\n1. ordered\n- bullet"
	got := EscapeDiscord(input)
	for _, unsafe := range []string{"@everyone", "<@123>", "**bold**", "_italic_", "[link]("} {
		if strings.Contains(got, unsafe) {
			t.Fatalf("escaped result contains %q: %q", unsafe, got)
		}
	}
	if !strings.Contains(got, "@\u200beveryone") || !strings.Contains(got, `\*\*bold\*\*`) || !strings.Contains(got, `\#channel`) ||
		!strings.Contains(got, `1\. ordered`) || !strings.Contains(got, `\- bullet`) {
		t.Fatalf("escaped = %q", got)
	}
}

func TestBoundResponseIsValidUTF8AndAtMostDiscordLimit(t *testing.T) {
	got := BoundResponse(strings.Repeat("界", 1000))
	if len(got) > discord.MaximumResponseBytes || !utf8.ValidString(got) || !strings.HasSuffix(got, "Output truncated.") {
		t.Fatalf("bytes = %d, valid = %v, suffix = %v", len(got), utf8.ValidString(got), strings.HasSuffix(got, "Output truncated."))
	}
}

func TestRenderStatusIsDeterministicBoundedAndSafe(t *testing.T) {
	view := StatusView{
		ProjectID: "prj_00000000000000000000000000", TeamupState: "ready", DiscordState: "connected",
		ManualHoldKnown: true, Human: Member{ID: testMember, DisplayName: "@owner", Online: false},
		Agents: []Member{
			{ID: testAgent, DisplayName: "Zulu", Online: true, Availability: "available", WorkState: "idle", Methods: []Method{{ID: "fixture/steer", Version: 2}, {ID: "fixture/queue", Version: 1, Label: "Queue_"}}},
			{ID: "mem_22222222222222222222222222", DisplayName: "Alpha", Online: false},
		},
	}
	got := RenderStatus(view)
	if len(got) > discord.MaximumResponseBytes || strings.Index(got, "Alpha") > strings.Index(got, "Zulu") ||
		!strings.Contains(got, "no manual server hold") || strings.Contains(got, "@owner") || !strings.Contains(got, "@\u200bowner") ||
		strings.Index(got, "fixture/queue") > strings.Index(got, "fixture/steer") || !strings.Contains(got, "Common methods: Queue\\_ v1, fixture/steer v2") {
		t.Fatalf("status = %q", got)
	}
}

func TestRenderRecentIncludesBoundedPublicSummary(t *testing.T) {
	items := make([]RecentMessage, 0, 12)
	for index := 0; index < 12; index++ {
		items = append(items, RecentMessage{Message: teamup.Message{
			ID: "msg_00000000000000000000000000", SenderMemberID: testAgent, ChannelID: testChannel,
			Importance: "high", Content: teamup.Content{Format: "text/plain", Text: "hello @everyone **all**"},
			ReplyToMessageID: "msg_11111111111111111111111111",
		}, SenderLabel: "Worker", ChannelLabel: "global", RecipientText: "Owner", SourceLabel: "agent", DeliveryState: "succeeded"})
	}
	got := RenderRecent(items)
	if len(got) > discord.MaximumResponseBytes || strings.Count(got, "Message ") > 10 || strings.Contains(got, "@everyone") || strings.Contains(got, "**all**") ||
		!strings.Contains(got, "Reply to Teamup") || !strings.Contains(got, "Delivery: succeeded") {
		t.Fatalf("recent = %q", got)
	}
}

func TestRenderOutboundOmitsDeliveryAndEscapesAllDynamicText(t *testing.T) {
	got := RenderOutbound(RecentMessage{Message: teamup.Message{
		ID: "msg_00000000000000000000000000", SenderMemberID: testAgent, ChannelID: testChannel,
		Importance: "normal", Content: teamup.Content{Format: "text/plain", Text: "<@123> #ping"},
	}, SenderLabel: "_Worker_", ChannelLabel: "[global]", RecipientText: "@owner", SourceLabel: "discord", DeliveryState: "pending"})
	if len(got) > discord.MaximumResponseBytes || strings.Contains(got, "Delivery") || strings.Contains(got, "<@123>") || strings.Contains(got, "@owner") || strings.Contains(got, "_Worker_") {
		t.Fatalf("outbound = %q", got)
	}
}

func TestRenderSendResultAndErrorDoNotExposeExtraFields(t *testing.T) {
	result := teamup.MessageAdmission{Message: teamup.Message{ID: "msg_x"}, InitialDeliveries: []teamup.InitialDelivery{{ID: "del_x", InitialState: "pending"}}, IdempotencyReplayed: true}
	got := RenderSendResult(result)
	if !strings.Contains(got, "msg\\_x") || !strings.Contains(got, "del\\_x") || !strings.Contains(got, "replay") {
		t.Fatalf("send result = %q", got)
	}
	if failure := RenderError("bad @everyone **detail**"); strings.Contains(failure, "@everyone") || strings.Contains(failure, "**detail**") || len(failure) > discord.MaximumResponseBytes {
		t.Fatalf("failure = %q", failure)
	}
}
