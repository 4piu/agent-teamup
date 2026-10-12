package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestChannelsDefaultTable(t *testing.T) {
	value := map[string]any{"channels": []any{
		map[string]any{"id": "chn_global", "name": "Global", "status": "active", "global": true},
		map[string]any{"id": "chn_ops", "name": "Operations", "status": "archived", "global": false},
	}}
	var out bytes.Buffer
	if err := writeChatOutput(&out, "channels", value, false); err != nil {
		t.Fatal(err)
	}
	want := "NAME        STATE     GLOBAL\n" +
		"Global      active    true\n" +
		"Operations  archived  false\n"
	if got := out.String(); got != want {
		t.Fatalf("table =\n%s\nwant =\n%s", got, want)
	}
}

func TestMembersTableSeparatesMembershipPresenceAndObservationAge(t *testing.T) {
	var value map[string]any
	if err := json.Unmarshal([]byte(`{"members":[
		{"display_name":"Owner","id":"mem_human_full","kind":"human","membership":"active","presence":"offline","activity":null,"last_online_at":null,"runtime":null},
		{"display_name":"Worker","id":"mem_agent_full","kind":"agent","control_mode":"managed","membership":"active","delivery_paused":true,"presence":"offline","last_online_at":"2026-10-11T20:00:00-04:00","activity":{"status":"waiting","observed_at":"2026-10-11T23:57:00Z","historical":true}},
		{"display_name":"New","id":"mem_new","kind":"agent","control_mode":"byoc","membership":"active","presence":"online","activity":{"status":"unknown","observed_at":null,"historical":false}},
		{"display_name":"Former","id":"mem_gone","kind":"agent","membership":"dismissed","presence":"offline","activity":null}
	]}`), &value); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	now := time.Date(2026, 10, 12, 0, 0, 0, 0, time.UTC)
	if err := writeHumanMembersAt(&out, value["members"], now); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(lines) != 5 {
		t.Fatalf("expected header and four rows: %s", out.String())
	}
	for _, want := range []string{"NAME", "KIND", "STATE", "PRESENCE", "ACTIVITY", "MODEL", "CONTEXT", "LIMITS", "BRANCH", "LAST ONLINE"} {
		if !strings.Contains(lines[0], want) {
			t.Errorf("missing header %q", want)
		}
	}
	for _, want := range []string{"Worker", "agent/managed", "active+paused", "offline", "last waiting; seen 3m ago", "2026-10-12 00:00Z"} {
		if !strings.Contains(lines[2], want) {
			t.Errorf("missing %q in %s", want, lines[2])
		}
	}
	if strings.Contains(out.String(), "mem_") || strings.Contains(lines[0], "ID") {
		t.Fatal("default roster includes IDs")
	}
	if strings.Contains(lines[1], "unknown") || strings.Contains(lines[1], "Not reported") || strings.Contains(lines[1], "agent/") {
		t.Fatal("human row shows agent activity")
	}
	if !strings.Contains(lines[3], "Not reported yet") || !strings.Contains(lines[4], "dismissed") {
		t.Fatal("unknown or dismissed state was lost")
	}
}

func TestTableRuntimeCellsKeepEveryWindowAndUnknownContext(t *testing.T) {
	now := time.Date(2026, 10, 12, 0, 0, 0, 0, time.UTC)
	var runtime map[string]any
	if err := json.Unmarshal([]byte(`{
		"model":{"id":"gpt-x","effort":null,"historical":true},
		"context":{"used_tokens":0,"window_tokens":null,"historical":false},
		"limits":[
			{"kind":"weekly","used_percent":14,"bucket_id":"first","slot":"primary","resets_at":"2026-10-18T00:00:00Z","historical":false},
			{"kind":"weekly","used_percent":92,"bucket_id":"second","slot":"secondary","resets_at":"2026-10-11T22:00:00Z","historical":true},
			{"kind":"five_hour","used_percent":0,"bucket_id":"first","slot":"short","resets_at":null,"historical":false}
		],"branch":{"name":"feature","historical":true}
	}`), &runtime); err != nil {
		t.Fatal(err)
	}
	model, context, limits, branch := runtimeCells(runtime, now)
	if model != "last gpt-x" || context != "0 tok" || branch != "last feature" {
		t.Fatalf("cells = %q %q %q", model, context, branch)
	}
	want := `weekly ["first","primary"] 14% resets in 6d; last weekly ["second","secondary"] 92% reset 2h ago; 5h 0%`
	if limits != want {
		t.Fatalf("limits = %q, want %q", limits, want)
	}
	for _, window := range []any{nil, float64(0)} {
		runtime["context"].(map[string]any)["window_tokens"] = window
		_, context, _, _ = runtimeCells(runtime, now)
		if context != "0 tok" {
			t.Fatal("zero/unknown context window invented a percentage")
		}
	}
	delete(runtime, "context")
	_, context, _, _ = runtimeCells(runtime, now)
	if context != "-" {
		t.Fatal("missing context invented zero usage")
	}
}

