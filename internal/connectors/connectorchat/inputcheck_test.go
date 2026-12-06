package connectorchat

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLocalInputCheck(t *testing.T) {
	for _, method := range []string{"history", "inbox", "question_batches", "worker_history"} {
		t.Run(method, func(t *testing.T) {
			extra := ""
			if method == "worker_history" {
				extra = `"member_id":"mem_test",`
			}
			for _, limit := range []string{"0", "101", "-1", "null", "1.5"} {
				err := validateOneCallInput(method, []byte(`{`+extra+`"limit":`+limit+`}`))
				if err == nil || !strings.Contains(err.Error(), "limit") {
					t.Errorf("limit %s: %v", limit, err)
				}
			}
			for _, suffix := range []string{"", `"limit":1`, `"limit":100`} {
				raw := `{` + strings.TrimSuffix(extra, ",")
				if extra != "" && suffix != "" {
					raw += ","
				}
				raw += suffix + `}`
				if err := validateOneCallInput(method, []byte(raw)); err != nil {
					t.Errorf("valid %s: %v", raw, err)
				}
			}
		})
	}
	good := `{"idempotency_key":"key","channel_id":"chn_test","recipient_member_ids":["mem_test"],"text":"hello","attachment_paths":[PATH]}`
	dir := t.TempDir()
	regular := filepath.Join(dir, "file")
	if err := os.WriteFile(regular, []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	withPath := func(path string) []byte {
		encoded, _ := json.Marshal(path)
		return []byte(strings.Replace(good, "PATH", string(encoded), 1))
	}
	for _, path := range []string{"relative", filepath.Join(dir, "missing"), dir} {
		if err := validateOneCallInput("send", withPath(path)); err == nil || !strings.Contains(err.Error(), "attachment") {
			t.Errorf("attachment %q: %v", path, err)
		}
	}
	if err := validateOneCallInput("send", withPath(regular)); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{`null`, `[]`, `{} {}`, `{"unexpected":true}`} {
		if err := validateOneCallInput("status", []byte(raw)); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
}
