package connectorchat

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func wholeMessage(i, size int) Message {
	m := landingTestMessage(i)
	m.Content.Text = strings.Repeat("a", size)
	return m
}

// LANDWHOLE A-1 (L-1, L-2): the planner measures the whole request against the
// route's capacity alone, newest first, and never cuts a body.
func TestPlanLandingShowsWholeBodiesUpToTheRoutesCapacity(t *testing.T) {
	const (
		claudeCapacity  = 327680
		codexCapacity   = 131071
		copilotCapacity = 196608
		managedCapacity = 524288
	)
	for _, tc := range []struct {
		name      string
		capacity  int64
		sizes     []int // oldest first
		wantShown int   // the newest this many are shown whole
	}{
		{"one 16 KiB message, Claude", claudeCapacity, []int{16384}, 1},
		{"one 16 KiB message, Codex", codexCapacity, []int{16384}, 1},
		{"ten 16 000-byte messages, Claude", claudeCapacity, repeatSize(16000, 10), 10},
		{"ten 16 000-byte messages, managed", managedCapacity, repeatSize(16000, 10), 10},
		{"ten 16 000-byte messages, Codex", codexCapacity, repeatSize(16000, 10), 8},
		{"200 000-byte message, Codex", codexCapacity, []int{200000}, 0},
		{"200 000-byte message, Copilot", copilotCapacity, []int{200000}, 0},
		{"200 000-byte message, managed", managedCapacity, []int{200000}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := landingTestSettings()
			cfg.RouteCapacity = tc.capacity
			var newest []Message
			for i := len(tc.sizes); i >= 1; i-- {
				newest = append(newest, wholeMessage(i, tc.sizes[i-1]))
			}
			summary := LandingSummary{ThroughSequence: int64(len(tc.sizes)), Count: int64(len(tc.sizes))}
			plan := PlanLanding(summary, newest, EmptyDeliveryRecord(), cfg, landingTestSize)
			if plan.Err != nil || plan.Batch == nil {
				t.Fatalf("plan: %+v", plan)
			}
			if len(plan.Batch.Shown) != tc.wantShown {
				t.Fatalf("shown %d, want %d (K=%d)", len(plan.Batch.Shown), tc.wantShown, plan.Batch.K)
			}
			if want := int64(len(tc.sizes) - tc.wantShown); plan.Batch.K != want {
				t.Fatalf("counted %d, want %d", plan.Batch.K, want)
			}
			if n := int64(landingTestSize(plan.Prompt)); n > tc.capacity {
				t.Fatalf("request %d bytes over capacity %d", n, tc.capacity)
			}
			// Every shown body is whole; the newest are the ones shown, in order.
			for i, id := range plan.Batch.Shown {
				index := len(tc.sizes) - tc.wantShown + i + 1
				if id != deliveryTestID("msg", index) {
					t.Fatalf("shown[%d] = %s, want message %d", i, id, index)
				}
				if !strings.Contains(plan.Prompt.Text, strings.Repeat("a", tc.sizes[index-1])+"\n") && !strings.HasSuffix(plan.Prompt.Text, strings.Repeat("a", tc.sizes[index-1])) {
					t.Fatalf("message %d is not whole", index)
				}
			}
			if strings.Contains(plan.Prompt.Text, "Read the rest") {
				t.Fatal("a cut pointer line remains")
			}
			if tc.wantShown == 0 && !strings.Contains(plan.Prompt.Text, "1 new message is waiting.") {
				t.Fatalf("a landing that shows nothing is a count: %q", plan.Prompt.Text)
			}
		})
	}
}

func repeatSize(size, n int) []int {
	out := make([]int, n)
	for i := range out {
		out[i] = size
	}
	return out
}

// L-2: a header, instruction lines and count line that alone exceed the
// capacity fail the plan; a zero capacity is no longer a value.
func TestPlanLandingNeedsAPositiveCapacity(t *testing.T) {
	cfg := landingTestSettings()
	cfg.RouteCapacity = 0
	plan := PlanLanding(LandingSummary{ThroughSequence: 1, Count: 1}, []Message{landingTestMessage(1)}, EmptyDeliveryRecord(), cfg, landingTestSize)
	if plan.Err == nil {
		t.Fatalf("a zero capacity was accepted: %+v", plan)
	}
	cfg.RouteCapacity = 10
	plan = PlanLanding(LandingSummary{ThroughSequence: 1, Count: 1}, []Message{landingTestMessage(1)}, EmptyDeliveryRecord(), cfg, landingTestSize)
	if plan.Err == nil {
		t.Fatalf("metadata over capacity was accepted: %+v", plan)
	}
}

