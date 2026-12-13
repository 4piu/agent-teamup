package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestAutocompactCommandWire(t *testing.T) {
	for _, verb := range []string{"create", "add"} {
		for _, value := range []string{"", "auto", "200000", "50000", "001", "999999999999999999999999999999"} {
			t.Run(verb+"/"+value, func(t *testing.T) {
				args := []string{verb, "--host", "svc_h", "--template", "dev", "--name", "Dev"}
				if verb == "create" {
					args = append(args, "--folder", "/work", "--model", "sonnet", "--effort", "medium")
				} else {
					args = append(args, "--adapter", "codex-app-server", "--conversation", "native")
				}
				if value != "" {
					args = append(args, "--autocompact", value)
				}
				c, err := parseWorkerCommand(args)
				if err != nil {
					t.Fatal(err)
				}
				calls := 0
				client := &chatAPIClient{http: &http.Client{Transport: workerTestTransport(func(r *http.Request) (*http.Response, error) {
					calls++
					if r.Method != "POST" || r.URL.Path != "/v1/workers" {
						t.Fatalf("unexpected %s %s", r.Method, r.URL.Path)
					}
					var body struct {
						Args map[string]json.RawMessage `json:"args"`
					}
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Fatal(err)
					}
					want := value
					if want == "" || want == "auto" {
						want = `"auto"`
					} else {
						want = strings.TrimLeft(want, "0")
					}
					if string(body.Args["autocompact"]) != want {
						t.Fatalf("autocompact=%s want %s", body.Args["autocompact"], want)
					}
					response := `{"command":{"command_id":"cmd_c","state":"pending"}}`
					if value == "50000" {
						response = `{"command":{"command_id":"cmd_c","state":"refused","result_text":"The auto-compact limit for Codex must be between 100000 and 1000000 tokens."}}`
					}
					return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(response))}, nil
				})}}
				var out bytes.Buffer
				code, err := runWorkerWithClient(context.Background(), client, "test", c, &out)
				wantCode := 0
				if value == "50000" {
					wantCode = 1
					if err == nil || err.Error() != "The auto-compact limit for Codex must be between 100000 and 1000000 tokens." || out.Len() != 0 {
						t.Fatalf("host refusal: err=%v output=%q", err, out.String())
					}
				} else if err != nil {
					t.Fatal(err)
				}
				if code != wantCode || calls != 1 {
					t.Fatalf("code=%d err=%v calls=%d", code, err, calls)
				}
			})
		}
	}
}

func TestAutocompactCommandUsageAndHelp(t *testing.T) {
	for _, verb := range []string{"create", "add"} {
		args := []string{verb, "--template", "dev", "--name", "Dev"}
		if verb == "create" {
			args = append(args, "--folder", "/work", "--model", "sonnet")
		} else {
			args = append(args, "--adapter", "codex-app-server", "--conversation", "native")
		}
		for _, tc := range []struct {
			flags []string
			want  string
		}{
			{[]string{"--autocompact"}, "--autocompact requires one value"},
			{[]string{"--autocompact", "auto", "--autocompact", "auto"}, "--autocompact was specified more than once"},
			{[]string{"--autocompact", "--json"}, "--autocompact requires one value"},
		} {
			var out, errs bytes.Buffer
			code := runWorker(t.Context(), append(append([]string{}, args...), tc.flags...), strings.NewReader(""), &out, &errs)
			if code != ExitUsage || strings.TrimSpace(errs.String()) != tc.want || out.Len() != 0 {
				t.Errorf("%s %v: code=%d out=%q err=%q", verb, tc.flags, code, out.String(), errs.String())
			}
		}
		for _, bad := range []string{"lots", "0", "-1", "1.5", "1e5", "AUTO", "", " 1", "1 "} {
			var out, errs bytes.Buffer
			code := runWorker(t.Context(), append(append([]string{}, args...), "--autocompact", bad), strings.NewReader(""), &out, &errs)
			if code != ExitUsage || strings.TrimSpace(errs.String()) != "--autocompact must be auto or a number of tokens" || out.Len() != 0 {
				t.Errorf("%s %q: code=%d out=%q err=%q", verb, bad, code, out.String(), errs.String())
			}
		}
	}
	for verb, want := range map[string]string{
		"create": "teamup agent create [--host ID] --template ID --folder PATH --model MODEL [--effort LEVEL] [--autocompact auto|TOKENS] --name NAME [--description TEXT] [--json]",
		"add":    "teamup agent add [--host ID] --template ID --adapter ID --conversation ID [--autocompact auto|TOKENS] --name NAME [--description TEXT] [--json]",
	} {
		if got := workerHelp[verb].usage; got != want {
			t.Errorf("%s help=%q want %q", verb, got, want)
		}
	}
}

func TestAgentStatusBadgeSequence(t *testing.T) {
	worker := `null`
	history := `[{"kind":"create","state":"pending"}]`
	hosts := `[{"host_id":"svc_h","display_name":"Host"}]`
	client := &chatAPIClient{http: &http.Client{Transport: workerTestTransport(func(r *http.Request) (*http.Response, error) {
		body := fmt.Sprintf(`{"members":[{"id":"mem_w","kind":"agent","display_name":"Dev","control_mode":"managed","worker":%s}]}`, worker)
		if r.URL.Path == "/v1/hosts" {
			body = `{"hosts":` + hosts + `}`
		} else if strings.Contains(r.URL.Path, "/commands") {
			body = `{"items":` + history + `}`
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
	})}}
	for _, stage := range []struct{ state, sub, want string }{
		{"creating", "", "Creating…"}, {"unreported", "", "Not reported yet"}, {"starting", "busy", "Starting"}, {"running", "idle", "Idle"}, {"running", "busy", "Working"}, {"offline", "busy", "Agent manager offline"},
	} {
		switch stage.state {
		case "creating":
		case "unreported":
			history = `[]`
		case "offline":
			hosts = `[]`
		default:
			worker = fmt.Sprintf(`{"state":%q,"sub_state":%q,"host_id":"svc_h"}`, stage.state, stage.sub)
		}
		var out bytes.Buffer
		code, err := runWorkerWithClient(context.Background(), client, "test", workerCommand{verb: "list"}, &out)
		if code != 0 || err != nil || !strings.Contains(out.String(), "Dev  "+stage.want+"  ") {
			t.Fatalf("stage %s: code=%d err=%v output=%q", stage.state, code, err, out.String())
		}
	}
}
