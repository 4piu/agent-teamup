package connectorchat

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/messagewire"
)

func landingTestSettings() LandingSettings {
	return LandingSettings{MessageCount: 10, RouteCapacity: 49152,
		BatchID: deliveryTestID("bat", 1), Attempt: 1, SelfMemberID: "self", App: "Fake",
		Members: []Member{{ID: "sender", DisplayName: "Sender"}}, ChannelNames: map[string]string{"channel": "general"}}
}
func landingTestMessage(i int) Message {
	return Message{ID: deliveryTestID("msg", i), AcceptedSequence: int64(i), SenderMemberID: "sender", ChannelID: "channel",
		CreatedAt: "2026-10-29T02:00:00Z", Priority: "normal", Content: messagewire.Content{Text: fmt.Sprintf("body%d", i)}}
}
func landingTestSize(p Prompt) int {
	b, _ := json.Marshal(map[string]string{"input": p.Text})
	return len(b)
}

func TestPlanLandingFixedWindowDoesNotBackfillReadAhead(t *testing.T) {
	r := EmptyDeliveryRecord()
	r.ReadAhead = []ReadAheadItem{{ID: deliveryTestID("msg", 12), Sequence: 12}}
	var newest []Message
	for i := 12; i >= 3; i-- {
		newest = append(newest, landingTestMessage(i))
	}
	p := PlanLanding(LandingSummary{ThroughSequence: 12, Count: 12}, newest, r, landingTestSettings(), landingTestSize)
	if p.Err != nil || p.Batch == nil || len(p.Batch.Shown) != 9 || p.Batch.K != 2 {
		t.Fatalf("plan: %+v", p)
	}
	if p.Batch.Shown[0] != deliveryTestID("msg", 3) || p.Batch.Shown[8] != deliveryTestID("msg", 11) {
		t.Fatal(p.Batch.Shown)
	}
	if !strings.Contains(p.Prompt.Text, "2 earlier messages are waiting. Read them with the inbox tool.") {
		t.Fatal(p.Prompt.Text)
	}
}

func TestPlanLandingHeaderFormsAndWholeBodies(t *testing.T) {
	for _, n := range []int{0, 1, 2} {
		cfg := landingTestSettings()
		cfg.MessageCount = n
		newest := []Message{landingTestMessage(2), landingTestMessage(1)}
		newest[0].Content.Text = strings.Repeat("界", 300)
		p := PlanLanding(LandingSummary{ThroughSequence: 2, Count: 2}, newest, EmptyDeliveryRecord(), cfg, landingTestSize)
		if p.Err != nil {
			t.Fatal(p.Err)
		}
		prefix := "Teamup mail · batch "
		if n == 1 {
			prefix = "Teamup mail: 1 message · batch "
		}
		if n == 2 {
			prefix = "Teamup mail: 2 messages · batch "
		}
		if !strings.HasPrefix(p.Prompt.Text, prefix) {
			t.Fatal(p.Prompt.Text)
		}
		if n > 0 && (!strings.Contains(p.Prompt.Text, strings.Repeat("界", 300)) || strings.Contains(p.Prompt.Text, "Read the rest")) {
			t.Fatal(p.Prompt.Text)
		}
	}
}

func TestPlanLandingUsesRouteCapacity(t *testing.T) {
	cfg := landingTestSettings()
	cfg.RouteCapacity = 512
	msg := landingTestMessage(1)
	msg.Content.Text = strings.Repeat("x", 1000)
	p := PlanLanding(LandingSummary{ThroughSequence: 1, Count: 1}, []Message{msg}, EmptyDeliveryRecord(), cfg, landingTestSize)
	if p.Err != nil || landingTestSize(p.Prompt) > 512 {
		t.Fatalf("plan %v, bytes %d", p.Err, landingTestSize(p.Prompt))
	}
	// A message that cannot fit whole is counted, never cut.
	if len(p.Batch.Shown) != 0 || p.Batch.K != 1 || strings.Contains(p.Prompt.Text, "xxx") {
		t.Fatalf("over-capacity message shown: %+v %q", p.Batch, p.Prompt.Text)
	}
}

func TestLandingRebuildIsStableWhenSettingsChange(t *testing.T) {
	cfg := landingTestSettings()
	msg := landingTestMessage(1)
	msg.Content.Text = strings.Repeat("x", 800)
	p := PlanLanding(LandingSummary{ThroughSequence: 1, Count: 1}, []Message{msg}, EmptyDeliveryRecord(), cfg, landingTestSize)
	if p.Err != nil {
		t.Fatal(p.Err)
	}
	cfg.MessageCount = 0
	got, err := RebuildLanding(*p.Batch, []Message{msg}, cfg)
	if err != nil || got.Text != p.Prompt.Text {
		t.Fatalf("rebuild changed: %v\n%s\n%s", err, p.Prompt.Text, got.Text)
	}
}

