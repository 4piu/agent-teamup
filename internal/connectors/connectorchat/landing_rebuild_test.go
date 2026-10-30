package connectorchat

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/messagewire"
)

// Q-REBUILD/45a9548 reverses the old diagnostic's equality assertion:
// current presentation changes, while every stored field stays identical.
func TestRebuildUsesCurrentPresentationAndFreezesEveryStoredField(t *testing.T) {
	for _, collapsed := range []bool{false, true} {
		t.Run(map[bool]string{false: "sources", true: "collapsed"}[collapsed], func(t *testing.T) {
			cfg := landingTestSettings()
			cfg.MessageBytes = 512
			channel := deliveryTestID("chn", 3)
			cfg.ChannelNames = map[string]string{channel: "before"}
			cfg.Members = append(cfg.Members, Member{ID: "other", DisplayName: "Other"})
			msg := landingTestMessage(1)
			msg.ChannelID = channel
			msg.Content.Text = "@Other " + strings.Repeat("x", 900)
			wireName := "Other"
			msg.Mentions = []messagewire.Mention{{Start: 0, Length: 6, Kind: "member", ID: "other", Name: &wireName, State: "active"}}
			summary := LandingSummary{ThroughSequence: 1, Count: 2, Urgent: PrioritySummary{Count: 1}}
			summary.Instructions.ThroughSequence = 11
			summary.Instructions.Changed = []InstructionChange{{Source: "room", Revision: 2}, {Source: "channel", ChannelID: channel, Revision: 3}}
			plan := PlanLanding(summary, []Message{msg}, EmptyDeliveryRecord(), cfg, landingTestSize)
			if plan.Err != nil {
				t.Fatal(plan.Err)
			}
			if collapsed {
				plan.Batch.Instructions = nil
				plan.Batch.InstructionCount = 2
			}
			plan.Batch.Attempt = 3
			record := EmptyDeliveryRecord()
			record.Batch = plan.Batch
			before, err := EncodeDeliveryRecord(record)
			if err != nil {
				t.Fatal(err)
			}
			checkDeliverySchema(t, before)
			cfg.Members[0].DisplayName = "Renamed sender"
			cfg.Members[1].DisplayName = "Current reader"
			cfg.ChannelNames[channel] = "after"
			cfg.MessageCount = 0
			cfg.MessageBytes = 8192
			cfg.BatchBytes = 8192
			at := "2026-10-29T02:00:01Z"
			msg.ReadState = []messagewire.ReadState{{MemberID: "other", SeenAt: &at}}
			prompt, err := RebuildLandingAttempt(*plan.Batch, []Message{msg}, cfg, landingTestSize)
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{" · #after (" + channel + ") · Renamed sender (" + msg.SenderMemberID + ") · ", "Seen by Current reader", "@Current reader ", "… Read the rest with the message tool: ", plan.Batch.ID} {
				if !strings.Contains(prompt.Text, want) {
					t.Errorf("missing current presentation %q: %s", want, prompt.Text)
				}
			}
			if !plan.Batch.Shown[0].Cut || plan.Batch.MessageBytes != 512 {
				t.Fatal("stored cut/limits changed")
			}
			after, err := EncodeDeliveryRecord(record)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(before, after) {
				t.Fatalf("stored identity/rebuild fields changed\n%s\n%s", before, after)
			}
		})
	}
}

func TestRebuildOverflowUsesActualEncoderThenDropsOnlySeen(t *testing.T) {
	for _, tc := range []struct {
		name                            string
		stored, capacity                int64
		growName, wantSeen, wantRefused bool
		encodes                         int
	}{
		{name: "fits_with_seen", stored: 49152, capacity: 49152, wantSeen: true, encodes: 1},
		{name: "stored_limit", stored: -1, capacity: 49152, encodes: 2},
		{name: "route_capacity", stored: 49152, capacity: -1, encodes: 2},
		{name: "still_over_capacity", stored: 49152, capacity: -2, wantRefused: true, encodes: 2},
		{name: "name_growth_past_setting", stored: -1, capacity: 49152, growName: true, encodes: 2},
		{name: "name_growth_without_route_limit", stored: -1, capacity: 0, growName: true, encodes: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := landingTestSettings()
			cfg.Members = append(cfg.Members, Member{ID: "reader", DisplayName: strings.Repeat("r", 64)})
			msg := landingTestMessage(1)
			msg.Content.Text = strings.Repeat("x", 400)
			b := LandingBatch{ID: cfg.BatchID, Attempt: 1, Through: 1, InstructionsThrough: 7, Shown: []ShownMessage{{ID: msg.ID}}, MessageBytes: 512, BatchBytes: tc.stored}
			bare, err := RebuildLanding(b, []Message{msg}, cfg)
			if err != nil {
				t.Fatal(err)
			}
			nativeSize := func(p Prompt) int {
				data, _ := json.Marshal(map[string]any{"batch_id": p.BatchID, "prompt": p.Text, "request": "native"})
				return len(data) + 1
			}
			bareSize := int64(nativeSize(bare))
			if tc.stored == -1 {
				b.BatchBytes = bareSize + 1
			}
			cfg.RouteCapacity = tc.capacity
			if tc.capacity == -1 {
				cfg.RouteCapacity = bareSize + 1
			}
			if tc.capacity == -2 {
				cfg.RouteCapacity = bareSize - 1
			}
			if tc.growName {
				cfg.Members[0].DisplayName = strings.Repeat("n", 64)
			}
			at := "2026-10-29T02:00:01Z"
			msg.ReadState = []messagewire.ReadState{{MemberID: "reader", SeenAt: &at}}
			before, _ := json.Marshal(b)
			calls := 0
			prompt, err := RebuildLandingAttempt(b, []Message{msg}, cfg, func(p Prompt) int { calls++; return nativeSize(p) })
			after, _ := json.Marshal(b)
			if !bytes.Equal(before, after) {
				t.Fatal("overflow changed frozen batch")
			}
			if calls != tc.encodes {
				t.Fatalf("encoded %d times, want %d", calls, tc.encodes)
			}
			if tc.wantRefused {
				if !errors.Is(err, ErrLandingRouteCapacity) {
					t.Fatalf("not a DT37 refusal: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(prompt.Text, "Seen by") != tc.wantSeen {
				t.Fatal("Seen fallback", prompt.Text)
			}
			if !strings.Contains(prompt.Text, msg.Content.Text) || prompt.BatchID != b.ID {
				t.Fatal("fallback changed body/identity")
			}
			if tc.growName && int64(nativeSize(prompt)) <= b.BatchBytes {
				t.Fatal("fixture did not exceed stored setting after fallback")
			}
			if cfg.RouteCapacity > 0 && int64(nativeSize(prompt)) > cfg.RouteCapacity {
				t.Fatal("over-capacity attempt admitted")
			}
		})
	}
}
