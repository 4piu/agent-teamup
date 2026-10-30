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
