package opencode

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

func TestOpenCodeOwnDeliveryPortFramesAndOutcomes(t *testing.T) {
	for _, busy := range []bool{false, true} {
		for _, urgent := range []bool{false, true} {
			owner, _ := newOwnerFixture(t, true)
			owner.nativeBusy = busy
			owner.onLand = func(land mailLandEvent) error {
				want := "queue"
				if busy && urgent {
					want = "steer"
				}
				if land.BatchID != "bat_00000000000000000000000004" || land.Prompt != "private formatted mail" || land.Delivery != want {
					t.Fatalf("landing = %+v", land)
				}
				return owner.landResult(json.RawMessage(`{"batch_id":"bat_00000000000000000000000004","outcome":"accepted"}`))
			}
			if got := owner.port.Submit(context.Background(), connectorchat.Prompt{BatchID: "bat_00000000000000000000000004", Text: "private formatted mail"}, urgent); got.Outcome != localroom.DeliveryAccepted {
				t.Fatalf("outcome = %+v", got)
			}
			if owner.port.State().Busy || owner.port.Capacity() != 1048576 {
				t.Fatal("native queue gated, or capacity not the measured 1 MiB floor")
			}
			owner.onLand = func(land mailLandEvent) error {
				return owner.landResult(json.RawMessage(`{"batch_id":"bat_00000000000000000000000004","outcome":"refused","reason":"native rejection"}`))
			}
			got := owner.port.Submit(context.Background(), connectorchat.Prompt{BatchID: "bat_00000000000000000000000004", Text: "mail"}, urgent)
			if got.Outcome != localroom.DeliveryRefused || got.Err == nil || got.Err.Error() != "OpenCode didn't accept the mail: native rejection." {
				t.Fatalf("refusal = %+v", got)
			}
		}
	}
}

func TestOpenCodeOwnDeliveryPortUncertainAndResultValidation(t *testing.T) {
	owner, _ := newOwnerFixture(t, true)
	owner.onLand = func(mailLandEvent) error { return nil }
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	got := owner.port.Submit(ctx, connectorchat.Prompt{BatchID: "bat_00000000000000000000000004", Text: "mail"}, false)
	if got.Outcome != localroom.DeliveryUncertain || landResultTimeout != 35*time.Second {
		t.Fatalf("uncertain = %+v, timeout = %s", got, landResultTimeout)
	}
	for _, payload := range []string{
		`{"batch_id":"bat_00000000000000000000000004","outcome":"accepted","reason":"extra"}`,
		`{"batch_id":"bat_00000000000000000000000004","outcome":"accepted","reason":null}`,
		`{"batch_id":"bat_00000000000000000000000004","outcome":"refused","reason":null}`,
		`{"batch_id":"bat_00000000000000000000000004","outcome":"refused"}`,
		`{"batch_id":"bat_00000000000000000000000004","outcome":"uncertain"}`,
		`{"batch_id":"invalid","outcome":"accepted"}`,
		`{"batch_id":"bat_00000000000000000000000004","outcome":"refused","reason":"` + strings.Repeat("x", 513) + `"}`,
	} {
		if err := owner.landResult(json.RawMessage(payload)); err == nil {
			t.Fatalf("invalid result accepted: %s", payload)
		}
	}
	// A late valid result for a completed/cancelled attempt is harmless.
	if err := owner.landResult(json.RawMessage(`{"batch_id":"bat_00000000000000000000000004","outcome":"accepted"}`)); err != nil {
		t.Fatal(err)
	}
}
