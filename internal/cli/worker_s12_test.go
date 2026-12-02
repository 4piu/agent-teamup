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

func TestS12WorkerGrammar(t *testing.T) {
	for _, args := range [][]string{
		{"hosts", "--json"},
		{"create", "--template", "dev", "--folder", "/tmp/project", "--model", "sonnet", "--effort", "high", "--name", "Developer"},
		{"add", "--template", "dev", "--adapter", "claude-stream-json", "--conversation", "native", "--name", "Developer"},
		{"start", "mem_worker"}, {"stop", "Worker"}, {"clear", "Worker"}, {"compact", "Worker"},
		{"model", "Worker", "--model", "sonnet", "--effort", "high"},
		{"remove", "Worker", "--yes"}, {"history", "Worker", "--limit", "100", "--before", "cmd_previous"},
	} {
		if _, err := parseWorkerCommand(args); err != nil {
			t.Errorf("%v: %v", args, err)
		}
	}
	for _, verb := range []string{"spawn", "enroll", "options", "show", "conversation", "message"} {
		if _, err := parseWorkerCommand([]string{verb}); err == nil {
			t.Errorf("removed verb %s accepted", verb)
		}
	}
}

// The HTTP fixture stops at admission: any poll, service lookup, or predecessor
// operation is an unexpected request. Bodies retain explicit null effort.
func TestS12WorkerAdmissionAndExactOutput(t *testing.T) {
	for _, tc := range []struct {
		args      []string
		paths     []string
		responses []string
		want      string
		code      int
		kind      string
	}{
		{[]string{"hosts"}, []string{"GET /v1/hosts"}, []string{`{"hosts":[{"host_id":"svc_h","display_name":"Laptop","report":{"adapters":[{"adapter":"claude-stream-json","models":[{"model":"sonnet","efforts":["high"]},{"model":"opus","efforts":[]}]}]}}]}`}, "Laptop (svc_h)\n  claude-stream-json: sonnet, opus\n", 0, ""},
		{[]string{"create", "--template", "dev", "--folder", "/work", "--model", "sonnet", "--effort", "high", "--name", "Dev"}, []string{"GET /v1/hosts", "POST /v1/workers"}, []string{`{"hosts":[{"host_id":"svc_h","report":null}]}`, `{"member_id":"mem_m","command":{"command_id":"cmd_c","kind":"create","state":"pending"}}`}, "Creating Dev… (cmd_c)\n", 0, "create"},
		{[]string{"add", "--host", "svc_h", "--template", "dev", "--adapter", "claude-stream-json", "--conversation", "native", "--name", "Dev"}, []string{"POST /v1/workers"}, []string{`{"member_id":"mem_m","command":{"command_id":"cmd_a","kind":"add_existing","state":"pending"}}`}, "Adding Dev… (cmd_a)\n", 0, "add_existing"},
		{[]string{"pause", "Dev"}, []string{"GET /v1/members", "POST /v1/workers/mem_m/commands"}, []string{`{"members":[{"id":"mem_m","kind":"agent","display_name":"Dev"}]}`, `{"command_id":"cmd_p","kind":"pause","state":"done","result_text":""}`}, "pause: done\n", 0, "pause"},
		{[]string{"model", "mem_m", "--model", "sonnet"}, []string{"POST /v1/workers/mem_m/commands"}, []string{`{"command_id":"cmd_m","kind":"change_model","state":"pending","result_text":null}`}, "change_model: pending\n", 0, "change_model"},
		{[]string{"stop-task", "mem_m"}, []string{"POST /v1/workers/mem_m/commands"}, []string{`{"command_id":"cmd_s","kind":"stop_task","state":"refused","result_text":"Worker is idle."}`}, "stop_task: refused · Worker is idle.\n", 1, "stop_task"},
		{[]string{"remove", "mem_m", "--yes", "--conversation", "archive"}, []string{"POST /v1/workers/mem_m/commands"}, []string{`{"command_id":"cmd_r","kind":"remove","state":"pending"}`}, "Removing mem_m… (cmd_r)\n", 0, "remove"},
		{[]string{"history", "mem_m", "--before", "cmd_z", "--limit", "1"}, []string{"GET /v1/workers/mem_m/commands?before=cmd_z&limit=1"}, []string{`{"items":[{"created_at":"2026-10-29T00:00:00Z","kind":"stop","state":"failed","result_text":"Reason"}],"has_more":true}`}, "2026-10-29T00:00:00Z  stop  failed  Reason\n", 0, ""},
		{[]string{"list", "--json"}, []string{"GET /v1/members"}, []string{`{"members": [], "extra": "preserved"}`}, "{\"members\": [], \"extra\": \"preserved\"}\n", 0, ""},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			c, err := parseWorkerCommand(tc.args)
			if err != nil {
				t.Fatal(err)
			}
			calls := 0
			client := &chatAPIClient{http: &http.Client{Transport: workerTestTransport(func(r *http.Request) (*http.Response, error) {
				if calls >= len(tc.paths) {
					t.Fatalf("unexpected extra request: %s %s", r.Method, r.URL.RequestURI())
				}
				if got := r.Method + " " + r.URL.RequestURI(); got != tc.paths[calls] {
					t.Fatalf("request %q want %q", got, tc.paths[calls])
				}
				if r.Header.Get("Authorization") != "TeamupSession test" {
					t.Fatalf("authorization=%q", r.Header.Get("Authorization"))
				}
				if r.Method == "POST" {
					raw, _ := io.ReadAll(r.Body)
					var body map[string]any
					if err := json.Unmarshal(raw, &body); err != nil {
						t.Fatal(err)
					}
					if body["kind"] != tc.kind || body["idempotency_key"] == "" {
						t.Fatalf("body=%s", raw)
					}
					args := body["args"].(map[string]any)
					if tc.kind == "change_model" {
						if effort, present := args["effort"]; !present || effort != nil {
							t.Fatalf("effort=%v present=%v", effort, present)
						}
					}
					if tc.kind == "create" && args["description"] != "" {
						t.Fatalf("description=%v", args["description"])
					}
					if body["member_id"] != nil {
						t.Fatal("member ID must only be in route")
					}
				}
				body := tc.responses[calls]
				calls++
				return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
			})}}
			var out bytes.Buffer
			code, err := runWorkerWithClient(context.Background(), client, "test", c, &out)
			if err != nil || code != tc.code || out.String() != tc.want || calls != len(tc.paths) {
				t.Fatalf("code=%d err=%v output=%q calls=%d", code, err, out.String(), calls)
			}
		})
	}
}

