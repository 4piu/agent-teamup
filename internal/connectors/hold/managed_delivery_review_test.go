package hold

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

func TestManagedDeliverySubmitCorrelatesAndClassifiesReceipts(t *testing.T) {
	for _, retained := range []bool{false, true} {
		for _, tc := range []struct {
			name string
			edit func(*managedFrame)
			want localroom.DeliveryOutcome
		}{
			{"accepted", func(*managedFrame) {}, localroom.DeliveryAccepted},
			{"failed", func(f *managedFrame) {
				f.Outcome, f.StopReason, f.Code, f.Summary = "failed", "", "refused", "not accepted"
			}, localroom.DeliveryRefused},
			{"unknown", func(f *managedFrame) {
				f.Outcome, f.StopReason, f.Code, f.Summary = "outcome_unknown", "", "lost", "no receipt"
			}, localroom.DeliveryUncertain},
			{"mismatched input", func(f *managedFrame) { f.InputID += "wrong" }, localroom.DeliveryUncertain},
			{"mismatched request", func(f *managedFrame) { f.ID++ }, localroom.DeliveryUncertain},
			{"invalid receipt", func(f *managedFrame) { f.StopReason = "" }, localroom.DeliveryUncertain},
		} {
			name := "managed/"
			if retained {
				name = "byoc/"
			}
			t.Run(name+tc.name, func(t *testing.T) {
				pump, _, body := managedPortFixture(t, "idle")
				if retained {
					pump.stream.retained = map[uint64]string{}
					pump.stream.kinds = map[string]string{"fixture/prompt": "terminal_prompt"}
				}
				pump.stream.encode = func(frame managedFrame) error {
					if err := json.NewEncoder(body).Encode(frame); err != nil {
						return err
					}
					receipt := managedFrame{ID: frame.ID, InputID: frame.InputID, Outcome: "succeeded", StopReason: "end_turn"}
					tc.edit(&receipt)
					go pump.stream.resolve(receipt)
					return nil
				}
				ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
				defer cancel()
				result := pump.Submit(ctx, managedPortPrompt(t), false)
				if result.Outcome != tc.want || body.Len() == 0 {
					t.Fatalf("result=%+v body=%q", result, body.String())
				}
				if retained && (strings.HasPrefix(tc.name, "mismatched") || tc.name == "invalid receipt") && !pump.stream.busy() {
					t.Fatal("invalid receipt settled retained native call")
				}
			})
		}
	}
}

func TestManagedDeliveryDistinctBatchesUseDistinctNativeInputIDs(t *testing.T) {
	pump, _, body := managedPortFixture(t, "idle")
	for i := 0; i < 2; i++ {
		prompt := managedPortPrompt(t)
		pump.EncodedSize(prompt)
		if got := pump.Submit(context.Background(), prompt, false); got.Outcome != localroom.DeliveryAccepted {
			t.Fatal(got)
		}
	}
	lines := bytes.Split(bytes.TrimSpace(body.Bytes()), []byte("\n"))
	if len(lines) != 2 {
		t.Fatal(body.String())
	}
	var frames [2]managedFrame
	for i := range frames {
		if err := json.Unmarshal(lines[i], &frames[i]); err != nil {
			t.Fatal(err)
		}
	}
	if frames[0].InputID == frames[1].InputID || !strings.HasPrefix(frames[0].InputID, "inp_") || !strings.HasPrefix(frames[1].InputID, "inp_") {
		t.Fatal("native identity reused across batches", frames)
	}
}

func TestManagedDeliveryRefusesFailuresBeforeAnyWrite(t *testing.T) {
	for _, mode := range []string{"reservation", "canceled"} {
		t.Run(mode, func(t *testing.T) {
			pump, _, body := managedPortFixture(t, "idle")
			prompt := managedPortPrompt(t)
			pump.EncodedSize(prompt)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if mode == "reservation" {
				pump.stream.nextID++
			} else {
				cancel()
			}
			got := pump.Submit(ctx, prompt, false)
			if got.Outcome != localroom.DeliveryRefused || got.Err == nil || body.Len() != 0 {
				t.Fatalf("got=%+v wrote=%d", got, body.Len())
			}
		})
	}
}

func TestManagedDeliveryWriteFailureRemainsUncertain(t *testing.T) {
	pump, _, body := managedPortFixture(t, "idle")
	pump.stream.encode = func(frame managedFrame) error {
		_ = json.NewEncoder(body).Encode(frame)
		return errors.New("write may have reached native intake")
	}
	if got := pump.Submit(context.Background(), managedPortPrompt(t), false); got.Outcome != localroom.DeliveryUncertain || body.Len() == 0 {
		t.Fatal(got)
	}
}
