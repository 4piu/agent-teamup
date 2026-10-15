package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestChatMentionsBackfillArguments(t *testing.T) {
	for _, invalid := range [][]string{
		{"mentions-backfill", "--dry-run"},
		{"mentions-backfill", "--mapping", "m.json"},
		{"mentions-backfill", "--mapping", "m.json", "--dry-run", "--apply"},
		{"mentions-backfill", "--mapping", "m.json", "--apply", "--through-sequence", "3"},
		{"mentions-backfill", "--mapping", "m.json", "--dry-run", "--digest", "d"},
		{"mentions-backfill", "--mapping", "m.json", "--apply", "--through-sequence", "3", "--digest", "d", "--idempotency-key", "bad key"},
	} {
		if _, err := parseChat(invalid); err == nil {
			t.Errorf("accepted %v", invalid)
		}
	}
	for _, valid := range [][]string{
		{"mentions-backfill", "--mapping", "m.json", "--dry-run"},
		{"mentions-backfill", "--mapping", "m.json", "--dry-run", "--through-sequence", "9"},
		{"mentions-backfill", "--mapping", "m.json", "--apply", "--through-sequence", "9", "--digest", "d"},
	} {
		if _, err := parseChat(valid); err != nil {
			t.Errorf("refused %v: %v", valid, err)
		}
	}
}

// A dry run pages with the first page's cutoff and digest, restarts from
// page one when the set changed, and completes only after every page.
func TestChatMentionsBackfillDryRunPagesAndRestarts(t *testing.T) {
	mapping := filepath.Join(t.TempDir(), "mapping.json")
	if err := os.WriteFile(mapping, []byte(`[{"id":"current","current_names":true}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	item := func(id string) string {
		return `{"kind":"candidate","message_id":"` + id + `","accepted_sequence":1,"start":0,"length":7,"text":"@Hooman","rule_id":"current","target_id":"mem_h","competing":null}`
	}
	var bodies []map[string]any
	client := &chatAPIClient{http: &http.Client{Transport: chatTestTransport(func(request *http.Request) (*http.Response, error) {
		var body map[string]any
		data, _ := io.ReadAll(request.Body)
		_ = json.Unmarshal(data, &body)
		bodies = append(bodies, body)
		switch len(bodies) {
		case 1, 3: // first pages
			return chatTestResponse(`{"through_sequence":9,"digest":"d1","totals":{"candidates":2,"unmatched":0,"ambiguous":0},"items":[` + item("msg_a") + `],"next_cursor":"c1"}`), nil
		case 2: // the set changed between pages
			return &http.Response{StatusCode: http.StatusConflict, Header: http.Header{"Content-Type": {"application/json"}},
				Body: io.NopCloser(strings.NewReader(`{"error":{"code":"backfill_preview_changed","message":"changed"}}`))}, nil
		default:
			return chatTestResponse(`{"through_sequence":9,"digest":"d1","totals":{"candidates":2,"unmatched":0,"ambiguous":0},"items":[` + item("msg_b") + `],"next_cursor":null}`), nil
		}
	})}}
	options, err := parseChat([]string{"mentions-backfill", "--mapping", mapping, "--dry-run"})
	if err != nil {
		t.Fatal(err)
	}
	var pages bytes.Buffer
	result, err := client.mentionsBackfill(context.Background(), options, chatSession{Handle: "h"}, &pages, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if len(bodies) != 4 || bodies[0]["expected_digest"] != nil || bodies[3]["expected_digest"] != "d1" || bodies[3]["cursor"] != "c1" ||
		bodies[3]["through_sequence"] != float64(9) {
		t.Fatalf("requests = %v", bodies)
	}
	if items, _ := result["items"].([]any); len(items) != 2 || !strings.Contains(pages.String(), "restarting the dry run") {
		t.Fatalf("result = %v, pages = %s", result, pages.String())
	}
	var out bytes.Buffer
	if err := writeChatOutput(&out, "mentions-backfill", result, false); err != nil || !strings.Contains(out.String(), "Digest to quote for approval: d1") {
		t.Fatalf("output = %q, %v", out.String(), err)
	}
}

// An apply prints the full retry command with its key before sending, and a
// lost response says to retry with that key.
func TestChatMentionsBackfillApplyPrintsTheKeyFirst(t *testing.T) {
	mapping := filepath.Join(t.TempDir(), "mapping.json")
	if err := os.WriteFile(mapping, []byte(`[{"id":"current","current_names":true}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	var retry bytes.Buffer
	client := &chatAPIClient{http: &http.Client{Transport: chatTestTransport(func(request *http.Request) (*http.Response, error) {
		if request.Header.Get("Idempotency-Key") != "apply-k" || !strings.Contains(retry.String(), "--idempotency-key apply-k") {
			t.Errorf("sent before the retry line: key %q, printed %q", request.Header.Get("Idempotency-Key"), retry.String())
		}
		return nil, errors.New("lost apply response")
	})}}
	options, err := parseChat([]string{"mentions-backfill", "--mapping", mapping, "--apply", "--through-sequence", "9", "--digest", "d1", "--idempotency-key", "apply-k"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.mentionsBackfill(context.Background(), options, chatSession{Handle: "h"}, nil, &retry)
	var api *cliAPIError
	if !errors.As(err, &api) || api.Code != "outcome_unknown" || !strings.Contains(err.Error(), "retry with --idempotency-key apply-k") {
		t.Fatalf("lost response = %v", err)
	}
}
