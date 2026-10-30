package copilot

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

func TestOwnDeliveryPortReceipts(t *testing.T) {
	for _, outcome := range []string{"accepted", "refused"} {
		t.Run(outcome, func(t *testing.T) {
			var port *ownDeliveryPort
			prompt := connectorchat.Prompt{BatchID: "bat_current", Text: "Teamup mail: full body 日本語"}
			reason := "native rejection"
			port = newOwnDeliveryPort(func(land landPayload) error {
				if land.BatchID != prompt.BatchID || land.Prompt != prompt.Text {
					t.Errorf("landing = %+v", land)
				}
				port.observe(landResult{BatchID: "bat_old", Outcome: "accepted"})
				result := landResult{BatchID: prompt.BatchID, Outcome: outcome}
				if outcome == "refused" {
					result.Reason = &reason
				}
				port.observe(result)
				return nil
			})
			if port.Name() != "Copilot" || port.Capacity() != 196608 || port.EncodedSize(prompt) != len(prompt.Text) ||
				port.ReplayMode() != localroom.ReplayNewID || port.State() != (localroom.DeliveryAppState{}) {
				t.Fatal("port does not match frozen interface")
			}
			got := port.Submit(context.Background(), prompt, true)
			if string(got.Outcome) != outcome {
				t.Fatalf("outcome = %+v", got)
			}
			if outcome == "refused" && (got.Err == nil || got.Err.Error() != "Copilot didn't accept the mail: native rejection.") {
				t.Fatalf("refusal = %+v", got)
			}
			if got := port.Lookup(context.Background(), connectorchat.LandingBatch{}); got.Outcome != localroom.DeliveryUncertain {
				t.Fatalf("lookup = %+v", got)
			}
		})
	}
}

func TestOwnDeliveryPortUncertaintyAndLateReceipts(t *testing.T) {
	for _, mode := range []string{"not_ready", "write_error", "timeout", "close", "canceled"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			entered := make(chan struct{})
			send := func(landPayload) error { close(entered); return nil }
			if mode == "not_ready" {
				send = nil
			}
			if mode == "write_error" {
				send = func(landPayload) error { return errors.New("closed pipe") }
			}
			if mode == "canceled" {
				cancel()
				send = func(landPayload) error { t.Error("sent after cancellation"); return nil }
			}
			port := newOwnDeliveryPort(send)
			port.receiptTimeout = 10 * time.Millisecond
			if mode == "close" {
				port.receiptTimeout = time.Second
				go func() { <-entered; cancel() }()
			}
			got := port.Submit(ctx, connectorchat.Prompt{BatchID: "bat_old", Text: "body"}, false)
			if got.Outcome != localroom.DeliveryUncertain {
				t.Fatalf("%s = %+v", mode, got)
			}
			// A late old receipt cannot complete the next batch.
			port.send = func(landPayload) error { port.observe(landResult{BatchID: "bat_old", Outcome: "accepted"}); return nil }
			got = port.Submit(context.Background(), connectorchat.Prompt{BatchID: "bat_new", Text: "body"}, false)
			if got.Outcome != localroom.DeliveryUncertain {
				t.Fatalf("old receipt completed new batch: %+v", got)
			}
		})
	}
}

func TestOwnLandResultValidation(t *testing.T) {
	reason := ""
	long := strings.Repeat("é", 257)
	for _, result := range []landResult{
		{Outcome: "accepted"}, {BatchID: "bat_1", Outcome: "other"},
		{BatchID: "bat_1", Outcome: "accepted", Reason: &reason},
		{BatchID: "bat_1", Outcome: "refused"}, {BatchID: "bat_1", Outcome: "refused", Reason: &long},
	} {
		if result.validate() == nil {
			t.Fatalf("accepted invalid receipt: %+v", result)
		}
	}
}

func TestCopilotStatusPresentsRecentProblemsOnlyOnStatus(t *testing.T) {
	owner := ownerFixture(t)
	room, _, _ := ownerRoom(t, owner.ctx)
	owner.factory = func(context.Context, context.Context) (*copilotRoom, error) { return room, nil }
	room.LogDiagnostic("Copilot didn't accept the mail: native rejection.")
	status := ownerCall(t, owner, "chat.status", instructionPayload("chat.status")).(string)
	if !strings.Contains(status, "Recent problems:\n") || !strings.Contains(status, "Copilot didn't accept the mail: native rejection.") {
		t.Fatalf("status = %s", status)
	}
	other := ownerCall(t, owner, "chat.send", instructionPayload("chat.send")).(string)
	if strings.Contains(other, "Recent problems:") {
		t.Fatalf("ordinary result has diagnostics: %s", other)
	}
}

func TestOwnLandResultStrictFields(t *testing.T) {
	for _, raw := range []string{
		`{"batch_id":"bat_1","outcome":"accepted","reason":null}`,
		`{"batch_id":"bat_1","outcome":"accepted","native_message_id":"native"}`,
		`{"batch_id":"bat_1","outcome":"refused","reason":null}`,
		`{"outcome":"accepted"}`,
	} {
		if _, err := decodeLandResult([]byte(raw)); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
}