// L-6: a stored batch carries message IDs and nothing about cuts or byte
// settings; the retired shapes do not decode.
func TestDeliveryRecordShownIsAnArrayOfIDs(t *testing.T) {
	r := EmptyDeliveryRecord()
	r.Batch = &LandingBatch{ID: deliveryTestID("bat", 1), Attempt: 1, Through: 3, Shown: []string{deliveryTestID("msg", 2), deliveryTestID("msg", 3)}, K: 1}
	body, err := EncodeDeliveryRecord(r)
	if err != nil {
		t.Fatal(err)
	}
	checkDeliverySchema(t, body)
	if !strings.Contains(string(body), `"shown":["`+deliveryTestID("msg", 2)+`","`+deliveryTestID("msg", 3)+`"]`) || strings.Contains(string(body), `"mb"`) || strings.Contains(string(body), `"bb"`) {
		t.Fatalf("record = %s", body)
	}
	got, err := DecodeDeliveryRecord(body)
	if err != nil || len(got.Batch.Shown) != 2 || got.Batch.Shown[1] != deliveryTestID("msg", 3) {
		t.Fatalf("decode = %+v, %v", got, err)
	}
	for name, mutate := range map[string]func(string) string{
		"byte settings": func(s string) string { return strings.Replace(s, `"k":1`, `"k":1,"mb":512,"bb":8192`, 1) },
		"cut items": func(s string) string {
			return strings.Replace(s, `"`+deliveryTestID("msg", 2)+`"`, `{"id":"`+deliveryTestID("msg", 2)+`","cut":false}`, 1)
		},
		"duplicate IDs": func(s string) string {
			return strings.Replace(s, deliveryTestID("msg", 3), deliveryTestID("msg", 2), 1)
		},
	} {
		if _, err := DecodeDeliveryRecord([]byte(mutate(string(body)))); err == nil {
			t.Errorf("%s decoded", name)
		}
	}
}

// firstDuplicateKey walks a JSON document and names the first object that
// repeats a key; Go's decoder keeps the last definition and would hide it.
func firstDuplicateKey(data []byte) (string, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	var walk func() (string, error)
	walk = func() (string, error) {
		token, err := decoder.Token()
		if err != nil {
			return "", err
		}
		delim, ok := token.(json.Delim)
		if !ok {
			return "", nil
		}
		switch delim {
		case '{':
			seen := map[string]bool{}
			for decoder.More() {
				keyToken, err := decoder.Token()
				if err != nil {
					return "", err
				}
				key := keyToken.(string)
				if seen[key] {
					return key, nil
				}
				seen[key] = true
				if dup, err := walk(); dup != "" || err != nil {
					return dup, err
				}
			}
		case '[':
			for decoder.More() {
				if dup, err := walk(); dup != "" || err != nil {
					return dup, err
				}
			}
		}
		_, err = decoder.Token()
		return "", err
	}
	return walk()
}

// L-6: the record schema is one complete definition, with no repeated key and
// no leftover of the retired {id, cut} item or byte settings.
func TestDeliveryRecordSchemaHasNoDuplicateKeysOrRetiredShapes(t *testing.T) {
	body, err := os.ReadFile("testdata/delivery_record.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	if key, err := firstDuplicateKey(body); err != nil || key != "" {
		t.Fatalf("duplicate key %q in the record schema (%v)", key, err)
	}
	if key, _ := firstDuplicateKey([]byte(`{"a":{"b":1,"b":2}}`)); key != "b" {
		t.Fatalf("the duplicate-key check missed a repeated key: %q", key)
	}
	for _, retired := range []string{`"cut"`, `"mb"`, `"bb"`, `"$defs/shown"`} {
		if strings.Contains(string(body), retired) {
			t.Errorf("the schema still carries %s", retired)
		}
	}
}
