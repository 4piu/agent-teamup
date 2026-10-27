//go:build linux

package conformance

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type conformanceHarness struct {
	root, teamup, manager, fixture string
	env                            []string
}

func newConformanceHarness(t *testing.T) *conformanceHarness {
	t.Helper()
	root := t.TempDir()
	teamup := filepath.Join(root, "teamup")
	manager := filepath.Join(root, "teamup-manager")
	fixture := filepath.Join(root, "fixture-connector")
	buildBinary(t, "..", teamup, "./cmd/teamup-core")
	buildBinary(t, "..", manager, "./cmd/teamup")
	buildBinary(t, filepath.Join("fixture-connector"), fixture, ".")
	home := filepath.Join(root, "home")
	runtimeDir, err := os.MkdirTemp("", "teamup-r4-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(runtimeDir) })
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(runtimeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Processes the test starts make their private socket directories under
	// TMPDIR (the session manager's tu-sm-*). A process the test kills cannot
	// remove its own, so each test gets a short TMPDIR of its own, removed
	// after every process the test started has been stopped. Short, because
	// Unix socket paths under it are bounded.
	tmpDir, err := os.MkdirTemp("", "tu-t")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmpDir) })
	env := append(os.Environ(),
		"HOME="+home,
		"XDG_CONFIG_HOME="+filepath.Join(root, "config"),
		"XDG_DATA_HOME="+filepath.Join(root, "data"),
		"XDG_STATE_HOME="+filepath.Join(root, "state"),
		"XDG_RUNTIME_DIR="+runtimeDir,
		"TMPDIR="+tmpDir,
		// This enables only the guarded fixture.local bootstrap policy. The
		// conformance client never calls /_test or hidden CLI commands.
		"TEAMUP_ENABLE_TEST_COMMANDS=1",
		"TEAMUP_TEST_IDLE_GRACE=2s",
		"TEAMUP_TEST_IDLE_TIMEOUT=2s",
		"TEAMUP_TEST_EFFECT_DRAIN=500ms",
		"TEAMUP_TEST_SHUTDOWN_BUDGET=1200ms",
	)
	return &conformanceHarness{root: root, teamup: teamup, manager: manager, fixture: fixture, env: env}
}

// installBundle selects a complete local bundle through the public manager.
// Most process fixtures generate their manifest and binary in a private test
// directory; notices are added here so that directory is installable as-is.
func (harness *conformanceHarness) installBundle(t *testing.T, project, manifestPath string) {
	t.Helper()
	bundle := filepath.Dir(manifestPath)
	notices := filepath.Join(bundle, "THIRD_PARTY_NOTICES.txt")
	if _, err := os.Lstat(notices); os.IsNotExist(err) {
		if err := os.WriteFile(notices, []byte("Test fixture has no third-party dependencies.\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	} else if err != nil {
		t.Fatal(err)
	}
	command := exec.Command(harness.manager, "install", bundle)
	command.Dir, command.Env = project, harness.env
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("install fixture bundle %s: %v\n%s", bundle, err, output)
	}
}

func buildBinary(t *testing.T, directory, output string, target ...string) {
	t.Helper()
	arguments := append([]string{"build", "-o", output}, target...)
	command := exec.Command("go", arguments...)
	command.Dir = directory
	command.Env = append(os.Environ(), "GOWORK=off", "GOPROXY=off", "GOSUMDB=off", "CGO_ENABLED=0")
	data, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("offline build in %s: %v\n%s", directory, err, data)
	}
}

func (harness *conformanceHarness) run(t *testing.T, directory string, arguments ...string) []byte {
	t.Helper()
	command := exec.Command(harness.executableFor(directory), arguments...)
	command.Dir, command.Env = directory, harness.env
	data, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("teamup %v: %v\n%s", arguments, err, data)
	}
	return data
}

func (harness *conformanceHarness) runResult(directory string, arguments ...string) ([]byte, error) {
	command := exec.Command(harness.executableFor(directory), arguments...)
	command.Dir, command.Env = directory, harness.env
	return command.CombinedOutput()
}

func (harness *conformanceHarness) executableFor(directory string) string {
	selected := filepath.Join(directory, ".teamup", "bin", "teamup-core")
	if info, err := os.Lstat(selected); err == nil && info.Mode().IsRegular() {
		return selected
	}
	return harness.teamup // Used only for pre-install project initialization.
}

func (harness *conformanceHarness) runtimeHTTP(t *testing.T, project string) *http.Client {
	t.Helper()
	value := decodeObject(t, harness.run(t, project, "server", "ensure", "--json"))
	socket, _ := value["socket_path"].(string)
	if socket == "" {
		t.Fatalf("runtime discovery has no socket: %#v", value)
	}
	transport := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	return &http.Client{Transport: transport, Timeout: time.Second}
}

func (harness *conformanceHarness) project(t *testing.T, name string) string {
	t.Helper()
	project := filepath.Join(harness.root, name)
	if err := os.Mkdir(project, 0o700); err != nil {
		t.Fatal(err)
	}
	harness.run(t, harness.root, "init", project)
	// These flows verify native wake, read and acknowledge routing, not the
	// normal-delay countdown, so each admission must wake without a 60s wait.
	setProjectIntSetting(t, project, "normal_delay_ms", 0)
	install := exec.Command(harness.manager, "install", harness.teamup)
	install.Dir = project
	install.Env = append([]string{}, harness.env...)
	if output, err := install.CombinedOutput(); err != nil {
		t.Fatalf("install project executable: %v\n%s", err, output)
	}
	t.Cleanup(func() {
		command := exec.Command(harness.executableFor(project), "server", "down", "--force")
		command.Dir, command.Env = project, harness.env
		_ = command.Run()
	})
	return project
}

func setProjectIntSetting(t *testing.T, project, name string, value int64) {
	t.Helper()
	path := filepath.Join(project, ".teamup", "config", "settings.json")
	document := map[string]any{"format_version": 2}
	if data, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(data, &document); err != nil {
			t.Fatal(err)
		}
	} else if !os.IsNotExist(err) {
		t.Fatal(err)
	}
	document[name] = value
	data, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

type fixtureProcess struct {
	t       *testing.T
	command *exec.Cmd
	stdin   io.WriteCloser
	stderr  bytes.Buffer
	mu      sync.Mutex
	waiters map[string]chan fixtureEnvelope
	events  []fixtureEnvelope
	wake    chan struct{}
	readErr chan error
	done    chan struct{}
	counter atomic.Int64 // unique request IDs for generated commands
}

type fixtureEnvelope struct {
	Type      string          `json:"type"`
	RequestID string          `json:"request_id"`
	Subject   string          `json:"subject"`
	OK        *bool           `json:"ok"`
	Event     string          `json:"event"`
	Gate      string          `json:"gate"`
	Kind      string          `json:"kind"`
	Boundary  string          `json:"boundary"`
	Result    json.RawMessage `json:"result"`
	Error     *struct {
		Code, Message string
	} `json:"error"`
}

type commandResult struct {
	data []byte
	err  error
}

type externalAPI struct {
	t      *testing.T
	client *http.Client
}

func (harness *conformanceHarness) api(t *testing.T, project string) *externalAPI {
	return &externalAPI{t: t, client: harness.runtimeHTTP(t, project)}
}

// joinAndBootstrap is a BYOC agent attach after P3: explicit join
// (enrollment only), then the reattach-only bootstrap.
func (api *externalAPI) joinAndBootstrap(body map[string]any) (int, map[string]any) {
	api.t.Helper()
	join := map[string]any{"idempotency_key": "fixture-join"}
	for key, value := range body {
		join[key] = value
	}
	if status, joined := api.request(http.MethodPost, "/v1/sessions/agent:join", join, ""); status != http.StatusOK || joined["outcome"] != "enrolled" {
		api.t.Fatalf("agent join status=%d response=%#v", status, joined)
	}
	return api.request(http.MethodPost, "/v1/sessions/agent", body, "")
}