func TestLandingCountDecisionTableAndInstructionLines(t *testing.T) {
	for _, tc := range []struct {
		k, v  int64
		shown bool
		line  string
	}{
		{0, 0, true, ""},
		{1, 0, true, "1 earlier message is waiting. Read it with the inbox tool."},
		{1, 1, true, "1 earlier message (1 urgent) is waiting. Read it with the inbox tool."},
		{1, 0, false, "1 new message is waiting. Read it with the inbox tool."},
		{1, 1, false, "1 new message (1 urgent) is waiting. Read it with the inbox tool."},
		{2, 0, true, "2 earlier messages are waiting. Read them with the inbox tool."},
		{2, 1, true, "2 earlier messages (1 urgent) are waiting. Read them with the inbox tool."},
		{2, 0, false, "2 new messages are waiting. Read them with the inbox tool."},
		{2, 2, false, "2 new messages (2 urgent) are waiting. Read them with the inbox tool."},
	} {
		cfg := landingTestSettings()
		b := LandingBatch{ID: cfg.BatchID, K: tc.k, V: tc.v}
		msg := landingTestMessage(1)
		var messages []Message
		if tc.shown {
			b.Shown = []string{msg.ID}
			messages = []Message{msg}
		}
		got, err := RebuildLanding(b, messages, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if tc.line != "" && !strings.Contains(got.Text, "\n\n"+tc.line) || tc.line == "" && strings.Contains(got.Text, "waiting.") {
			t.Fatalf("K=%d V=%d shown=%v: %s", tc.k, tc.v, tc.shown, got.Text)
		}
	}
	cfg := landingTestSettings()
	summary := LandingSummary{ThroughSequence: 1, Count: 1}
	summary.Instructions.ThroughSequence = 7
	summary.Instructions.Changed = []InstructionChange{{Source: "room", Revision: 2}, {Source: "channel", ChannelID: "channel", Revision: 4}}
	plan := PlanLanding(summary, []Message{landingTestMessage(1)}, EmptyDeliveryRecord(), cfg, landingTestSize)
	expected := "Instructions changed (room revision 2). Read them with read_instructions.\nInstructions changed (#general revision 4). Read them with read_instructions."
	if plan.Err != nil || !strings.Contains(plan.Prompt.Text, expected) || plan.Batch.InstructionsThrough != 7 {
		t.Fatalf("instruction plan: %+v", plan)
	}
	cfg.MessageCount = 0
	plan = PlanLanding(summary, nil, EmptyDeliveryRecord(), cfg, landingTestSize)
	if plan.Err != nil || !strings.Contains(plan.Prompt.Text, "Instructions changed in 2 places. Read them with read_instructions.") {
		t.Fatalf("collapsed plan: %+v", plan)
	}
}

func TestLandingSeenNamesFollowInstantsWithDifferentFractionalPrecision(t *testing.T) {
	cfg := landingTestSettings()
	cfg.Members = append(cfg.Members, Member{ID: "earlier", DisplayName: "Earlier"}, Member{ID: "later", DisplayName: "Later"})
	msg := landingTestMessage(1)
	earlier, later := "2026-10-29T02:00:00Z", "2026-10-29T02:00:00.1Z"
	msg.ReadState = []messagewire.ReadState{{MemberID: "later", SeenAt: &later}, {MemberID: "earlier", SeenAt: &earlier}}
	plan := PlanLanding(LandingSummary{ThroughSequence: 1, Count: 1}, []Message{msg}, EmptyDeliveryRecord(), cfg, landingTestSize)
	if plan.Err != nil || !strings.Contains(plan.Prompt.Text, "Seen by Earlier, Later") {
		t.Fatalf("Seen chronology: %v %s", plan.Err, plan.Prompt.Text)
	}
}

func TestReplyFromLandingHeading(t *testing.T) {
	for _, owes := range []bool{false, true} {
		cfg := landingTestSettings()
		cfg.SelfMemberID = "reader"
		msg := landingTestMessage(1)
		deadline := "2026-10-11T12:00:00Z"
		msg.ReplyBy = &deadline
		raw := fmt.Sprintf(`[{"member_id":"reader","owes_reply":%t}]`, owes)
		if err := json.Unmarshal([]byte(raw), &msg.ReadState); err != nil {
			t.Fatal(err)
		}
		p := PlanLanding(LandingSummary{ThroughSequence: 1, Count: 1}, []Message{msg}, EmptyDeliveryRecord(), cfg, landingTestSize)
		if p.Err != nil {
			t.Fatal(p.Err)
		}
		if strings.Contains(p.Prompt.Text, "Reply by") != owes {
			t.Fatalf("owes=%t: %s", owes, p.Prompt.Text)
		}
	}
}
