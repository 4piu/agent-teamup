package config

import (
	"encoding/json"
	"testing"
)

func TestRejectMovedLimitRetryInterval(t *testing.T) {
	if _, err := (Document{}).WithSections(nil, json.RawMessage(`{"limit_retry_interval_ms":60000}`)); err == nil {
		t.Fatal("accepted the room setting in plugin configuration")
	}
}