func (api *externalAPI) request(method, path string, body any, handle string) (int, map[string]any) {
	return api.requestHeaders(method, path, body, handle, nil)
}

func (api *externalAPI) requestHeaders(method, path string, body any, handle string, headers map[string]string) (int, map[string]any) {
	api.t.Helper()
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			api.t.Fatal(err)
		}
		reader = bytes.NewReader(data)
	}
	request, err := http.NewRequest(method, "http://teamup.local"+path, reader)
	if err != nil {
		api.t.Fatal(err)
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if handle != "" {
		request.Header.Set("Authorization", "TeamupSession "+handle)
	}
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	response, err := api.client.Do(request)
	if err != nil {
		api.t.Fatalf("public API %s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, 2<<20))
	if err != nil {
		api.t.Fatal(err)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return response.StatusCode, map[string]any{}
	}
	return response.StatusCode, decodeObject(api.t, data)
}

func (api *externalAPI) operator() string {
	api.t.Helper()
	status, response := api.request(http.MethodPost, "/v1/sessions/operator", map[string]any{"attach_human": false}, "")
	if status != http.StatusCreated {
		api.t.Fatalf("operator bootstrap status=%d response=%#v", status, response)
	}
	handle, _ := response["session_handle"].(string)
	if handle == "" {
		api.t.Fatal("operator bootstrap omitted handle")
	}
	return handle
}

func (api *externalAPI) dismiss(memberID, handle string) {
	api.t.Helper()
	status, member := api.request(http.MethodGet, "/v1/members/"+memberID, nil, handle)
	if status != http.StatusOK {
		api.t.Fatalf("member status=%d response=%#v", status, member)
	}
	status, response := api.request(http.MethodPost, "/v1/members/"+memberID+":dismiss", map[string]any{
		"expected_revision": member["revision"], "confirm": true,
		"options": map[string]any{"delete_native_session": false}, "idempotency_key": "conformance-dismiss-" + memberID,
	}, handle)
	if status != http.StatusOK || response["result"] != "dismissed" {
		api.t.Fatalf("dismiss status=%d response=%#v", status, response)
	}
}

func (api *externalAPI) updateInstruction(channelID, text, handle string) {
	api.t.Helper()
	status, response := api.request(http.MethodPut, "/v1/channels/"+channelID+"/instructions",
		map[string]any{"expected_revision": 0, "text": text}, handle)
	if status != http.StatusOK {
		api.t.Fatalf("instruction update status=%d response=%#v", status, response)
	}
}

func (harness *conformanceHarness) startFixture(t *testing.T, project, stateDir string) *fixtureProcess {
	t.Helper()
	command := exec.Command(harness.fixture, "--teamup", harness.executableFor(project), "--project", project, "--state-dir", stateDir)
	command.Dir, command.Env = project, harness.env
	stdin, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	process := &fixtureProcess{t: t, command: command, stdin: stdin, waiters: make(map[string]chan fixtureEnvelope),
		wake: make(chan struct{}, 1), readErr: make(chan error, 1), done: make(chan struct{})}
	command.Stderr = &process.stderr
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	go process.readOutput(stdout)
	go func() {
		_ = command.Wait()
		close(process.done)
	}()
	t.Cleanup(func() { process.stop() })
	return process
}

func (process *fixtureProcess) readOutput(reader io.Reader) {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 4096), 128<<10)
	for scanner.Scan() {
		var envelope fixtureEnvelope
		if err := json.Unmarshal(scanner.Bytes(), &envelope); err != nil {
			process.readErr <- err
			return
		}
		process.mu.Lock()
		waiter := process.waiters[envelope.RequestID]
		if envelope.Type != "response" || waiter == nil {
			process.events = append(process.events, envelope)
			select {
			case process.wake <- struct{}{}:
			default:
			}
		}
		process.mu.Unlock()
		if envelope.Type == "response" && waiter != nil {
			waiter <- envelope
		}
	}
	process.readErr <- scanner.Err()
}

func (process *fixtureProcess) request(value map[string]any) fixtureEnvelope {
	process.t.Helper()
	response := process.requestResult(value)
	if response.OK == nil || !*response.OK {
		requestID, _ := value["request_id"].(string)
		if response.Error != nil {
			process.t.Fatalf("fixture command %q failed: %s: %s", requestID, response.Error.Code, response.Error.Message)
		}
		process.t.Fatalf("fixture command %q failed without error", requestID)
	}
	return response
}

func (process *fixtureProcess) requestResult(value map[string]any) fixtureEnvelope {
	process.t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		process.t.Fatal(err)
	}
	requestID, _ := value["request_id"].(string)
	waiter := make(chan fixtureEnvelope, 1)
	process.mu.Lock()
	if _, exists := process.waiters[requestID]; exists {
		process.mu.Unlock()
		process.t.Fatalf("duplicate in-flight fixture request %q", requestID)
	}
	process.waiters[requestID] = waiter
	_, err = process.stdin.Write(append(data, '\n'))
	process.mu.Unlock()
	if err != nil {
		process.t.Fatalf("write fixture control: %v; stderr=%s", err, process.stderr.String())
	}
	defer func() {
		process.mu.Lock()
		delete(process.waiters, requestID)
		process.mu.Unlock()
	}()
	select {
	case response := <-waiter:
		return response
	case readErr := <-process.readErr:
		process.t.Fatalf("fixture stdout closed: %v; stderr=%s", readErr, process.stderr.String())
	case <-time.After(6 * time.Second):
		process.t.Fatalf("fixture request %q timed out; stderr=%s", requestID, process.stderr.String())
	}
	return fixtureEnvelope{}
}

func (process *fixtureProcess) waitGate(requestID, subject, gate string) fixtureEnvelope {
	process.t.Helper()
	deadline := time.NewTimer(6 * time.Second)
	defer deadline.Stop()
	for {
		process.mu.Lock()
		for index, event := range process.events {
			if event.Type == "event" && event.RequestID == requestID && event.Subject == subject &&
				event.Event == "gate_reached" && event.Gate == gate {
				process.events = append(process.events[:index], process.events[index+1:]...)
				process.mu.Unlock()
				return event
			}
		}
		process.mu.Unlock()
		select {
		case <-process.wake:
		case readErr := <-process.readErr:
			process.t.Fatalf("fixture stdout closed awaiting %s: %v; stderr=%s", gate, readErr, process.stderr.String())
		case <-deadline.C:
			process.t.Fatalf("fixture gate %s timed out; stderr=%s", gate, process.stderr.String())
		}
	}
}

func (process *fixtureProcess) kill() {
	process.t.Helper()
	select {
	case <-process.done:
		return
	default:
	}
	if process.command.Process != nil {
		_ = process.command.Process.Kill()
	}
	<-process.done
}

func (process *fixtureProcess) waitExit(timeout time.Duration) bool {
	process.t.Helper()
	select {
	case <-process.done:
		return true
	case <-time.After(timeout):
		return false
	}
}

func (process *fixtureProcess) stop() {
	if process.command.Process == nil {
		return
	}
	select {
	case <-process.done:
		return
	default:
	}
	func() {
		defer func() { _ = recover() }()
		_ = process.stdin.Close()
	}()
	select {
	case <-process.done:
	case <-time.After(time.Second):
		_ = process.command.Process.Kill()
		<-process.done
	}
}

func decodeObject(t *testing.T, data []byte) map[string]any {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var value map[string]any
	if err := decoder.Decode(&value); err != nil {
		t.Fatalf("decode JSON: %v; data=%s", err, data)
	}
	return value
}

