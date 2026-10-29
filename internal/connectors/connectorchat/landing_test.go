package connectorchat

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/messagewire"
)

func landingTestSettings() LandingSettings {
	return LandingSettings{MessageCount: 10, MessageBytes: 4096, BatchBytes: 49152,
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
	if p.Batch.Shown[0].ID != deliveryTestID("msg", 3) || p.Batch.Shown[8].ID != deliveryTestID("msg", 11) {
		t.Fatal(p.Batch.Shown)
	}
	if !strings.Contains(p.Prompt.Text, "2 earlier messages are waiting. Read them with the inbox tool.") {
		t.Fatal(p.Prompt.Text)
	}
}

func TestPlanLandingHeaderFormsAndUTF8Cut(t *testing.T) {
	for _, n := range []int{0, 1, 2} {
		cfg := landingTestSettings()
		cfg.MessageCount = n
		cfg.MessageBytes = 512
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
		if n > 0 && (!p.Batch.Shown[len(p.Batch.Shown)-1].Cut || !strings.Contains(p.Prompt.Text, strings.Repeat("界", 170)+"\n… Read the rest with the message tool: ")) {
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
	if p.CapacityDiagnostic != "Fake accepts at most 512 bytes per batch; batches are split to fit." {
		t.Fatal(p.CapacityDiagnostic)
	}
}

func TestLandingRebuildUsesStoredCutsAndLimits(t *testing.T) {
	cfg := landingTestSettings()
	cfg.MessageBytes = 512
	msg := landingTestMessage(1)
	msg.Content.Text = strings.Repeat("x", 800)
	p := PlanLanding(LandingSummary{ThroughSequence: 1, Count: 1}, []Message{msg}, EmptyDeliveryRecord(), cfg, landingTestSize)
	if p.Err != nil {
		t.Fatal(p.Err)
	}
	cfg.MessageBytes = 4096
	cfg.MessageCount = 0
	got, err := RebuildLanding(*p.Batch, []Message{msg}, cfg)
	if err != nil || got.Text != p.Prompt.Text {
		t.Fatalf("rebuild changed: %v\n%s\n%s", err, p.Prompt.Text, got.Text)
	}
}