type workerTestTransport func(*http.Request) (*http.Response, error)

func (f workerTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestS12WorkerPreconditionsAndBadges(t *testing.T) {
	for _, tc := range []struct {
		args      []string
		responses []string
		code      int
		message   string
	}{
		{[]string{"clear", "Dev"}, []string{`{"members":[]}`}, 2, "No single agent is called Dev."},
		{[]string{"clear", "Dev"}, []string{`{"members":[{"kind":"agent","display_name":"Dev","id":"mem_a"},{"kind":"agent","display_name":"Dev","id":"mem_b"}]}`}, 2, "No single agent is called Dev."},
		{[]string{"create", "--template", "dev", "--folder", "/work", "--model", "sonnet", "--name", "Dev"}, []string{`{"hosts":[]}`}, 1, "Managed agents are starting or not running. Check them in Settings."},
		{[]string{"create", "--template", "dev", "--folder", "/work", "--model", "sonnet", "--name", "Dev"}, []string{`{"hosts":[{},{}]}`}, 1, "More than one machine can run agents. Teamup can't choose between them yet."},
		{[]string{"create", "--template", "dev", "--folder", "/work", "--model", "sonnet", "--name", "Dev"}, []string{`{"hosts":[{"host_id":"svc_h","report":{"adapters":[{"models":[{"model":"sonnet","efforts":["high"]}]}]}}]}`}, 2, "--effort is required for this model"},
	} {
		t.Run(tc.message, func(t *testing.T) {
			c, err := parseWorkerCommand(tc.args)
			if err != nil {
				t.Fatal(err)
			}
			calls := 0
			client := &chatAPIClient{http: &http.Client{Transport: workerTestTransport(func(r *http.Request) (*http.Response, error) {
				if calls >= len(tc.responses) {
					t.Fatalf("unexpected %s %s", r.Method, r.URL)
				}
				body := tc.responses[calls]
				calls++
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
			})}}
			var out bytes.Buffer
			code, err := runWorkerWithClient(context.Background(), client, "test", c, &out)
			if code != tc.code || err == nil || err.Error() != tc.message || out.Len() != 0 {
				t.Fatalf("%d %v %q", code, err, out.String())
			}
		})
	}
	for _, args := range [][]string{{"remove", "Dev"}, {"history", "Dev", "--limit", "0"}, {"history", "Dev", "--limit", "101"}, {"pause", "Dev", "--yes"}, {"create", "--model", "sonnet"}} {
		if _, err := parseWorkerCommand(args); err == nil {
			t.Errorf("accepted %v", args)
		}
	}
}

func TestS12WorkerListBadgeHostAndModel(t *testing.T) {
	calls := 0
	responses := []string{
		`{"members":[{"id":"mem_human","kind":"human","display_name":"Owner"},{"id":"mem_w","kind":"agent","display_name":"Dev","mail_paused":true,"worker":{"state":"running","sub_state":"busy","host_id":"svc_h","model":"sonnet"}},{"id":"mem_o","kind":"agent","display_name":"Offline","worker":{"state":"running","sub_state":"busy","host_id":"svc_gone","model":null}}]}`,
		`{"hosts":[{"host_id":"svc_h","display_name":"Laptop","report":null}]}`,
	}
	client := &chatAPIClient{http: &http.Client{Transport: workerTestTransport(func(r *http.Request) (*http.Response, error) {
		if calls >= len(responses) {
			t.Fatal("extra request")
		}
		body := responses[calls]
		calls++
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})}}
	var out bytes.Buffer
	code, err := runWorkerWithClient(context.Background(), client, "test", workerCommand{verb: "list"}, &out)
	if err != nil || code != 0 || out.String() != "Dev  Working · messages paused  Laptop  sonnet\nOffline  Agent manager offline  —  —\n" {
		t.Fatalf("%d %v %q", code, err, out.String())
	}
}
