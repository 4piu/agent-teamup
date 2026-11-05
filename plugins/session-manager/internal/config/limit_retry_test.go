package config

import (
	"encoding/json"
	"testing"
)

func TestLimitRetrySettingAdmission(t *testing.T) {
	for _, tc := range []struct {
		raw string
		ok  bool
	}{
		{`{}`, true}, {`{"limit_retry_interval_ms":60000}`, true}, {`{"limit_retry_interval_ms":86400000}`, true},
		{`{"limit_retry_interval_ms":59999}`, false}, {`{"limit_retry_interval_ms":86400001}`, false}, {`{"limit_retry_interval_ms":1.5}`, false},
	} {
		_, err := (Document{}).WithSections(nil, json.RawMessage(tc.raw))
		if (err == nil) != tc.ok {
			t.Errorf("%s: %v", tc.raw, err)
		}
	}
}