func memberIDFromAttach(t *testing.T, response fixtureEnvelope) string {
	t.Helper()
	value := decodeObject(t, response.Result)
	id, _ := value["member_id"].(string)
	if id == "" {
		t.Fatalf("attach response has no member ID: %s", response.Result)
	}
	return id
}

func attachAndPublish(t *testing.T, fixture *fixtureProcess, subject string, routes ...string) string {
	t.Helper()
	attached := fixture.request(map[string]any{"request_id": "attach-" + subject, "subject": subject,
		"command": "attach", "display_name": strings.ToUpper(subject[:1]) + subject[1:]})
	memberID := memberIDFromAttach(t, attached)
	publishRoutes(t, fixture, subject, "idle", routes...)
	return memberID
}

// reconnectAndPublish reattaches an existing subject (a new session, which is
// a wake reset) and publishes its native routes.
func reconnectAndPublish(t *testing.T, fixture *fixtureProcess, subject, memberID string, routes ...string) {
	t.Helper()
	reconnected := fixture.do(subject, "reconnect", map[string]any{"display_name": strings.ToUpper(subject[:1]) + subject[1:]})
	if got := memberIDFromAttach(t, reconnected); got != memberID {
		t.Fatalf("reconnect replaced identity: got %s want %s", got, memberID)
	}
	publishRoutes(t, fixture, subject, "idle", routes...)
}

func publishRoutes(t *testing.T, fixture *fixtureProcess, subject, status string, routes ...string) {
	t.Helper()
	support := map[string]any{"start": false, "queue": false, "steer": false, "interrupt": false}
	for _, route := range routes {
		support[route] = true
	}
	fixture.do(subject, "publish_status", map[string]any{"status": status, "native_support": support})
}

func firstChannelID(t *testing.T, harness *conformanceHarness, project string) string {
	t.Helper()
	channels := decodeObject(t, harness.run(t, project, "chat", "channels", "--json"))
	values, ok := channels["channels"].([]any)
	if !ok || len(values) != 1 {
		t.Fatalf("channels=%#v", channels)
	}
	id, _ := values[0].(map[string]any)["id"].(string)
	if id == "" {
		t.Fatalf("channel has no ID: %#v", values[0])
	}
	return id
}

func sendAdmission(t *testing.T, harness *conformanceHarness, project, memberID, priority string) map[string]any {
	t.Helper()
	raw := harness.run(t, project, "chat", "send", "--channel", firstChannelID(t, harness, project), "--to", memberID,
		"--text", "fixture delivery", "--priority", priority, "--json")
	return decodeObject(t, raw)
}

// do sends one fixture control command with a generated request ID and
// requires success.
func (process *fixtureProcess) do(subject, name string, fields map[string]any) fixtureEnvelope {
	process.t.Helper()
	value := map[string]any{"request_id": fmt.Sprintf("%s-%s-%d", name, subject, process.counter.Add(1)),
		"subject": subject, "command": name}
	for key, field := range fields {
		value[key] = field
	}
	return process.request(value)
}

// waitEvent consumes the next unsolicited fixture event with this name.
func (process *fixtureProcess) waitEvent(subject, name string) fixtureEnvelope {
	process.t.Helper()
	deadline := time.NewTimer(6 * time.Second)
	defer deadline.Stop()
	for {
		process.mu.Lock()
		for index, event := range process.events {
			if event.Type == "event" && event.Subject == subject && event.Event == name {
				process.events = append(process.events[:index], process.events[index+1:]...)
				process.mu.Unlock()
				return event
			}
		}
		process.mu.Unlock()
		select {
		case <-process.wake:
		case readErr := <-process.readErr:
			process.t.Fatalf("fixture stdout closed awaiting %s: %v; stderr=%s", name, readErr, process.stderr.String())
		case <-deadline.C:
			process.t.Fatalf("fixture event %s timed out; stderr=%s", name, process.stderr.String())
		}
	}
}

// try is do without requiring success.
func (process *fixtureProcess) try(subject, name string, fields map[string]any) fixtureEnvelope {
	process.t.Helper()
	value := map[string]any{"request_id": fmt.Sprintf("%s-%s-%d", name, subject, process.counter.Add(1)),
		"subject": subject, "command": name}
	for key, field := range fields {
		value[key] = field
	}
	return process.requestResult(value)
}

// readInbox plays the agent reading its own inbox (unread only; never an
// acknowledgment).
func (process *fixtureProcess) readInbox(subject string) map[string]any {
	process.t.Helper()
	return decodeObject(process.t, process.do(subject, "read_inbox", nil).Result)
}

func (process *fixtureProcess) acknowledge(subject string, ids ...string) []any {
	process.t.Helper()
	result := decodeObject(process.t, process.do(subject, "acknowledge", map[string]any{"ids": ids}).Result)
	items, ok := result["items"].([]any)
	if !ok || len(items) != len(ids) {
		process.t.Fatalf("acknowledge items=%#v", result)
	}
	return items
}

func inboxMessages(t *testing.T, inbox map[string]any) []map[string]any {
	t.Helper()
	values, ok := inbox["messages"].([]any)
	if !ok {
		t.Fatalf("inbox page has no messages list: %#v", inbox)
	}
	messages := make([]map[string]any, 0, len(values))
	for _, value := range values {
		messages = append(messages, value.(map[string]any))
	}
	return messages
}

func inboxIDs(t *testing.T, inbox map[string]any) []string {
	t.Helper()
	var ids []string
	for _, message := range inboxMessages(t, inbox) {
		id, _ := message["id"].(string)
		ids = append(ids, id)
	}
	return ids
}

func ledgerRecords(t *testing.T, fixture *fixtureProcess, subject string) []any {
	t.Helper()
	response := fixture.request(map[string]any{"request_id": "ledger-" + subject, "subject": subject, "command": "ledger"})
	value := decodeObject(t, response.Result)
	records, ok := value["records"].([]any)
	if !ok {
		t.Fatalf("ledger=%s", response.Result)
	}
	return records
}

