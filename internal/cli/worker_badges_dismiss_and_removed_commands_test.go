package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestWorkerWithoutAReportUsesStoppedBadge(t *testing.T) {
	for _, tc := range []struct{ history, want string }{
		{`[]`, "Not reported yet"},
		{`[{"kind":"create","state":"pending"}]`, "Creating…"},
		{`[{"kind":"add_existing","state":"pending"}]`, "Creating…"},
		{`[{"kind":"create","state":"failed"}]`, "Not reported yet"},
	} {
		t.Run(tc.history, func(t *testing.T) {
			client := &chatAPIClient{http: &http.Client{Transport: workerTestTransport(func(r *http.Request) (*http.Response, error) {
				body := `{"members":[{"id":"mem_w","kind":"agent","display_name":"Dev","control_mode":"managed","mail_paused":true}]}`
				if r.URL.Path == "/v1/hosts" {
					body = `{"hosts":[]}`
				} else if strings.Contains(r.URL.Path, "/commands") {
					body = `{"items":` + tc.history + `}`
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
			})}}
			var out bytes.Buffer
			code, err := runWorkerWithClient(context.Background(), client, "test", workerCommand{verb: "list"}, &out)
			if err != nil || code != 0 || out.String() != "Dev  "+tc.want+" · messages paused  —  —\n" {
				t.Fatalf("code=%d err=%v out=%q", code, err, out.String())
			}
		})
	}
}

func TestDismissWorkerOutput(t *testing.T) {
	for _, command := range []string{"null", `"cmd_remove"`} {
		var value map[string]any
		if err := json.Unmarshal([]byte(`{"result":"dismissed","member":{"id":"mem_w","membership":"dismissed"},"dismissal_id":"dsm_x","command_id":`+command+`,"replayed":true}`), &value); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if err := writeChatOutput(&out, "dismiss", value, false); err != nil {
			t.Fatal(err)
		}
		want := "dismissed: member mem_w is dismissed; dismissal dsm_x"
		if command != "null" {
			want += "; command cmd_remove"
		}
		want += " (replayed: this exact request was already recorded)\n"
		if out.String() != want {
			t.Fatalf("got %q want %q", out.String(), want)
		}
	}
}

func TestRetiredCommandsAreRefused(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, name := range []string{"amp", "cursor", "grok", "kimi", "qwen", "pi"} {
		var out, errs bytes.Buffer
		if code := runConnector([]string{name, "install", "--dry-run"}, strings.NewReader(""), &out, &errs); code != ExitUsage || out.Len() != 0 {
			t.Errorf("%s: code=%d out=%q err=%q", name, code, out.String(), errs.String())
		}
		if _, ok := resolveConnectorHelp([]string{name}); ok {
			t.Errorf("help still offers %s", name)
		}
	}
	if _, err := parseChat([]string{"mentions-backfill", "--mapping", "unused", "--dry-run"}); err == nil {
		t.Fatal("backfill command accepted")
	}
	if _, ok := chatHelp["mentions-backfill"]; ok {
		t.Fatal("backfill help retained")
	}
}
