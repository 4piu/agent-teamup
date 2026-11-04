package settings

import (
	"encoding/json"
	"testing"
)

func TestScaleDiskDefaultsAndSnapshot(t *testing.T) {
	defaults := Defaults()
	data, _ := json.Marshal(defaults)
	var fields map[string]int64
	_ = json.Unmarshal(data, &fields)
	for key, want := range map[string]int64{"log_max_bytes": 10485760, "log_keep": 3, "backup_keep": 5, "attachments_warn_bytes": 5368709120} {
		if fields[key] != want {
			t.Errorf("%s=%d want %d", key, fields[key], want)
		}
	}
	snap, _ := NewSnapshot(defaults)
	data, _ = json.Marshal(snap.Values)
	_ = json.Unmarshal(data, &fields)
	for _, key := range []string{"log_max_bytes", "log_keep", "backup_keep", "attachments_warn_bytes"} {
		if fields[key] == 0 {
			t.Errorf("bootstrap lacks %s", key)
		}
	}
}
