package config

import (
	"encoding/json"
	"testing"
	"time"
)

// system/host.md §2: inclusive bounds, no zero alias, and replacement applies
// to the next start while a previous immutable document retains its value.
func TestWorkerStartTimeoutSetting(t *testing.T) {
	base := baseDocument(t)
	for _, row := range []struct {
		body  string
		want  time.Duration
		valid bool
	}{
		{`{}`, 120 * time.Second, true},
		{`{"worker_start_timeout_ms":10000}`, 10 * time.Second, true},
		{`{"worker_start_timeout_ms":900000}`, 15 * time.Minute, true},
		{`{"worker_start_timeout_ms":10001}`, 10001 * time.Millisecond, true},
		{`{"worker_start_timeout_ms":0}`, 0, false},
		{`{"worker_start_timeout_ms":9999}`, 0, false},
		{`{"worker_start_timeout_ms":900001}`, 0, false},
		{`{"worker_start_timeout_ms":-1}`, 0, false},
		{`{"worker_start_timeout_ms":10000.5}`, 0, false},
	} {
		doc, err := base.WithSections(nil, json.RawMessage(row.body))
		if !row.valid {
			if err == nil {
				t.Fatalf("invalid setting accepted: %s", row.body)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v", row.body, err)
		}
		got, err := doc.WorkerStartTimeout()
		if err != nil || got != row.want {
			t.Fatalf("%s: timeout=%s error=%v; want %s", row.body, got, err, row.want)
		}
	}
	first, err := base.WithSections(nil, json.RawMessage(`{"worker_start_timeout_ms":10000}`))
	if err != nil {
		t.Fatal(err)
	}
	second, err := first.WithSections(nil, json.RawMessage(`{"worker_start_timeout_ms":20000}`))
	if err != nil {
		t.Fatal(err)
	}
	one, _ := first.WorkerStartTimeout()
	two, _ := second.WorkerStartTimeout()
	if one != 10*time.Second || two != 20*time.Second {
		t.Fatal("replacement mutated the previous document")
	}
	reset, err := second.WithSections(nil, json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if value, err := reset.WorkerStartTimeout(); err != nil || value != 120*time.Second {
		t.Fatalf("omitted setting did not reset: %s %v", value, err)
	}
}
