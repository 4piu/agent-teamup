package opencode

import (
	"encoding/json"
	"slices"
	"testing"
	"time"
)

func TestOpenCodeQuotaSignal(t *testing.T) {
	at := time.Now().UTC()
	for _, tc := range []struct {
		frame          string
		limit, success bool
		reset          time.Duration
	}{
		{`{"kind":"provider.quota","retry_after_ms":45000}`, true, false, 45 * time.Second},
		{`{"kind":"provider.quota"}`, true, false, 0},
		{`{"kind":"idle"}`, false, false, 0},
		{`{"kind":"succeeded"}`, false, true, 0},
	} {
		status, o, err := decodeSignal("ses_root", at, json.RawMessage(tc.frame))
		if err != nil || status.Status != "idle" || (o.Source == "opencode") != tc.limit || o.Succeeded != tc.success {
			t.Fatalf("%s => status=%+v observation=%+v error=%v", tc.frame, status, o, err)
		}
		if tc.reset == 0 && o.ResetsAt != nil || tc.reset != 0 && (o.ResetsAt == nil || o.ResetsAt.Sub(at) != tc.reset) {
			t.Fatalf("%s yielded wrong reset: %v", tc.frame, o.ResetsAt)
		}
	}
}

func TestOpenCodeQuotaInboxEvidence(t *testing.T) {
	const id = "msg_00000000000000000000000004"
	_, ended, err := decodeSignal("ses_root", time.Now(), json.RawMessage(`{"kind":"succeeded","taken":["`+id+`"]}`))
	if err != nil || !slices.Equal(ended.Taken, []string{id}) {
		t.Fatalf("success evidence: %+v, %v", ended, err)
	}
	_, failed, err := decodeSignal("ses_root", time.Now(), json.RawMessage(`{"kind":"provider.quota","waiting":["`+id+`"]}`))
	if err != nil || !slices.Equal(failed.Waiting, []string{id}) {
		t.Fatalf("waiting evidence: %+v, %v", failed, err)
	}
	_, unrelated, err := decodeSignal("ses_root", time.Now(), json.RawMessage(`{"kind":"succeeded","taken":[]}`))
	if err != nil || unrelated.Taken == nil || len(unrelated.Taken) != 0 {
		t.Fatalf("unrelated successful turn: %+v, %v", unrelated, err)
	}
	for _, payload := range []string{
		`{"kind":"idle","taken":[]}`,
		`{"kind":"provider.quota","waiting":["invalid"]}`,
	} {
		if _, _, err := decodeSignal("ses_root", time.Now(), json.RawMessage(payload)); err == nil {
			t.Fatalf("accepted invalid inbox evidence %s", payload)
		}
	}
}