func TestTableContextUsesCompactTokensOnlyWithoutAKnownWindow(t *testing.T) {
	for _, test := range []struct {
		tokens float64
		want   string
	}{
		{0, "0 tok"}, {1, "1 tok"}, {999, "999 tok"},
		{1000, "1k tok"}, {1049, "1k tok"}, {1051, "1.1k tok"},
		{332024, "332k tok"}, {999949, "999.9k tok"}, {999950, "1M tok"},
		{1000000, "1M tok"}, {1250000, "1.2M tok"},
		{1325000, "1.3M tok"}, {1000000000, "1000M tok"},
	} {
		for _, window := range []any{nil, float64(0)} {
			item := map[string]any{"used_tokens": test.tokens, "window_tokens": window, "historical": true}
			runtime := map[string]any{"context": item}
			_, got, _, _ := runtimeCells(runtime, time.Now())
			if got != "last "+test.want || item["used_tokens"] != test.tokens || item["window_tokens"] != window {
				t.Errorf("%v tokens, window %v: %q or canonical values changed", test.tokens, window, got)
			}
		}
	}
	runtime := map[string]any{"context": map[string]any{"used_tokens": float64(10000), "window_tokens": float64(200000)}}
	_, got, _, _ := runtimeCells(runtime, time.Now())
	if got != "5%" {
		t.Fatalf("known context window lost its percentage: %q", got)
	}
}

func TestTableEscapesControlsAndAlignsUnicodeWithoutTruncation(t *testing.T) {
	var out bytes.Buffer
	fullID := "mem_" + strings.Repeat("x", 26)
	rows := [][]string{{"助手", fullID}, {"e\u0301", "mem_combining"}, {"line\n\t\r\x1b\u2028", "mem_controls"}}
	if err := writeHumanTable(&out, []string{"NAME", "ID"}, rows); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(lines) != 4 || !strings.Contains(out.String(), fullID) || !strings.Contains(out.String(), `line\n\t\r\x1b\u2028`) {
		t.Fatalf("values lost or split: %q", out.String())
	}
	column := tableWidth(lines[0][:strings.Index(lines[0], "ID")])
	for i, line := range lines[1:] {
		if got := tableWidth(line[:strings.Index(line, "mem_")]); got != column {
			t.Errorf("row %d ID at display cell %d, want %d: %q", i, got, column, line)
		}
	}
}

func TestTableLimitPercentagesUseAtMostOneDecimal(t *testing.T) {
	for _, test := range []struct {
		used any
		want string
	}{
		{float64(13.333333333333334), "13.3%"},
		{json.Number("13.333333333333334"), "13.3%"},
		{float64(0), "0%"}, {json.Number("100"), "100%"},
		{float64(99.96), "100%"}, {float64(0.1), "0.1%"},
	} {
		item := map[string]any{"kind": "weekly", "used_percent": test.used}
		runtime := map[string]any{"limits": []any{item}}
		_, _, got, _ := runtimeCells(runtime, time.Now())
		if got != "weekly "+test.want || item["used_percent"] != test.used {
			t.Errorf("percent %v rendered as %q or changed canonical value", test.used, got)
		}
	}
}

func TestEmptyTablesAndJSONUnchanged(t *testing.T) {
	for _, command := range []string{"members", "channels"} {
		var out bytes.Buffer
		if err := writeChatOutput(&out, command, map[string]any{command: []any{}}, false); err != nil {
			t.Fatal(err)
		}
		if strings.Count(out.String(), "\n") != 1 || !strings.Contains(out.String(), "NAME") || strings.Contains(out.String(), "ID") {
			t.Fatalf("empty %s has no header: %q", command, out.String())
		}
		value := map[string]any{command: []any{map[string]any{
			"id": "full_identifier", "name": "a\n\t<&>", "activity": nil,
			"runtime": map[string]any{"source": "native.source", "observed_at": "2026-10-12T00:00:00Z", "historical": true},
		}}}
		before, _ := json.Marshal(value)
		out.Reset()
		if err := writeChatOutput(&out, command, value, false); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.String(), "full_identifier") {
			t.Fatalf("default %s table includes an ID: %q", command, out.String())
		}
		out.Reset()
		if err := writeChatOutput(&out, command, value, true); err != nil {
			t.Fatal(err)
		}
		var got map[string]any
		if err := json.Unmarshal(out.Bytes(), &got); err != nil || !reflect.DeepEqual(got, value) {
			t.Fatalf("JSON changed: %s (%v)", out.String(), err)
		}
		after, _ := json.Marshal(value)
		if !bytes.Equal(before, after) || strings.Contains(out.String(), `\u003c`) {
			t.Fatal("human output mutated the document or JSON changed its encoder")
		}
	}
}

type failingTableWriter struct{ writes int }

var errTableWrite = errors.New("table writer failed")

func (writer *failingTableWriter) Write(data []byte) (int, error) {
	writer.writes++
	if writer.writes > 1 {
		return 0, errTableWrite
	}
	return len(data), nil
}

func TestTablesPropagateRowWriteFailure(t *testing.T) {
	for _, command := range []string{"members", "channels"} {
		err := writeChatOutput(&failingTableWriter{}, command, map[string]any{command: []any{map[string]any{"id": "one"}}}, false)
		if !errors.Is(err, errTableWrite) {
			t.Errorf("%s lost write error: %v", command, err)
		}
	}
}

func TestRelativeTimeIncludesFutureAndDistantDates(t *testing.T) {
	now := time.Date(2026, 10, 12, 0, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		at   time.Time
		want string
	}{
		{now, "0s ago"}, {now.Add(-time.Second), "1s ago"},
		{now.Add(-time.Minute), "1m ago"}, {now.Add(-time.Hour), "1h ago"},
		{now.Add(30 * time.Second), "in 30s"}, {now.Add(24 * time.Hour), "in 1d"},
		{now.AddDate(1000, 0, 0), "in 365242d"},
	} {
		if got := relativeTime(test.at, now); got != test.want {
			t.Errorf("relativeTime(%v) = %q, want %q", test.at, got, test.want)
		}
	}
}
