package connectorchat

import (
	"fmt"
	"strings"
	"testing"
)

func TestLandingHeadingReplyIDs(t *testing.T) {
	for _, channel := range []struct{ name, want string }{
		{"general", "#general (channel)"},
		{"", "#channel"},
		{"\n\t", "#channel"},
		{"two\nlines", "#two lines (channel)"},
	} {
		for _, sender := range []struct{ name, want string }{
			{"Sender", "Sender (sender)"},
			{"", "sender"},
			{"Two\nLines", "Two Lines (sender)"},
		} {
			t.Run(channel.want+"/"+sender.want, func(t *testing.T) {
				cfg := landingTestSettings()
				cfg.ChannelNames["channel"] = channel.name
				cfg.Members[0].DisplayName = sender.name
				msg := landingTestMessage(1)
				plan := PlanLanding(LandingSummary{ThroughSequence: 1, Count: 1}, []Message{msg}, EmptyDeliveryRecord(), cfg, landingTestSize)
				if plan.Err != nil {
					t.Fatal(plan.Err)
				}
				want := fmt.Sprintf("— %s · %s · %s · 02:00\nbody1", msg.ID, channel.want, sender.want)
				if !strings.HasSuffix(plan.Prompt.Text, want) {
					t.Fatalf("heading: %q, want suffix %q", plan.Prompt.Text, want)
				}
			})
		}
	}
}

func TestLandingHeadingIDsCountTowardBatchFit(t *testing.T) {
	cfg := landingTestSettings()
	cfg.MessageBytes = 512
	msg := landingTestMessage(1)
	msg.Content.Text = strings.Repeat("x", 600)
	want := fmt.Sprintf("Teamup mail: 1 message · batch %s\n\n— %s · #general (channel) · Sender (sender) · 02:00\n%s\n… Read the rest with the message tool: %s", cfg.BatchID, msg.ID, strings.Repeat("x", 512), msg.ID)
	for _, delta := range []int{0, -1} {
		cfg.BatchBytes = int64(landingTestSize(Prompt{Text: want}) + delta)
		plan := PlanLanding(LandingSummary{ThroughSequence: 1, Count: 1}, []Message{msg}, EmptyDeliveryRecord(), cfg, landingTestSize)
		if plan.Err != nil || plan.Batch == nil {
			t.Fatalf("plan: %+v", plan)
		}
		if delta == 0 {
			if len(plan.Batch.Shown) != 1 || !plan.Batch.Shown[0].Cut || plan.Prompt.Text != want {
				t.Fatalf("exact fit changed body cut or heading: %+v %q", plan.Batch, plan.Prompt.Text)
			}
		} else if len(plan.Batch.Shown) != 0 || plan.Batch.K != 1 || !strings.Contains(plan.Prompt.Text, "1 new message is waiting.") {
			t.Fatalf("over-budget item admitted: %+v %q", plan.Batch, plan.Prompt.Text)
		}
	}
}

func TestLandingHeadingPrivateAndSystemSender(t *testing.T) {
	for _, private := range []bool{false, true} {
		for _, named := range []bool{false, true} {
			for _, label := range []string{"", "Teamup"} {
				t.Run(fmt.Sprintf("private=%t/named=%t/label=%s", private, named, label), func(t *testing.T) {
					cfg := landingTestSettings()
					cfg.PrivateMailChannels = map[string]bool{"channel": private}
					if !named {
						cfg.Members = nil
					}
					msg := landingTestMessage(1)
					msg.SenderLabel = label
					where, who := "#general (channel)", "sender"
					if private {
						where = "private"
					}
					if named {
						who = "Sender (sender)"
					}
					if label != "" {
						who = label
					}
					plan := PlanLanding(LandingSummary{ThroughSequence: 1, Count: 1}, []Message{msg}, EmptyDeliveryRecord(), cfg, landingTestSize)
					want := fmt.Sprintf("— %s · %s · %s · 02:00\nbody1", msg.ID, where, who)
					if plan.Err != nil || !strings.HasSuffix(plan.Prompt.Text, want) {
						t.Fatalf("heading: %q, error %v; want suffix %q", plan.Prompt.Text, plan.Err, want)
					}
				})
			}
		}
	}
}
