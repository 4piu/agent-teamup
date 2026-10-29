package config

import (
	"encoding/json"
	"testing"
	"time"
)

// R-25: this is a visible live setting, with inclusive bounds and no zero alias.
func TestRecoveryWarningSetting(t *testing.T) {
	base := baseDocument(t)
	for _, row := range []struct {
		body  string
		want  time.Duration
		valid bool
	}{
		{`{}`, 60 * time.Second, true},
		{`{"recovery_warning_ms":5000}`, 5 * time.Second, true},
		{`{"recovery_warning_ms":3600000}`, time.Hour, true},
		{`{"recovery_warning_ms":0}`, 0, false},
		{`{"recovery_warning_ms":4999}`, 0, false},
		{`{"recovery_warning_ms":3600001}`, 0, false},
		{`{"recovery_warning_ms":-1}`, 0, false},
		{`{"recovery_warning_ms":5.5}`, 0, false},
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
		got, err := doc.RecoveryWarning()
		if err != nil || got != row.want {
			t.Fatalf("%s: got %v %v", row.body, got, err)
		}
	}
	first, err := base.WithSections(nil, json.RawMessage(`{"recovery_warning_ms":5000}`))
	if err != nil {
		t.Fatal(err)
	}
	second, err := first.WithSections(nil, json.RawMessage(`{"recovery_warning_ms":9000}`))
	if err != nil {
		t.Fatal(err)
	}
	before, _ := first.RecoveryWarning()
	after, _ := second.RecoveryWarning()
	if before != 5*time.Second || after != 9*time.Second {
		t.Fatal("live replacement changed the prior document")
	}
}
