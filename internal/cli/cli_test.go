package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/buildinfo"
	"github.com/4piu/agent-teamup/internal/notices"
)

func TestLicensesWritesEmbeddedThirdPartyNotices(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := Run([]string{"licenses"}, nil, &stdout, &stderr); code != ExitOK || stderr.Len() != 0 {
		t.Fatalf("licenses exit=%d stderr=%q", code, stderr.String())
	}
	if stdout.String() != notices.ThirdParty() || !strings.Contains(stdout.String(), "TEAMUP THIRD-PARTY SOFTWARE NOTICES") {
		t.Fatal("licenses output did not equal the embedded inventory")
	}
	stdout.Reset()
	stderr.Reset()
	if code := Run([]string{"licenses", "--json"}, nil, &stdout, &stderr); code != ExitUsage || stdout.Len() != 0 || stderr.String() != "teamup: usage: teamup licenses\n" {
		t.Fatalf("invalid licenses invocation exit=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	stderr.Reset()
	if code := Run([]string{"licenses"}, nil, failingWriter{}, &stderr); code != ExitFailure || stderr.String() != "teamup: write third-party notices: output failed\n" {
		t.Fatalf("licenses write failure exit=%d stderr=%q", code, stderr.String())
	}
}

func TestChatOptionGrammar(t *testing.T) {
	parsed, err := parseChat([]string{"send", "--channel", "chn_x", "--to", "mem_a", "--to", "mem_b", "--text", "hello", "--allow-offline-agent", "--json"})
	if err != nil {
		t.Fatal(err)
	}
	if parsed.command != "send" || !parsed.json || len(parsed.values["to"]) != 2 || len(parsed.values["allow-offline-agent"]) != 1 {
		t.Fatalf("parsed options=%#v", parsed)
	}
	for _, arguments := range [][]string{
		{"history", "--after", "0", "--at-or-before", "1"},
		{"send", "--channel", "x", "--to", "y", "--text", "a", "--text-file", "b"},
		{"send", "--channel", "x", "--text", "a"},
		{"watch", "--at-or-before", "1"},
		{"send", "--channel", "x", "--to", "y", "--text", "a", "--delivery-method", "fixture/queue"},
		{"send", "--channel", "x", "--to", "y", "--text-file", "-", "--delivery-method", "fixture/queue", "--contract-version", "1", "--delivery-arguments-file", "-"},
		{"redeliver", "msg_x", "--recipient", "mem_x", "--predecessor", "del_x", "--delivery-method", "fixture/queue", "--contract-version", "0", "--delivery-arguments", "{}"},
		{"redeliver", "msg_x", "--recipient", "mem_x", "--predecessor", "del_x", "--delivery-method", "fixture/queue", "--contract-version", "1", "--delivery-arguments", "{}", "--delivery-arguments-file", "args.json"},
		{"delete-channel"},
		{"delete-channel", "chn_x", "--json"},
		{"delete-channel", "chn_x", "--unknown"},
	} {
		if _, err := parseChat(arguments); err == nil {
			t.Fatalf("invalid arguments accepted: %v", arguments)
		}
	}
	for _, arguments := range [][]string{
		{"deliveries", "--message", "msg_x", "--recipient", "mem_x", "--state", "failed", "--after-creation", "0", "--limit", "100", "--json"},
		{"delivery", "del_x", "--json"},
		{"send", "--channel", "chn_x", "--to", "mem_x", "--text", "hello", "--delivery-method", "fixture/queue", "--contract-version", "1", "--delivery-arguments", "{}"},
		{"redeliver", "msg_x", "--recipient", "mem_x", "--predecessor", "del_x", "--delivery-method", "fixture/queue", "--contract-version", "1", "--delivery-arguments", "{}"},
		{"delete-channel", "chn_x"},
		{"delete-channel", "chn_x", "--yes", "--json"},
	} {
		if _, err := parseChat(arguments); err != nil {
			t.Fatalf("valid arguments rejected %v: %v", arguments, err)
		}
	}
}

func TestPluginActionUsesGenericRequestDeadline(t *testing.T) {
	transport := &deadlineRecordingTransport{}
	client := &chatAPIClient{http: &http.Client{Transport: transport}}
	if _, _, err := client.request(context.Background(), http.MethodPost, "/v1/plugins/fixture.service:stop", nil, "handle", nil); err != nil {
		t.Fatal(err)
	}
	if !transport.hasDeadline {
		t.Fatal("ordinary plugin action lost the generic request timeout")
	}
}

type deadlineRecordingTransport struct{ hasDeadline bool }

func (transport *deadlineRecordingTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	_, transport.hasDeadline = request.Context().Deadline()
	return &http.Response{
		StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("{}")),
	}, nil
}

func TestChatStdinAndSSEParsing(t *testing.T) {
	options, err := parseChat([]string{"send", "--channel", "chn_x", "--to", "mem_x", "--text-file", "-"})
	if err != nil {
		t.Fatal(err)
	}
	text, err := readSendText(options, strings.NewReader("from stdin\n"))
	if err != nil || text != "from stdin\n" {
		t.Fatalf("stdin text=%q err=%v", text, err)
	}
	stream := ": keepalive\n\nevent: live.member\ndata: {\"member_id\":\"mem_x\",\"online\":true}\n\nid: 7\nevent: durable.cursor\ndata: {\"through_sequence\":7}\n\n"
	output := make(chan sseEvent, 2)
	if err := readSSE(context.Background(), strings.NewReader(stream), output); !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
	first := <-output
	second := <-output
	if first.Event != "live.member" || first.ID != "" || second.Event != "durable.cursor" || second.ID != "7" {
		t.Fatalf("events=%#v %#v", first, second)
	}
	var encoded bytes.Buffer
	if err := writeWatchEvent(&encoded, second, true); err != nil {
		t.Fatal(err)
	}
	var line struct {
		Event string          `json:"event"`
		ID    string          `json:"id"`
		Data  json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(encoded.Bytes(), &line); err != nil || line.Event != "durable.cursor" || line.ID != "7" {
		t.Fatalf("NDJSON=%q err=%v", encoded.String(), err)
	}
}

func TestChatUsageAndRedactedDiagnostics(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := RunWithIO([]string{"chat", "send", "--json", "--channel", "/secret/socket"}, nil, strings.NewReader(""), &stdout, &stderr)
	if code != ExitUsage || stdout.Len() != 0 {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	var envelope map[string]any
	if err := json.Unmarshal(stderr.Bytes(), &envelope); err != nil {
		t.Fatalf("diagnostic is not JSON: %v; %q", err, stderr.String())
	}
	if strings.Contains(stderr.String(), "/secret/socket") || strings.Contains(stderr.String(), "session_handle") {
		t.Fatalf("diagnostic leaked input: %s", stderr.String())
	}
	writeChatDiagnostic(&stderr, true, "command_failed", "safe failure")
}

func TestHeartbeatUsesHalfRemainingLease(t *testing.T) {
	expires := time.Now().Add(2 * time.Second)
	delay := heartbeatDelay(expires)
	if delay < 900*time.Millisecond || delay > 1100*time.Millisecond {
		t.Fatalf("heartbeat delay=%s", delay)
	}
}

func TestChatJSONPreservesInt64Sequences(t *testing.T) {
	value := make(map[string]any)
	if err := decodeJSONObject([]byte(`{"through_sequence":9223372036854775807}`), &value); err != nil {
		t.Fatal(err)
	}
	sequence, ok := numberInt64(value["through_sequence"])
	if !ok || sequence != int64(9223372036854775807) {
		t.Fatalf("sequence=%d ok=%t type=%T", sequence, ok, value["through_sequence"])
	}
	var output bytes.Buffer
	if err := writeChatOutput(&output, "snapshot", map[string]any{
		"project": map[string]any{"project_id": "prj_x"}, "through_sequence": value["through_sequence"],
		"members": []any{}, "channels": []any{},
	}, true); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "9223372036854775807") {
		t.Fatalf("JSON sequence mutated: %s", output.String())
	}
}

func TestSendRetriesWithOneIdempotencyKeyAndOfflinePolicy(t *testing.T) {
	options, err := parseChat([]string{"send", "--channel", "chn_x", "--to", "mem_x", "--text", "hello", "--allow-offline-agent"})
	if err != nil {
		t.Fatal(err)
	}
	transport := &recordingTransport{}
	client := &chatAPIClient{http: &http.Client{Transport: transport}}
	result, err := client.send(context.Background(), options, chatSession{Handle: "secret"}, strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	if transport.calls != 2 || len(transport.keys) != 2 || transport.keys[0] == "" || transport.keys[0] != transport.keys[1] || result["idempotency_key"] != transport.keys[0] {
		t.Fatalf("calls=%d keys=%v result=%#v", transport.calls, transport.keys, result)
	}
	if !bytes.Contains(transport.bodies[1], []byte(`"offline_agent_behavior":"inbox_only"`)) {
		t.Fatalf("request body=%s", transport.bodies[1])
	}
}

func TestDeliveryArgumentJSONSourcesBoundsAndNumbers(t *testing.T) {
	inline, err := parseChat([]string{"redeliver", "msg_x", "--recipient", "mem_x", "--predecessor", "del_x",
		"--delivery-method", "fixture/queue", "--contract-version", "1",
		"--delivery-arguments", `{"large":9223372036854775807,"nested":{"ok":true}}`})
	if err != nil {
		t.Fatal(err)
	}
	value, err := readDeliveryArguments(inline, strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(value)
	if !bytes.Contains(encoded, []byte("9223372036854775807")) {
		t.Fatalf("large integer lost precision: %s", encoded)
	}

	stdin, err := parseChat([]string{"redeliver", "msg_x", "--recipient", "mem_x", "--predecessor", "del_x",
		"--delivery-method", "fixture/queue", "--contract-version", "1", "--delivery-arguments-file", "-"})
	if err != nil {
		t.Fatal(err)
	}
	if value, err := readDeliveryArguments(stdin, strings.NewReader(`{"stdin":true}`)); err != nil || value["stdin"] != true {
		t.Fatalf("stdin arguments=%#v err=%v", value, err)
	}

	path := filepath.Join(t.TempDir(), "arguments.json")
	if err := os.WriteFile(path, []byte(`{"file":"ok"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	fileOptions, err := parseChat([]string{"redeliver", "msg_x", "--recipient", "mem_x", "--predecessor", "del_x",
		"--delivery-method", "fixture/queue", "--contract-version", "1", "--delivery-arguments-file", path})
	if err != nil {
		t.Fatal(err)
	}
	if value, err := readDeliveryArguments(fileOptions, strings.NewReader("")); err != nil || value["file"] != "ok" {
		t.Fatalf("file arguments=%#v err=%v", value, err)
	}

	for _, raw := range []string{`[]`, `null`, `{"a":1} trailing`, `{"a":1,"a":2}`, `{"nested":{"a":1,"a":2}}`, `{"too_large":"` + strings.Repeat("x", maxCLIDeliveryArguments) + `"}`} {
		bad := inline
		bad.values["delivery-arguments"] = []string{raw}
		if _, err := readDeliveryArguments(bad, strings.NewReader("")); err == nil {
			t.Errorf("invalid delivery arguments accepted: %.80q", raw)
		}
	}
}

func TestDeliveryClientURLRetryAndRequestShape(t *testing.T) {
	transport := &deliveryRecordingTransport{responses: []string{
		`{"deliveries":[],"through_creation_sequence":0,"next_after_creation_sequence":null}`,
	}}
	client := &chatAPIClient{http: &http.Client{Transport: transport}}
	options, err := parseChat([]string{"deliveries", "--message", "msg_a/b", "--recipient", "mem_x", "--state", "failed", "--after-creation", "7", "--limit", "8"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.deliveries(context.Background(), options, chatSession{Handle: "secret"}); err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(transport.paths[0])
	if err != nil {
		t.Fatal(err)
	}
	query := parsed.Query()
	if parsed.Path != "/v1/deliveries" || query.Get("message_id") != "msg_a/b" ||
		query.Get("recipient_member_id") != "mem_x" || query.Get("state") != "failed" ||
		query.Get("after_creation_sequence") != "7" || query.Get("limit") != "8" {
		t.Fatalf("delivery list URL=%s", transport.paths[0])
	}

	transport = &deliveryRecordingTransport{failFirst: true, responses: []string{
		`{"delivery":{"id":"del_x","method_id":"fixture/queue","contract_version":1,"state":"pending","revision":1,"recipient_member_id":"mem_x"},"idempotency_replayed":true}`,
	}}
	client = &chatAPIClient{http: &http.Client{Transport: transport}}
	redeliver, err := parseChat([]string{"redeliver", "msg_a/b", "--recipient", "mem_x", "--predecessor", "del_x",
		"--delivery-method", "fixture/queue", "--contract-version", "1",
		"--delivery-arguments", `{"sequence":9223372036854775807}`})
	if err != nil {
		t.Fatal(err)
	}
	result, err := client.redeliver(context.Background(), redeliver, chatSession{Handle: "secret"}, strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	if len(transport.keys) != 2 || transport.keys[0] == "" || transport.keys[0] != transport.keys[1] ||
		result["idempotency_key"] != transport.keys[0] || transport.paths[1] != "/v1/messages/msg_a%2Fb/deliveries" ||
		!bytes.Contains(transport.bodies[1], []byte("9223372036854775807")) {
		t.Fatalf("redelivery calls=%d keys=%v paths=%v bodies=%s result=%#v",
			transport.calls, transport.keys, transport.paths, transport.bodies, result)
	}
}

type deliveryRecordingTransport struct {
	calls     int
	failFirst bool
	responses []string
	paths     []string
	keys      []string
	bodies    [][]byte
}

func (transport *deliveryRecordingTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	transport.calls++
	transport.paths = append(transport.paths, request.URL.RequestURI())
	transport.keys = append(transport.keys, request.Header.Get("Idempotency-Key"))
	if request.Body != nil {
		body, _ := io.ReadAll(request.Body)
		transport.bodies = append(transport.bodies, body)
	} else {
		transport.bodies = append(transport.bodies, nil)
	}
	if transport.failFirst && transport.calls == 1 {
		return nil, errors.New("simulated transport loss")
	}
	responseIndex := transport.calls - 1
	if transport.failFirst {
		responseIndex--
	}
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header),
		Body: io.NopCloser(strings.NewReader(transport.responses[responseIndex]))}, nil
}

func TestDeliveryHumanAndJSONOutput(t *testing.T) {
	delivery := map[string]any{"id": "del_x", "method_id": "fixture/queue", "contract_version": json.Number("1"),
		"state": "failed", "revision": json.Number("3"), "recipient_member_id": "mem_x", "terminal_code": "no_effect"}
	var human bytes.Buffer
	if err := writeChatOutput(&human, "delivery", delivery, false); err != nil ||
		!strings.Contains(human.String(), "fixture/queue/1 state=failed") || !strings.Contains(human.String(), "code=no_effect") {
		t.Fatalf("human delivery=%q err=%v", human.String(), err)
	}
	human.Reset()
	send := map[string]any{"message": map[string]any{"id": "msg_x", "accepted_sequence": json.Number("7")},
		"idempotency_key": "key", "initial_deliveries": []any{map[string]any{
			"id": "del_x", "method_id": "fixture/queue", "contract_version": json.Number("1"),
			"initial_state": "pending", "recipient_member_id": "mem_x",
		}}}
	if err := writeChatOutput(&human, "send", send, false); err != nil ||
		!strings.Contains(human.String(), "del_x fixture/queue/1 state=pending") {
		t.Fatalf("human send=%q err=%v", human.String(), err)
	}
	human.Reset()
	send["initial_deliveries"] = []any{}
	if err := writeChatOutput(&human, "send", send, false); err != nil || !strings.Contains(human.String(), "inbox delivery only") {
		t.Fatalf("inbox-only send=%q err=%v", human.String(), err)
	}
	var jsonOutput bytes.Buffer
	if err := writeChatOutput(&jsonOutput, "delivery", delivery, true); err != nil || strings.Count(strings.TrimSpace(jsonOutput.String()), "\n") != 0 {
		t.Fatalf("JSON output=%q err=%v", jsonOutput.String(), err)
	}
}

func TestChatClientDoesNotImportDomainOrStorage(t *testing.T) {
	data, err := os.ReadFile("chat.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"internal/chat", "internal/storage", "internal/httpapi"} {
		if bytes.Contains(data, []byte(forbidden)) {
			t.Errorf("chat client imports forbidden implementation package %q", forbidden)
		}
	}
}

func TestFiniteChatAlwaysClosesAndCleanupFailureDoesNotHideSuccess(t *testing.T) {
	t.Run("successful result survives close failure", func(t *testing.T) {
		transport := &sequenceTransport{steps: []transportStep{
			{status: http.StatusCreated, body: `{"session_handle":"secret","session":{"expires_at":"2030-01-01T00:00:00Z"}}`},
			{status: http.StatusOK, body: `{"id":"del_x","method_id":"fixture/queue","contract_version":1,"state":"pending","revision":1,"recipient_member_id":"mem_x"}`},
			{status: http.StatusInternalServerError, body: `{"error":{"code":"storage_unavailable","message":"close failed","details":{}}}`},
		}}
		client := &chatAPIClient{http: &http.Client{Transport: transport}}
		options, err := parseChat([]string{"delivery", "del_x", "--json"})
		if err != nil {
			t.Fatal(err)
		}
		var output bytes.Buffer
		if err := runFiniteChatWithClient(context.Background(), client, options, strings.NewReader(""), &output); err != nil {
			t.Fatalf("close failure hid success: %v", err)
		}
		if transport.calls != 3 || !json.Valid(output.Bytes()) || !bytes.Contains(output.Bytes(), []byte(`"id":"del_x"`)) {
			t.Fatalf("calls=%d output=%q", transport.calls, output.String())
		}
	})

	t.Run("command error still closes", func(t *testing.T) {
		transport := &sequenceTransport{steps: []transportStep{
			{status: http.StatusCreated, body: `{"session_handle":"secret","session":{"expires_at":"2030-01-01T00:00:00Z"}}`},
			{status: http.StatusNotFound, body: `{"error":{"code":"not_found","message":"missing","details":{}}}`},
			{status: http.StatusNoContent},
		}}
		client := &chatAPIClient{http: &http.Client{Transport: transport}}
		options, err := parseChat([]string{"delivery", "del_missing", "--json"})
		if err != nil {
			t.Fatal(err)
		}
		if err := runFiniteChatWithClient(context.Background(), client, options, strings.NewReader(""), io.Discard); err == nil {
			t.Fatal("missing delivery unexpectedly succeeded")
		}
		if transport.calls != 3 || transport.paths[2] != "/v1/session" || transport.methods[2] != http.MethodDelete {
			t.Fatalf("cleanup calls=%d methods=%v paths=%v", transport.calls, transport.methods, transport.paths)
		}
	})
}

func TestDeleteChannelRequiresExplicitConfirmationBeforeMutation(t *testing.T) {
	channel := `{"id":"chn_example","name":"temporary","global":false,"revision":3}`
	for _, test := range []struct {
		name      string
		input     string
		wantCalls int
	}{
		{name: "declined", input: "no\n", wantCalls: 1},
		{name: "confirmed", input: "yes\n", wantCalls: 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			transport := &sequenceTransport{steps: []transportStep{{status: http.StatusOK, body: channel}, {status: http.StatusOK, body: `{"deleted":true}`}}}
			client := &chatAPIClient{http: &http.Client{Transport: transport}}
			var prompt bytes.Buffer
			_, err := client.deleteChannel(context.Background(), "chn_example", false, chatSession{Handle: "secret"}, strings.NewReader(test.input), &prompt)
			if test.name == "declined" && err == nil || test.name == "confirmed" && err != nil {
				t.Fatalf("delete error=%v", err)
			}
			if transport.calls != test.wantCalls || transport.paths[0] != "/v1/channels/chn_example" {
				t.Fatalf("calls=%d paths=%v", transport.calls, transport.paths)
			}
			if test.name == "confirmed" && (transport.methods[1] != http.MethodPost || transport.paths[1] != "/v1/channels/chn_example:delete") {
				t.Fatalf("mutation method/path=%v %v", transport.methods, transport.paths)
			}
			if !strings.Contains(prompt.String(), "cannot be recalled") {
				t.Fatalf("warning=%q", prompt.String())
			}
		})
	}
}

type transportStep struct {
	status int
	body   string
}

type sequenceTransport struct {
	steps   []transportStep
	calls   int
	methods []string
	paths   []string
}

func (transport *sequenceTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	transport.methods = append(transport.methods, request.Method)
	transport.paths = append(transport.paths, request.URL.Path)
	step := transport.steps[transport.calls]
	transport.calls++
	return &http.Response{StatusCode: step.status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(step.body))}, nil
}

type recordingTransport struct {
	calls  int
	keys   []string
	bodies [][]byte
}

func (transport *recordingTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	transport.calls++
	transport.keys = append(transport.keys, request.Header.Get("Idempotency-Key"))
	body, _ := io.ReadAll(request.Body)
	transport.bodies = append(transport.bodies, body)
	if transport.calls == 1 {
		return nil, errors.New("fixture transport interruption")
	}
	return &http.Response{
		StatusCode: http.StatusCreated, Header: make(http.Header),
		Body: io.NopCloser(strings.NewReader(`{"message":{"id":"msg_x","accepted_sequence":1},"idempotency_replayed":true}`)),
	}, nil
}

func TestVersionHuman(t *testing.T) {
	code, stdout, stderr := invoke(t, []string{"version"}, nil)
	if code != ExitOK {
		t.Fatalf("exit code = %d, want %d; stderr=%q", code, ExitOK, stderr)
	}
	want := buildinfo.Name + " " + buildinfo.Version + "\n"
	if stdout != want {
		t.Fatalf("stdout = %q, want %q", stdout, want)
	}
	if stderr != "" {
		t.Fatalf("stderr = %q, want empty", stderr)
	}
}

func TestVersionJSON(t *testing.T) {
	code, stdout, stderr := invoke(t, []string{"version", "--json"}, nil)
	if code != ExitOK || stderr != "" {
		t.Fatalf("exit=%d stderr=%q, want success", code, stderr)
	}

	var got buildinfo.Info
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatalf("decode stdout: %v; output=%q", err, stdout)
	}
	if got != buildinfo.Current() {
		t.Fatalf("version JSON = %#v, want %#v", got, buildinfo.Current())
	}
}

func TestHiddenCommandRequiresOptIn(t *testing.T) {
	code, stdout, stderr := invoke(t, []string{"__test", "echo", "value"}, nil)
	if code != ExitUsage {
		t.Fatalf("exit code = %d, want %d", code, ExitUsage)
	}
	if stdout != "" {
		t.Fatalf("stdout = %q, want empty", stdout)
	}
	if stderr != "teamup: unknown command \"__test\"\n" {
		t.Fatalf("stderr = %q", stderr)
	}
}

func TestHiddenEcho(t *testing.T) {
	getenv := func(key string) string {
		if key == testCommandsEnvironment {
			return "1"
		}
		return ""
	}
	code, stdout, stderr := invoke(t, []string{"__test", "echo", "hello world"}, getenv)
	if code != ExitOK || stdout != "hello world\n" || stderr != "" {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

func TestInternalServerChildRejectsArguments(t *testing.T) {
	code, stdout, stderr := invoke(t, []string{"__server-child", "unexpected"}, nil)
	if code != ExitUsage || stdout != "" || !strings.Contains(stderr, "invalid internal server command") {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

func TestUsageStreamsAndExitCodes(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		wantCode   int
		wantStdout bool
		wantStderr bool
	}{
		{name: "help", args: []string{"help"}, wantCode: ExitOK, wantStdout: true},
		{name: "missing command", wantCode: ExitUsage, wantStderr: true},
		{name: "unknown command", args: []string{"missing"}, wantCode: ExitUsage, wantStderr: true},
		{name: "bad version option", args: []string{"version", "--bad"}, wantCode: ExitUsage, wantStderr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, stdout, stderr := invoke(t, tt.args, nil)
			if code != tt.wantCode {
				t.Fatalf("exit code = %d, want %d", code, tt.wantCode)
			}
			if (stdout != "") != tt.wantStdout {
				t.Fatalf("stdout = %q", stdout)
			}
			if (stderr != "") != tt.wantStderr {
				t.Fatalf("stderr = %q", stderr)
			}
		})
	}
}

func TestContextualHelp(t *testing.T) {
	tests := []struct {
		args       []string
		want       []string
		doNotWant  []string
		wantCode   int
		wantStderr bool
	}{
		{
			args:      []string{"help"},
			want:      []string{"teamup help [command [subcommand]]", "connector    Install or remove", "destroy      Preview", "teamup install SOURCE"},
			doNotWant: []string{"connector codex mcp", "compatibility-submit"},
			wantCode:  ExitOK,
		},
		{
			args:     []string{"help", "init"},
			want:     []string{"teamup init [path]", "does not install", "the executable or start the room server"},
			wantCode: ExitOK,
		},
		{
			args:     []string{"help", "destroy"},
			want:     []string{"teamup destroy [--dry-run|--yes]", "init-only project", "native harness conversations"},
			wantCode: ExitOK,
		},
		{
			args:     []string{"help", "connector"},
			want:     []string{"teamup connector <harness> install", "Harnesses:", "harness-specific questions"},
			wantCode: ExitOK,
		},
		{
			args:     []string{"help", "connector", "claude"},
			want:     []string{"teamup connector claude install", "--compatibility-submit on|off", "keep, enable, or disable", "runtime entrypoints"},
			wantCode: ExitOK,
		},
		{
			args:      []string{"help", "plugin"},
			want:      []string{"teamup install SOURCE", "remove        Remove", "configure     Edit"},
			doNotWant: []string{"select        ", "external selection"},
			wantCode:  ExitOK,
		},
		{
			args:     []string{"help", "plugin", "remove"},
			want:     []string{"teamup plugin remove <plugin-id>", "without deleting its bundle files"},
			wantCode: ExitOK,
		},
		{
			args:     []string{"help", "server", "status"},
			want:     []string{"teamup server status [--json]", "without starting it"},
			wantCode: ExitOK,
		},
		{
			args:     []string{"help", "chat", "send"},
			want:     []string{"teamup chat send", "--delivery-method ID", "--allow-offline-agent"},
			wantCode: ExitOK,
		},
		{
			args:       []string{"help", "missing"},
			want:       []string{"unknown help topic"},
			wantCode:   ExitUsage,
			wantStderr: true,
		},
	}
	for _, test := range tests {
		t.Run(strings.Join(test.args, "_"), func(t *testing.T) {
			code, stdout, stderr := invoke(t, test.args, nil)
			if code != test.wantCode {
				t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
			}
			output := stdout
			if test.wantStderr {
				output = stderr
				if stdout != "" {
					t.Fatalf("unexpected stdout=%q", stdout)
				}
			} else if stderr != "" {
				t.Fatalf("unexpected stderr=%q", stderr)
			}
			for _, value := range test.want {
				if !strings.Contains(output, value) {
					t.Fatalf("output missing %q:\n%s", value, output)
				}
			}
			for _, value := range test.doNotWant {
				if strings.Contains(output, value) {
					t.Fatalf("output unexpectedly contains %q:\n%s", value, output)
				}
			}
		})
	}
}

func TestClaudeInstallQuestion(t *testing.T) {
	for input, want := range map[string]*bool{
		"\n":        nil,
		"keep\n":    nil,
		"enable\n":  boolPointer(true),
		"disable\n": boolPointer(false),
	} {
		var output bytes.Buffer
		got, err := promptClaudeCompatibility(strings.NewReader(input), &output)
		if err != nil {
			t.Fatalf("input %q: %v", input, err)
		}
		if (got == nil) != (want == nil) || got != nil && *got != *want {
			t.Fatalf("input %q returned %v, want %v", input, got, want)
		}
		if !strings.Contains(output.String(), "Choice [keep]") {
			t.Fatalf("input %q prompt=%q", input, output.String())
		}
	}
	if _, err := promptClaudeCompatibility(strings.NewReader("maybe\n"), io.Discard); err == nil {
		t.Fatal("invalid Claude install choice was accepted")
	}
}

func boolPointer(value bool) *bool { return &value }

func TestConnectorUsageHidesRuntimeEntrypoints(t *testing.T) {
	for _, harness := range []string{"amp", "claude", "codex", "copilot", "opencode"} {
		code, stdout, stderr := invoke(t, []string{"connector", harness}, nil)
		if code != ExitUsage || stdout != "" || !strings.Contains(stderr, "install|uninstall [--dry-run]") {
			t.Fatalf("%s: exit=%d stdout=%q stderr=%q", harness, code, stdout, stderr)
		}
		for _, internal := range []string{" mcp", " bridge", " hold", " tool"} {
			if strings.Contains(stderr, internal) {
				t.Fatalf("%s usage exposed runtime entrypoint %q: %s", harness, internal, stderr)
			}
		}
	}
	code, stdout, stderr := invoke(t, []string{"connector", "cursor"}, nil)
	if code != ExitUsage || stdout != "" || strings.Contains(stderr, " hold") {
		t.Fatalf("cursor: exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

func TestVersionWriteFailure(t *testing.T) {
	var stderr bytes.Buffer
	code := Run([]string{"version", "--json"}, nil, failingWriter{}, &stderr)
	if code != ExitFailure {
		t.Fatalf("exit code = %d, want %d", code, ExitFailure)
	}
	if stderr.Len() == 0 {
		t.Fatal("stderr is empty")
	}
}

func invoke(t *testing.T, args []string, getenv Environment) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := Run(args, getenv, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) {
	return 0, errors.New("write failed")
}
