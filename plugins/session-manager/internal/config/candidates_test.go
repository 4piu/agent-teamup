package config

import (
	"encoding/json"
	"testing"
	"time"
)

func TestCandidateSettings(t *testing.T) {
	base := baseDocument(t)
	for _, row := range []struct {
		body    string
		refresh time.Duration
		max     int
		valid   bool
	}{
		{`{}`, 10 * time.Minute, 200, true},
		{`{"candidate_refresh_ms":60000,"max_candidates":1}`, time.Minute, 1, true},
		{`{"candidate_refresh_ms":86400000,"max_candidates":200}`, 24 * time.Hour, 200, true},
		{`{"candidate_refresh_ms":59999}`, 0, 0, false},
		{`{"candidate_refresh_ms":86400001}`, 0, 0, false},
		{`{"max_candidates":0}`, 0, 0, false},
		{`{"max_candidates":201}`, 0, 0, false},
		{`{"max_candidates":50.5}`, 0, 0, false},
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
		refresh, _ := doc.CandidateRefresh()
		max, _ := doc.MaxCandidates()
		if refresh != row.refresh || max != row.max {
			t.Fatalf("%s: refresh=%s max=%d; want %s %d", row.body, refresh, max, row.refresh, row.max)
		}
	}
}