// waitWakes polls the fixture's native-effect ledger until it holds exactly
// want wake submissions for subject. Wake-ups reach the fixture in stream
// order and are submitted in order, so a later expected wake also proves that
// no unexpected earlier wake was submitted.
func waitWakes(t *testing.T, fixture *fixtureProcess, subject string, want int) []map[string]any {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		records := ledgerRecords(t, fixture, subject)
		if len(records) > want {
			t.Fatalf("subject %s has %d wake submissions, want %d: %#v", subject, len(records), want, records)
		}
		if len(records) == want {
			result := make([]map[string]any, 0, len(records))
			for _, record := range records {
				result = append(result, record.(map[string]any))
			}
			return result
		}
		if time.Now().After(deadline) {
			t.Fatalf("subject %s reached %d of %d wake submissions: %#v", subject, len(records), want, records)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func assertWake(t *testing.T, record map[string]any, kind, reason, boundary string, unreadTotal, unreadPriority int) {
	t.Helper()
	if record["kind"] != kind || record["reason"] != reason || record["boundary"] != boundary ||
		record["unread_total"] != json.Number(strconv.Itoa(unreadTotal)) || record["unread_priority"] != json.Number(strconv.Itoa(unreadPriority)) ||
		record["summary"] != fmt.Sprintf("Teamup: %d unread (%d priority); read your inbox.", unreadTotal, unreadPriority) {
		t.Fatalf("wake record=%#v, want kind=%s reason=%s boundary=%s unread=%d priority=%d",
			record, kind, reason, boundary, unreadTotal, unreadPriority)
	}
}

// mailboxRoom is the public view used by the fixture tests: an operator
// session attached to the project human, who sends messages and observes read
// state through the public HTTP API.
type mailboxRoom struct {
	t                        *testing.T
	api                      *externalAPI
	handle, humanID, channel string
}

func newMailboxRoom(t *testing.T, harness *conformanceHarness, project string) *mailboxRoom {
	t.Helper()
	api := harness.api(t, project)
	api.client.Timeout = 3 * time.Second
	status, operator := api.request(http.MethodPost, "/v1/sessions/operator", map[string]any{"attach_human": true}, "")
	handle, _ := operator["session_handle"].(string)
	human, _ := operator["member"].(map[string]any)
	humanID, _ := human["id"].(string)
	if status != http.StatusCreated || handle == "" || humanID == "" {
		t.Fatalf("attached operator: %d %#v", status, operator)
	}
	status, channels := api.request(http.MethodGet, "/v1/channels", nil, handle)
	values, _ := channels["channels"].([]any)
	if status != http.StatusOK || len(values) == 0 {
		t.Fatalf("channels: %d %#v", status, channels)
	}
	channel, _ := values[0].(map[string]any)["id"].(string)
	return &mailboxRoom{t: t, api: api, handle: handle, humanID: humanID, channel: channel}
}

// send admits one message from the attached human. The response returns at
// durable admission and carries read state, never recipient results.
func (room *mailboxRoom) send(key, priority, text string, recipients ...string) map[string]any {
	room.t.Helper()
	status, response := room.api.requestHeaders(http.MethodPost, "/v1/messages", map[string]any{"channel_id": room.channel,
		"recipient_member_ids": recipients, "priority": priority, "content": map[string]any{"format": "text/plain", "text": text}},
		room.handle, map[string]string{"Idempotency-Key": key})
	if status != http.StatusCreated && status != http.StatusOK {
		room.t.Fatalf("send %s: %d %#v", key, status, response)
	}
	if replayed, _ := response["idempotency_replayed"].(bool); replayed != (status == http.StatusOK) {
		room.t.Fatalf("send %s replay flag does not match status %d: %#v", key, status, response)
	}
	return response
}

// detach retires a crashed connector's still-current session, as an operator
// does before the connector reattaches; the crashed process never closed it.
func (room *mailboxRoom) detach(memberID string) {
	room.t.Helper()
	status, member := room.api.request(http.MethodGet, "/v1/members/"+memberID, nil, room.handle)
	if status != http.StatusOK {
		room.t.Fatalf("member %s: %d %#v", memberID, status, member)
	}
	status, response := room.api.request(http.MethodPost, "/v1/members/"+memberID+":detach-current-session",
		map[string]any{"expected_revision": member["revision"]}, room.handle)
	if status != http.StatusOK {
		room.t.Fatalf("detach %s: %d %#v", memberID, status, response)
	}
}

func (room *mailboxRoom) message(id string) map[string]any {
	room.t.Helper()
	status, message := room.api.request(http.MethodGet, "/v1/messages/"+id, nil, room.handle)
	if status != http.StatusOK {
		room.t.Fatalf("message %s: %d %#v", id, status, message)
	}
	return message
}

// admittedMessage checks a send response against the mailbox wire: no
// recipient results, one unread read-state item per recipient in order.
func admittedMessage(t *testing.T, admission map[string]any, recipients ...string) map[string]any {
	t.Helper()
	if _, present := admission["recipient_results"]; present {
		t.Fatalf("send response still carries recipient results: %#v", admission)
	}
	message, _ := admission["message"].(map[string]any)
	if id, _ := message["id"].(string); id == "" {
		t.Fatalf("send response has no message: %#v", admission)
	}
	states, _ := message["read_state"].([]any)
	if len(states) != len(recipients) {
		t.Fatalf("read_state=%#v want recipients %v", message["read_state"], recipients)
	}
	// read_state lists every recipient once; its order is not the request order.
	unread := map[string]bool{}
	for _, value := range states {
		state, _ := value.(map[string]any)
		if member, _ := state["member_id"].(string); state["state"] == "unread" {
			unread[member] = true
		}
	}
	for _, recipient := range recipients {
		if !unread[recipient] {
			t.Fatalf("read_state=%#v want %s unread", message["read_state"], recipient)
		}
	}
	return message
}

func readState(t *testing.T, message map[string]any, memberID string) map[string]any {
	t.Helper()
	states, _ := message["read_state"].([]any)
	for _, value := range states {
		state := value.(map[string]any)
		if state["member_id"] == memberID {
			return state
		}
	}
	t.Fatalf("message %v has no read state for %s: %#v", message["id"], memberID, message["read_state"])
	return nil
}

func stringField(t *testing.T, value map[string]any, name string) string {
	t.Helper()
	field, _ := value[name].(string)
	if field == "" {
		t.Fatalf("%s is missing: %#v", name, value)
	}
	return field
}

func jsonBytes(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// TestFixtureConnectorHappyPath maps to diagram A: send to an idle agent,
// content-free wake-up, inbox read, explicit acknowledgment.
func TestFixtureConnectorHappyPath(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping external connector fixture")
	}
	harness := newConformanceHarness(t)
	project := harness.project(t, "fixture-happy")
	stateDir := filepath.Join(harness.root, "fixture-state-happy")
	fixture := harness.startFixture(t, project, stateDir)
	memberID := attachAndPublish(t, fixture, "alpha", "start", "queue")
	room := newMailboxRoom(t, harness, project)

	const text = "happy path body that a wake-up never carries"
	sent := room.send("happy-1", "normal", text, memberID)
	if sent["idempotency_replayed"] != false {
		t.Fatalf("first send replayed: %#v", sent)
	}
	messageID := stringField(t, admittedMessage(t, sent, memberID), "id")

	wakes := waitWakes(t, fixture, "alpha", 1)
	assertWake(t, wakes[0], "normal", "admission", "start", 1, 0)
	if bytes.Contains(jsonBytes(t, wakes[0]), []byte(text)) {
		t.Fatalf("wake-up carried message content: %#v", wakes[0])
	}

	inbox := fixture.readInbox("alpha")
	messages := inboxMessages(t, inbox)
	if len(messages) != 1 || messages[0]["id"] != messageID || inbox["unread_total"] != json.Number("1") ||
		messages[0]["content"].(map[string]any)["text"] != text {
		t.Fatalf("inbox=%#v", inbox)
	}
	if state := readState(t, room.message(messageID), memberID); state["state"] != "unread" {
		t.Fatalf("reading acknowledged the entry: %#v", state)
	}

	items := fixture.acknowledge("alpha", messageID)
	item := items[0].(map[string]any)
	acknowledgedAt, _ := item["acknowledged_at"].(string)
	if item["id"] != messageID || item["state"] != "acknowledged" || acknowledgedAt == "" {
		t.Fatalf("acknowledge item=%#v", item)
	}
	shown := room.message(messageID)
	if state := readState(t, shown, memberID); state["state"] != "acknowledged" || state["acknowledged_at"] != acknowledgedAt {
		t.Fatalf("read state after acknowledgment=%#v", state)
	}
	if after := fixture.readInbox("alpha"); len(inboxMessages(t, after)) != 0 || after["unread_total"] != json.Number("0") {
		t.Fatalf("acknowledged entry is still unread: %#v", after)
	}
	for _, public := range [][]byte{jsonBytes(t, sent), jsonBytes(t, shown), harness.run(t, project, "chat", "snapshot", "--json")} {
		for _, forbidden := range []string{"session_handle", "server.sock", "effects.ndjson", "gate_reached"} {
			if bytes.Contains(public, []byte(forbidden)) {
				t.Fatalf("public artifact leaked %q: %s", forbidden, public)
			}
		}
	}
	fixture.request(map[string]any{"request_id": "close-alpha", "subject": "alpha", "command": "close"})
}

// TestFixtureConnectorCrashRaceMatrix covers the mailbox cuts of diagrams
// B, C, D, E, F, H, I and J.
//
// Retired delivery-era subtests (the guarantees they pinned no longer exist):
//   - "competing starts authorize one effect": there is no start authorization.
//   - "crash before native effect resolves unknown without effect", "drain
//     deadline resolves executing without effect", "hard-killed core reconciles
//     executing work on restart": there is no executing state and no
//     outcome_unknown resolution; replaced by the crash and core-restart cuts.
//   - "lost finish response has one effect and terminal truth", "clean drain
//     accepts timely finish": connectors report no finish or receipt.
//   - "racing redelivery creates one successor": the redeliver route is gone.
//   - "dismiss before start/after start commit/before native effect/after
//     native effect/before finish": there are no delivery stages; dismissal
//     now closes the unread entry (diagram E subtest).
//   - "native readiness removed before start retains queued message" and
//     "crash before start leaves pending without effect" are replaced by the
//     pull-only and crash-before-wake subtests.
//
// Wake coverage is committed before the single enqueue, and the harness
// projects run with normal_delay_ms 0, so each admission is its own batch that
// is covered at once. A restart, reattach or crash never re-announces covered
// mail: it stays unread and readable, and only the next batch or an explicit
// read surfaces it. The earlier reset-repair, outstanding-wake suppression and
// coalescing subcases are rewritten to that rule; each one proves the absence
// of a repair wake by the stream order of the next admission's wake.
func TestFixtureConnectorCrashRaceMatrix(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping external connector crash matrix")
	}
	harness := newConformanceHarness(t)
	// setup returns the fixture, its alpha member, the human's room view and
	// the project directory. The fixture state directory is project+"-ledger".
	setup := func(t *testing.T, name string, routes ...string) (*fixtureProcess, string, *mailboxRoom, string) {
		t.Helper()
		project := harness.project(t, name)
		fixture := harness.startFixture(t, project, project+"-ledger")
		memberID := attachAndPublish(t, fixture, "alpha", routes...)
		return fixture, memberID, newMailboxRoom(t, harness, project), project
	}

	t.Run("pull-only route submits no wake and mail stays readable", func(t *testing.T) { // H
		fixture, memberID, room, _ := setup(t, "pull-only")
		first := stringField(t, admittedMessage(t, room.send("pull-1", "normal", "pull first", memberID), memberID), "id")
		if handled := fixture.waitEvent("alpha", "wake_handled"); handled.Kind != "normal" || handled.Boundary != "" {
			t.Fatalf("pull-only route handled the wake as %#v", handled)
		}
		if records := ledgerRecords(t, fixture, "alpha"); len(records) != 0 {
			t.Fatalf("pull-only route submitted a native wake: %#v", records)
		}
		second := stringField(t, admittedMessage(t, room.send("pull-2", "normal", "pull second", memberID), memberID), "id")
		if handled := fixture.waitEvent("alpha", "wake_handled"); handled.Kind != "normal" || handled.Boundary != "" {
			t.Fatalf("second pull-only wake handled as %#v", handled)
		}
		inbox := fixture.readInbox("alpha")
		if ids := inboxIDs(t, inbox); len(ids) != 2 || ids[0] != first || ids[1] != second {
			t.Fatalf("pull-only inbox=%#v", inbox)
		}
		if state := readState(t, room.message(first), memberID); state["state"] != "unread" {
			t.Fatalf("pull-only read changed state: %#v", state)
		}
		// Barrier: with the route switched on, the next wake is the first native
		// submission; wake-ups are handled in stream order.
		fixture.do("alpha", "set_native", map[string]any{"wake_mode": "wakes_idle"})
		room.send("pull-3", "normal", "pull third", memberID)
		assertWake(t, waitWakes(t, fixture, "alpha", 1)[0], "normal", "admission", "start", 3, 0)
	})

	t.Run("crash before wake effect leaves covered mail unread until the next batch", func(t *testing.T) { // D
		fixture, memberID, room, _ := setup(t, "crash-before-wake", "queue")
		fixture.request(map[string]any{"request_id": "pause", "subject": "alpha", "command": "pause", "gate": "before_wake_effect"})
		messageID := stringField(t, admittedMessage(t, room.send("before-1", "normal", "held wake", memberID), memberID), "id")
		if gate := fixture.waitGate("pause", "alpha", "before_wake_effect"); gate.Kind != "normal" {
			t.Fatalf("gate event=%#v", gate)
		}
		fixture.do("alpha", "crash", nil)
		room.detach(memberID)
		if records := ledgerRecords(t, fixture, "alpha"); len(records) != 0 {
			t.Fatalf("interrupted wake recorded a native effect: %#v", records)
		}
		if state := readState(t, room.message(messageID), memberID); state["state"] != "unread" {
			t.Fatalf("crash changed the entry: %#v", state)
		}
		reconnectAndPublish(t, fixture, "alpha", memberID, "queue")
		if ids := inboxIDs(t, fixture.readInbox("alpha")); len(ids) != 1 || ids[0] != messageID {
			t.Fatalf("reattached inbox=%v", ids)
		}
		// Barrier: the held wake was covered before it reached the connector,
		// so reattaching submits nothing. The next admission's wake is the first
		// native submission, and it counts both unread messages.
		room.send("before-2", "normal", "after crash", memberID)
		assertWake(t, waitWakes(t, fixture, "alpha", 1)[0], "normal", "admission", "queue", 2, 0)
	})

	t.Run("crash after wake effect is not repeated after restart", func(t *testing.T) { // D
		fixture, memberID, room, project := setup(t, "crash-after-wake", "queue")
		fixture.request(map[string]any{"request_id": "pause", "subject": "alpha", "command": "pause", "gate": "after_wake_effect"})
		messageID := stringField(t, admittedMessage(t, room.send("after-1", "normal", "woken once", memberID), memberID), "id")
		fixture.waitGate("pause", "alpha", "after_wake_effect")
		assertWake(t, waitWakes(t, fixture, "alpha", 1)[0], "normal", "admission", "queue", 1, 0)
		fixture.kill() // the connector process dies; its session is never closed
		room.detach(memberID)
		restarted := harness.startFixture(t, project, project+"-ledger")
		reconnectAndPublish(t, restarted, "alpha", memberID, "queue")
		if ids := inboxIDs(t, restarted.readInbox("alpha")); len(ids) != 1 || ids[0] != messageID {
			t.Fatalf("restarted inbox=%v", ids)
		}
		// Barrier: the persisted effect is the only submission so far; the next
		// admission's wake follows it directly, with no repair wake between.
		room.send("after-2", "normal", "next batch", memberID)
		wakes := waitWakes(t, restarted, "alpha", 2)
		assertWake(t, wakes[0], "normal", "admission", "queue", 1, 0)
		assertWake(t, wakes[1], "normal", "admission", "queue", 2, 0)
	})

	t.Run("crash after inbox read before acknowledge rereads the same ID", func(t *testing.T) { // D
		fixture, memberID, room, _ := setup(t, "crash-after-read", "queue")
		const text = "acted on but never acknowledged"
		messageID := stringField(t, admittedMessage(t, room.send("read-1", "normal", text, memberID), memberID), "id")
		waitWakes(t, fixture, "alpha", 1)
		if ids := inboxIDs(t, fixture.readInbox("alpha")); len(ids) != 1 || ids[0] != messageID {
			t.Fatalf("first read=%v", ids)
		}
		fixture.do("alpha", "crash", nil)
		room.detach(memberID)
		reconnectAndPublish(t, fixture, "alpha", memberID, "queue")
		// No wake repairs the unacknowledged read; the same ID is read again
		// explicitly.
		reread := inboxMessages(t, fixture.readInbox("alpha"))
		if len(reread) != 1 || reread[0]["id"] != messageID || reread[0]["content"].(map[string]any)["text"] != text {
			t.Fatalf("reread=%#v", reread)
		}
		if item := fixture.acknowledge("alpha", messageID)[0].(map[string]any); item["state"] != "acknowledged" {
			t.Fatalf("acknowledge after reread=%#v", item)
		}
		if state := readState(t, room.message(messageID), memberID); state["state"] != "acknowledged" {
			t.Fatalf("read state=%#v", state)
		}
		// Barrier: the next admission's wake directly follows the first one,
		// so reattaching submitted no repair wake.
		room.send("read-2", "normal", "after acknowledge", memberID)
		assertWake(t, waitWakes(t, fixture, "alpha", 2)[1], "normal", "admission", "queue", 1, 0)
	})

	t.Run("exact send replay creates no second entry or wake", func(t *testing.T) { // J
		fixture, memberID, room, _ := setup(t, "send-replay", "queue")
		first := admittedMessage(t, room.send("replay-key", "normal", "replayed once", memberID), memberID)
		messageID := stringField(t, first, "id")
		waitWakes(t, fixture, "alpha", 1)
		fixture.readInbox("alpha")
		replay := room.send("replay-key", "normal", "replayed once", memberID)
		replayMessage, _ := replay["message"].(map[string]any)
		if replay["idempotency_replayed"] != true || replayMessage["id"] != messageID ||
			readState(t, replayMessage, memberID)["state"] != "unread" {
			t.Fatalf("replay=%#v", replay)
		}
		later := stringField(t, admittedMessage(t, room.send("replay-later", "normal", "barrier", memberID), memberID), "id")
		assertWake(t, waitWakes(t, fixture, "alpha", 2)[1], "normal", "admission", "queue", 2, 0)
		if ids := inboxIDs(t, fixture.readInbox("alpha")); len(ids) != 2 || ids[0] != messageID || ids[1] != later {
			t.Fatalf("inbox after replay=%v", ids)
		}
	})

	t.Run("acknowledge replay after a lost response keeps the first time", func(t *testing.T) { // J
		fixture, memberID, room, _ := setup(t, "ack-replay", "queue")
		messageID := stringField(t, admittedMessage(t, room.send("ack-1", "normal", "ack me", memberID), memberID), "id")
		waitWakes(t, fixture, "alpha", 1)
		fixture.readInbox("alpha")
		lost := decodeObject(t, fixture.do("alpha", "acknowledge", map[string]any{"ids": []string{messageID}, "lose_response": true}).Result)
		if lost["response_lost"] != true {
			t.Fatalf("lost acknowledge=%#v", lost)
		}
		var first string
		deadline := time.Now().Add(5 * time.Second)
		for first == "" {
			state := readState(t, room.message(messageID), memberID)
			if state["state"] == "acknowledged" {
				first, _ = state["acknowledged_at"].(string)
			} else if time.Now().After(deadline) {
				t.Fatalf("lost acknowledgment never committed: %#v", state)
			} else {
				time.Sleep(20 * time.Millisecond)
			}
		}
		item := fixture.acknowledge("alpha", messageID)[0].(map[string]any)
		if item["state"] != "acknowledged" || item["acknowledged_at"] != first {
			t.Fatalf("replayed acknowledgment=%#v first=%s", item, first)
		}
		if state := readState(t, room.message(messageID), memberID); state["acknowledged_at"] != first {
			t.Fatalf("replay moved acknowledged_at: %#v first=%s", state, first)
		}
	})

	t.Run("priority and normal admissions each wake with their own kind", func(t *testing.T) { // I
		fixture, memberID, room, _ := setup(t, "priority-independent", "queue")
		publishRoutes(t, fixture, "alpha", "busy", "queue")
		room.send("normal-1", "normal", "normal first", memberID)
		assertWake(t, waitWakes(t, fixture, "alpha", 1)[0], "normal", "admission", "queue", 1, 0)
		priority := stringField(t, admittedMessage(t, room.send("priority-1", "urgent", "correction", memberID), memberID), "id")
		wake := waitWakes(t, fixture, "alpha", 2)[1]
		assertWake(t, wake, "priority", "admission", "queue", 2, 1)
		if ids, _ := wake["priority_ids"].([]any); len(ids) != 1 || ids[0] != priority {
			t.Fatalf("priority wake did not name the entry: %#v", wake)
		}
		// With no delay each admission is its own batch, so nothing coalesces
		// into an earlier wake; every wake counts all unread mail so far.
		room.send("priority-2", "urgent", "second correction", memberID)
		assertWake(t, waitWakes(t, fixture, "alpha", 3)[2], "priority", "admission", "queue", 3, 2)
		room.send("normal-2", "normal", "normal second", memberID)
		assertWake(t, waitWakes(t, fixture, "alpha", 4)[3], "normal", "admission", "queue", 4, 2)
		inbox := fixture.readInbox("alpha")
		if len(inboxIDs(t, inbox)) != 4 || inbox["unread_priority"] != json.Number("2") {
			t.Fatalf("inbox=%#v", inbox)
		}
		room.send("priority-3", "urgent", "after read", memberID)
		assertWake(t, waitWakes(t, fixture, "alpha", 5)[4], "priority", "admission", "queue", 5, 3)
	})

	t.Run("each normal admission wakes and a read changes no count", func(t *testing.T) { // B
		fixture, memberID, room, _ := setup(t, "normal-coalesce", "start", "queue")
		for index := 1; index <= 3; index++ {
			room.send(fmt.Sprintf("coalesce-%d", index), "normal", fmt.Sprintf("normal %d", index), memberID)
		}
		// With no delay each admission is its own batch and wakes at once.
		wakes := waitWakes(t, fixture, "alpha", 3)
		for index := range wakes {
			assertWake(t, wakes[index], "normal", "admission", "start", index+1, 0)
		}
		if ids := inboxIDs(t, fixture.readInbox("alpha")); len(ids) != 3 {
			t.Fatalf("inbox=%v", ids)
		}
		room.send("coalesce-4", "normal", "after read", memberID)
		assertWake(t, waitWakes(t, fixture, "alpha", 4)[3], "normal", "admission", "start", 4, 0)
	})

	t.Run("priority wake steers a busy turn", func(t *testing.T) { // F
		fixture, memberID, room, _ := setup(t, "priority-steer", "start", "queue", "steer")
		publishRoutes(t, fixture, "alpha", "busy", "start", "queue", "steer")
		priority := stringField(t, admittedMessage(t, room.send("steer-1", "urgent", "stop and fix", memberID), memberID), "id")
		wake := waitWakes(t, fixture, "alpha", 1)[0]
		assertWake(t, wake, "priority", "admission", "steer", 1, 1)
		if ids, _ := wake["priority_ids"].([]any); len(ids) != 1 || ids[0] != priority {
			t.Fatalf("steer wake=%#v", wake)
		}
		room.send("steer-2", "normal", "later normal", memberID)
		assertWake(t, waitWakes(t, fixture, "alpha", 2)[1], "normal", "admission", "queue", 2, 1)
	})

	t.Run("dismissal closes the unread entry and notifies the sender", func(t *testing.T) { // E, removal first
		fixture, memberID, room, _ := setup(t, "dismiss-unread", "queue")
		messageID := stringField(t, admittedMessage(t, room.send("dismiss-1", "normal", "never acknowledged", memberID), memberID), "id")
		waitWakes(t, fixture, "alpha", 1)
		operator := room.api.operator()
		room.api.dismiss(memberID, operator)
		state := readState(t, room.message(messageID), memberID)
		if state["state"] != "closed" || state["closed_reason"] != "recipient_dismissed" {
			t.Fatalf("dismissed entry=%#v", state)
		}
		if late := fixture.try("alpha", "acknowledge", map[string]any{"ids": []string{messageID}}); late.OK == nil || *late.OK {
			t.Fatalf("a dismissed member acknowledged: %#v", late)
		}
		status, inbox := room.api.request(http.MethodGet, "/v1/members/"+room.humanID+"/inbox", nil, room.handle)
		notices, _ := inbox["notices"].([]any)
		if status != http.StatusOK || len(notices) != 1 {
			t.Fatalf("sender inbox=%d %#v", status, inbox)
		}
		body, _ := notices[0].(map[string]any)["body"].(map[string]any)
		if body["message_id"] != messageID || body["recipient_member_id"] != memberID || body["closed_reason"] != "recipient_dismissed" {
			t.Fatalf("notice=%#v", notices[0])
		}
		room.api.request(http.MethodDelete, "/v1/session", nil, operator)
	})

	t.Run("core restart keeps unread mail and reattach does not repeat the wake", func(t *testing.T) { // C
		project := harness.project(t, "core-restart")
		fixture := harness.startFixture(t, project, filepath.Join(harness.root, "core-restart-ledger"))
		memberID := attachAndPublish(t, fixture, "alpha", "queue")
		room := newMailboxRoom(t, harness, project)
		messageID := stringField(t, admittedMessage(t, room.send("restart-1", "normal", "survives restart", memberID), memberID), "id")
		waitWakes(t, fixture, "alpha", 1)
		harness.run(t, project, "server", "down", "--force")
		harness.run(t, project, "server", "ensure")
		fixture.do("alpha", "crash", nil) // the old server's handle is gone
		reconnectAndPublish(t, fixture, "alpha", memberID, "queue")
		if ids := inboxIDs(t, fixture.readInbox("alpha")); len(ids) != 1 || ids[0] != messageID {
			t.Fatalf("inbox after core restart=%v", ids)
		}
		restarted := newMailboxRoom(t, harness, project)
		// Barrier: the covered mail is not announced again; the next
		// admission's wake directly follows the first and counts both.
		restarted.send("restart-2", "normal", "after restart", memberID)
		assertWake(t, waitWakes(t, fixture, "alpha", 2)[1], "normal", "admission", "queue", 2, 0)
		if state := readState(t, restarted.message(messageID), memberID); state["state"] != "unread" {
			t.Fatalf("restart changed the entry: %#v", state)
		}
	})
}

// TestCoreAlphaTwoAgentFlow maps to diagrams A, C and G: two fixture agents
// converse through their mailboxes, a human reads and acknowledges, an
// offline agent is woken on reattach, and identities and read state survive
// a restart.
func TestCoreAlphaTwoAgentFlow(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping external core-alpha flow")
	}
	harness := newConformanceHarness(t)
	project := harness.project(t, "core-alpha")
	stateDir := filepath.Join(harness.root, "core-alpha-ledger")
	fixture := harness.startFixture(t, project, stateDir)
	alphaID := attachAndPublish(t, fixture, "alpha", "start", "queue", "steer")
	betaID := attachAndPublish(t, fixture, "beta", "start", "queue", "steer")
	api := harness.api(t, project)
	operator := api.operator()
	status, memberPage := api.request(http.MethodGet, "/v1/members", nil, operator)
	var humanID string
	for _, item := range memberPage["members"].([]any) {
		member := item.(map[string]any)
		if member["kind"] == "human" {
			humanID, _ = member["id"].(string)
		}
	}
	if status != http.StatusOK || humanID == "" {
		t.Fatalf("member list omitted the project human: %d %#v", status, memberPage)
	}
	channelID := firstChannelID(t, harness, project)

	// Alpha asks beta; beta is woken, reads, acknowledges and replies.
	const question, answer = "alpha asks beta for the plan", "beta answers alpha"
	asked := decodeObject(t, fixture.do("alpha", "send_message", map[string]any{"channel_id": channelID,
		"recipient_member_id": betaID, "text": question}).Result)
	askedMessage := admittedMessage(t, asked, betaID)
	questionID := stringField(t, askedMessage, "id")
	if askedMessage["sender_member_id"] != alphaID {
		t.Fatalf("question sender=%#v", askedMessage)
	}
	assertWake(t, waitWakes(t, fixture, "beta", 1)[0], "normal", "admission", "start", 1, 0)
	betaInbox := inboxMessages(t, fixture.readInbox("beta"))
	if len(betaInbox) != 1 || betaInbox[0]["id"] != questionID || betaInbox[0]["content"].(map[string]any)["text"] != question {
		t.Fatalf("beta inbox=%#v", betaInbox)
	}
	fixture.acknowledge("beta", questionID)
	replied := decodeObject(t, fixture.do("beta", "send_message", map[string]any{"channel_id": channelID,
		"recipient_member_id": alphaID, "text": answer, "reply_to_message_id": questionID}).Result)
	replyID := stringField(t, admittedMessage(t, replied, alphaID), "id")
	assertWake(t, waitWakes(t, fixture, "alpha", 1)[0], "normal", "admission", "start", 1, 0)
	alphaInbox := inboxMessages(t, fixture.readInbox("alpha"))
	if len(alphaInbox) != 1 || alphaInbox[0]["id"] != replyID || alphaInbox[0]["reply_to_message_id"] != questionID ||
		alphaInbox[0]["content"].(map[string]any)["text"] != answer {
		t.Fatalf("alpha inbox=%#v", alphaInbox)
	}
	fixture.acknowledge("alpha", replyID)
	// Read state is visible to both sides.
	seenByAlpha := decodeObject(t, fixture.do("alpha", "read_message", map[string]any{"id": questionID}).Result)
	seenByBeta := decodeObject(t, fixture.do("beta", "read_message", map[string]any{"id": replyID}).Result)
	if readState(t, seenByAlpha, betaID)["state"] != "acknowledged" || readState(t, seenByBeta, alphaID)["state"] != "acknowledged" {
		t.Fatalf("read state not visible to both: question=%#v reply=%#v", seenByAlpha, seenByBeta)
	}

	// An agent writes to the offline human; the human reads it later (G).
	status, human := api.request(http.MethodGet, "/v1/members/"+humanID, nil, operator)
	if status != http.StatusOK || human["presence"] != "offline" {
		t.Fatalf("human was not offline before agent-authored admission: status=%d member=%#v", status, human)
	}
	toHuman := decodeObject(t, fixture.do("alpha", "send_message", map[string]any{"channel_id": channelID,
		"recipient_member_id": humanID, "text": "agent to offline human"}).Result)
	toHumanID := stringField(t, admittedMessage(t, toHuman, humanID), "id")
	room := newMailboxRoom(t, harness, project)
	status, humanInbox := room.api.request(http.MethodGet, "/v1/members/"+humanID+"/inbox", nil, room.handle)
	if status != http.StatusOK || !containsMessage(humanInbox, toHumanID) {
		t.Fatalf("agent-authored message missing from later human inbox: %d %#v", status, humanInbox)
	}
	status, humanAck := room.api.request(http.MethodPost, "/v1/members/"+humanID+"/inbox:acknowledge",
		map[string]any{"ids": []string{toHumanID}}, room.handle)
	if items, _ := humanAck["items"].([]any); status != http.StatusOK || len(items) != 1 || items[0].(map[string]any)["state"] != "acknowledged" {
		t.Fatalf("human acknowledge=%d %#v", status, humanAck)
	}

	// The human writes to both agents: one entry each, both woken.
	mixed := admittedMessage(t, room.send("mixed", "normal", "mixed collaboration", alphaID, betaID), alphaID, betaID)
	mixedID := stringField(t, mixed, "id")
	assertWake(t, waitWakes(t, fixture, "alpha", 2)[1], "normal", "admission", "start", 1, 0)
	assertWake(t, waitWakes(t, fixture, "beta", 2)[1], "normal", "admission", "start", 1, 0)
	fixture.acknowledge("alpha", mixedID)
	if shown := room.message(mixedID); readState(t, shown, alphaID)["state"] != "acknowledged" || readState(t, shown, betaID)["state"] != "unread" {
		t.Fatalf("per-recipient read state=%#v", shown["read_state"])
	}
	fixture.acknowledge("beta", mixedID)

	// An offline agent keeps its mail unread and is woken on reattach (C).
	fixture.do("beta", "close", nil)
	offline := decodeObject(t, fixture.do("alpha", "send_message", map[string]any{"channel_id": channelID,
		"recipient_member_id": betaID, "text": "offline queued message"}).Result)
	offlineID := stringField(t, admittedMessage(t, offline, betaID), "id")
	reconnectAndPublish(t, fixture, "beta", betaID, "start", "queue", "steer")
	assertWake(t, waitWakes(t, fixture, "beta", 3)[2], "normal", "reset", "start", 1, 0)
	if ids := inboxIDs(t, fixture.readInbox("beta")); len(ids) != 1 || ids[0] != offlineID {
		t.Fatalf("beta inbox after reattach=%v", ids)
	}
	fixture.acknowledge("beta", offlineID)

	historyBeforeInstruction := decodeObject(t, harness.run(t, project, "chat", "history", "--json"))["messages"]
	api.updateInstruction(channelID, "Use the revised fixture instruction.", operator)
	historyAfterInstruction := decodeObject(t, harness.run(t, project, "chat", "history", "--json"))["messages"]
	if !bytes.Equal(jsonBytes(t, historyBeforeInstruction), jsonBytes(t, historyAfterInstruction)) {
		t.Fatal("instruction update unexpectedly created or changed message history")
	}
	fixture.request(map[string]any{"request_id": "close-alpha", "subject": "alpha", "command": "close"})
	reconnected := fixture.request(map[string]any{"request_id": "reconnect-alpha", "subject": "alpha", "command": "reconnect", "display_name": "Alpha"})
	if memberIDFromAttach(t, reconnected) != alphaID || !bytes.Contains(reconnected.Result, []byte("revised fixture instruction")) {
		t.Fatalf("onboarding did not preserve identity/instruction: %s", reconnected.Result)
	}
	api.dismiss(alphaID, operator)
	fixture.request(map[string]any{"request_id": "crash-alpha", "subject": "alpha", "command": "crash"})
	// Dismissal is final: reconnect is refused, and an explicit join (the
	// fixture's attach) is refused until the room allows rejoin, which then
	// admits a new member for the same subject.
	refused := fixture.requestResult(map[string]any{"request_id": "reconnect-dismissed-alpha", "subject": "alpha", "command": "reconnect", "display_name": "Alpha"})
	if refused.OK == nil || *refused.OK || refused.Error == nil || !strings.Contains(refused.Error.Message, "member_dismissed") {
		t.Fatalf("reconnect restored a dismissed member: %#v", refused)
	}
	refusedJoin := fixture.requestResult(map[string]any{"request_id": "rejoin-refused-alpha", "subject": "alpha", "command": "attach", "display_name": "Alpha"})
	if refusedJoin.OK == nil || *refusedJoin.OK || refusedJoin.Error == nil || !strings.Contains(refusedJoin.Error.Message, "refused_dismissed") {
		t.Fatalf("join with rejoin off: %#v", refusedJoin)
	}
	if status, response := api.request(http.MethodPatch, "/v1/room/settings", map[string]any{"expected_revision": 1, "allow_dismissed_rejoin": true}, operator); status != http.StatusOK {
		t.Fatalf("enable rejoin status=%d response=%#v", status, response)
	}
	replacement := fixture.request(map[string]any{"request_id": "rejoin-alpha", "subject": "alpha", "command": "attach", "display_name": "Alpha"})
	replacementID := memberIDFromAttach(t, replacement)
	if replacementID == alphaID {
		t.Fatalf("rejoin revived the dismissed member: %s", replacement.Result)
	}
	api.request(http.MethodDelete, "/v1/session", nil, operator)
	room.api.request(http.MethodDelete, "/v1/session", nil, room.handle)

	fixture.request(map[string]any{"request_id": "close-alpha-final", "subject": "alpha", "command": "close"})
	fixture.request(map[string]any{"request_id": "terminate", "subject": "control", "command": "terminate"})
	if !fixture.waitExit(2 * time.Second) {
		t.Fatal("fixture did not terminate")
	}
	if fixture.stderr.Len() != 0 {
		t.Fatalf("fixture wrote unexpected diagnostic/log data: %s", fixture.stderr.String())
	}
	harness.run(t, project, "server", "down")
	restarted := harness.startFixture(t, project, stateDir)
	alphaRestart := restarted.request(map[string]any{"request_id": "restart-alpha", "subject": "alpha", "command": "reconnect", "display_name": "Alpha"})
	betaRestart := restarted.request(map[string]any{"request_id": "restart-beta", "subject": "beta", "command": "reconnect", "display_name": "Beta"})
	if memberIDFromAttach(t, alphaRestart) != replacementID || memberIDFromAttach(t, betaRestart) != betaID {
		t.Fatal("restart substituted stable member identity")
	}
	if records := ledgerRecords(t, restarted, "beta"); len(records) != 3 {
		t.Fatalf("restart lost or invented native wake records: %#v", records)
	}
	snapshot := harness.run(t, project, "chat", "snapshot", "--json")
	if bytes.Contains(snapshot, []byte("fixture/queue")) {
		t.Fatalf("restart retained process-local status: %s", snapshot)
	}
	afterRestart := newMailboxRoom(t, harness, project)
	persisted := afterRestart.message(mixedID)
	if persisted["content"].(map[string]any)["text"] != "mixed collaboration" ||
		readState(t, persisted, alphaID)["state"] != "acknowledged" || readState(t, persisted, betaID)["state"] != "acknowledged" {
		t.Fatalf("restart lost the durable message or its read state: %#v", persisted)
	}
	if state := readState(t, afterRestart.message(toHumanID), humanID); state["state"] != "acknowledged" {
		t.Fatalf("restart lost the human acknowledgment: %#v", state)
	}
	afterRestart.api.request(http.MethodDelete, "/v1/session", nil, afterRestart.handle)
	for _, public := range [][]byte{jsonBytes(t, memberPage), jsonBytes(t, humanInbox), jsonBytes(t, persisted), snapshot} {
		for _, forbidden := range []string{"session_handle", "effects.ndjson", "gate_reached"} {
			if bytes.Contains(public, []byte(forbidden)) {
				t.Fatalf("public artifact leaked %q: %s", forbidden, public)
			}
		}
	}
}

func containsMessage(page map[string]any, id string) bool {
	messages, _ := page["messages"].([]any)
	for _, item := range messages {
		if message, _ := item.(map[string]any); message["id"] == id {
			return true
		}
	}
	return false
}

func TestNoPrivateHTTPBackdoorInFixtureOrHarness(t *testing.T) {
	privatePrefix := "/" + "_test" + "/"
	for _, path := range []string{"fixture-connector", "fixture_connector_test.go"} {
		data, err := readTree(path)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(data, []byte(privatePrefix)) {
			t.Fatalf("private HTTP endpoint referenced under conformance/%s", path)
		}
	}
}

func readTree(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return os.ReadFile(path)
	}
	var result []byte
	err = filepath.Walk(path, func(value string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if info.IsDir() || !strings.HasSuffix(value, ".go") {
			return nil
		}
		data, readErr := os.ReadFile(value)
		result = append(result, data...)
		return readErr
	})
	return result, err
}
