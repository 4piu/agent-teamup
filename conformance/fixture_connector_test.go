//go:build linux

package conformance

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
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
	env := append(os.Environ(),
		"HOME="+home,
		"XDG_CONFIG_HOME="+filepath.Join(root, "config"),
		"XDG_DATA_HOME="+filepath.Join(root, "data"),
		"XDG_STATE_HOME="+filepath.Join(root, "state"),
		"XDG_RUNTIME_DIR="+runtimeDir,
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
	install := exec.Command("sh", filepath.Join("..", "scripts", "install.sh"),
		"local", "--project", project, "--binary", harness.teamup)
	install.Dir = "."
	install.Env = append(append([]string{}, harness.env...),
		"GOWORK=off", "GOPROXY=off", "GOSUMDB=off", "CGO_ENABLED=0")
	if output, err := install.CombinedOutput(); err != nil {
		t.Fatalf("install project executable: %v\n%s", err, output)
	}
	configPath := filepath.Join(project, ".teamup", "config.json")
	configData, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	config := decodeObject(t, configData)
	config["send_wait_timeout_ms"] = 120
	configData, err = json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(configPath, configData, 0600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		command := exec.Command(harness.executableFor(project), "server", "down", "--force")
		command.Dir, command.Env = project, harness.env
		_ = command.Run()
	})
	return project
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
}

type fixtureEnvelope struct {
	Type      string          `json:"type"`
	RequestID string          `json:"request_id"`
	Subject   string          `json:"subject"`
	OK        *bool           `json:"ok"`
	Event     string          `json:"event"`
	Gate      string          `json:"gate"`
	Delivery  string          `json:"delivery_id"`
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

func (process *fixtureProcess) waitGate(requestID, subject, gate, deliveryID string) fixtureEnvelope {
	process.t.Helper()
	deadline := time.NewTimer(6 * time.Second)
	defer deadline.Stop()
	for {
		process.mu.Lock()
		for index, event := range process.events {
			if event.Type == "event" && event.RequestID == requestID && event.Subject == subject &&
				event.Event == "gate_reached" && event.Gate == gate && (deliveryID == "" || event.Delivery == deliveryID) {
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

func setSendWait(t *testing.T, project string, milliseconds int) {
	t.Helper()
	path := filepath.Join(project, ".teamup", "config.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	value := decodeObject(t, data)
	value["send_wait_timeout_ms"] = milliseconds
	data, err = json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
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
	support := map[string]any{"start": false, "queue": false, "steer": false, "interrupt": false}
	for _, route := range routes {
		support[route] = true
	}
	fixture.request(map[string]any{"request_id": "publish-" + subject, "subject": subject,
		"command": "publish_status", "status": "idle", "native_support": support})
	return memberID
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

func sendDelivery(t *testing.T, harness *conformanceHarness, project, memberID, priority string) (string, string) {
	t.Helper()
	value := sendAdmission(t, harness, project, memberID, priority)
	messageID, _ := value["message"].(map[string]any)["id"].(string)
	deliveries, ok := value["recipient_results"].([]any)
	if !ok || len(deliveries) != 1 {
		t.Fatalf("send=%+v", value)
	}
	deliveryID, _ := deliveries[0].(map[string]any)["delivery_id"].(string)
	return messageID, deliveryID
}

func sendAdmission(t *testing.T, harness *conformanceHarness, project, memberID, priority string) map[string]any {
	t.Helper()
	raw := harness.run(t, project, "chat", "send", "--channel", firstChannelID(t, harness, project), "--to", memberID,
		"--text", "fixture delivery", "--priority", priority, "--json")
	return decodeObject(t, raw)
}

func deliveryReasonCode(value map[string]any) string {
	reason, _ := value["reason"].(map[string]any)
	code, _ := reason["code"].(string)
	return code
}

func ledgerDeliveryIDs(value any) []any {
	record, _ := value.(map[string]any)
	ids, _ := record["delivery_ids"].([]any)
	return ids
}

func waitDeliveryState(t *testing.T, harness *conformanceHarness, project, deliveryID string, states ...string) map[string]any {
	t.Helper()
	wanted := make(map[string]bool, len(states))
	for _, state := range states {
		wanted[state] = true
	}
	deadline := time.Now().Add(5 * time.Second)
	var value map[string]any
	for time.Now().Before(deadline) {
		value = decodeObject(t, harness.run(t, project, "chat", "delivery", deliveryID, "--json"))
		if state, _ := value["state"].(string); wanted[state] {
			return value
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("delivery %s did not reach %v: %#v", deliveryID, states, value)
	return nil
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

func TestFixtureConnectorHappyPath(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping external connector fixture")
	}
	harness := newConformanceHarness(t)
	project := harness.project(t, "fixture-happy")
	stateDir := filepath.Join(harness.root, "fixture-state-happy")
	fixture := harness.startFixture(t, project, stateDir)
	attached := fixture.request(map[string]any{"request_id": "attach-alpha", "subject": "alpha", "command": "attach", "display_name": "Alpha"})
	memberID := memberIDFromAttach(t, attached)
	fixture.request(map[string]any{"request_id": "publish-alpha", "subject": "alpha", "command": "publish_status", "status": "idle", "native_support": map[string]any{"start": false, "queue": true, "steer": true, "interrupt": false}})

	channels := decodeObject(t, harness.run(t, project, "chat", "channels", "--json"))
	channelValues, ok := channels["channels"].([]any)
	if !ok || len(channelValues) != 1 {
		t.Fatalf("channels=%#v", channels)
	}
	channelID, _ := channelValues[0].(map[string]any)["id"].(string)
	sentRaw := harness.run(t, project, "chat", "send", "--channel", channelID, "--to", memberID,
		"--text", "queue this", "--priority", "normal", "--json")
	sent := decodeObject(t, sentRaw)
	deliveries, ok := sent["recipient_results"].([]any)
	if !ok || len(deliveries) != 1 {
		t.Fatalf("send=%s", sentRaw)
	}
	deliveryID, _ := deliveries[0].(map[string]any)["delivery_id"].(string)
	deadline := time.Now().Add(4 * time.Second)
	var deliveryRaw []byte
	for time.Now().Before(deadline) {
		deliveryRaw = harness.run(t, project, "chat", "delivery", deliveryID, "--json")
		if decodeObject(t, deliveryRaw)["state"] == "succeeded" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	delivery := decodeObject(t, deliveryRaw)
	if delivery["state"] != "succeeded" {
		t.Fatalf("terminal delivery=%s", deliveryRaw)
	}
	ledgerResponse := fixture.request(map[string]any{"request_id": "ledger-alpha", "subject": "alpha", "command": "ledger"})
	ledger := decodeObject(t, ledgerResponse.Result)
	records, ok := ledger["records"].([]any)
	if !ok || len(records) != 1 || len(ledgerDeliveryIDs(records[0])) != 1 || ledgerDeliveryIDs(records[0])[0] != deliveryID || records[0].(map[string]any)["boundary"] != "native_queue" {
		t.Fatalf("ledger=%s", ledgerResponse.Result)
	}
	for _, public := range [][]byte{sentRaw, deliveryRaw, harness.run(t, project, "chat", "snapshot", "--json")} {
		for _, forbidden := range []string{"session_handle", "server.sock", "effects.ndjson", "gate_reached"} {
			if bytes.Contains(public, []byte(forbidden)) {
				t.Fatalf("public artifact leaked %q: %s", forbidden, public)
			}
		}
	}
	fixture.request(map[string]any{"request_id": "close-alpha", "subject": "alpha", "command": "close"})
}

func TestFixtureConnectorCrashRaceMatrix(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping external connector crash matrix")
	}
	harness := newConformanceHarness(t)

	t.Run("native readiness removed before start retains queued message", func(t *testing.T) {
		project := harness.project(t, "capability-removal")
		fixture := harness.startFixture(t, project, filepath.Join(harness.root, "capability-ledger"))
		memberID := attachAndPublish(t, fixture, "alpha", "queue")
		fixture.request(map[string]any{"request_id": "pause", "subject": "alpha", "command": "pause", "gate": "before_start"})
		_, deliveryID := sendDelivery(t, harness, project, memberID, "normal")
		fixture.waitGate("pause", "alpha", "before_start", deliveryID)
		fixture.request(map[string]any{"request_id": "remove", "subject": "alpha", "command": "publish_status", "status": "unknown", "native_support": map[string]any{"start": false, "queue": false, "steer": false, "interrupt": false}})
		fixture.request(map[string]any{"request_id": "release", "subject": "alpha", "command": "release", "gate": "before_start"})
		delivery := waitDeliveryState(t, harness, project, deliveryID, "pending")
		if len(ledgerRecords(t, fixture, "alpha")) != 0 {
			t.Fatalf("delivery=%#v ledger=%#v", delivery, ledgerRecords(t, fixture, "alpha"))
		}
	})

	t.Run("crash before start leaves pending without effect", func(t *testing.T) {
		project := harness.project(t, "crash-before-start")
		fixture := harness.startFixture(t, project, filepath.Join(harness.root, "before-start-ledger"))
		memberID := attachAndPublish(t, fixture, "alpha", "queue")
		fixture.request(map[string]any{"request_id": "pause", "subject": "alpha", "command": "pause", "gate": "before_start"})
		_, deliveryID := sendDelivery(t, harness, project, memberID, "normal")
		fixture.waitGate("pause", "alpha", "before_start", deliveryID)
		fixture.request(map[string]any{"request_id": "crash", "subject": "alpha", "command": "crash"})
		delivery := waitDeliveryState(t, harness, project, deliveryID, "pending")
		if delivery["revision"] != json.Number("1") || len(ledgerRecords(t, fixture, "alpha")) != 0 {
			t.Fatalf("delivery=%#v", delivery)
		}
	})

	t.Run("competing starts authorize one effect", func(t *testing.T) {
		project := harness.project(t, "competing-starts")
		setSendWait(t, project, 2000)
		fixture := harness.startFixture(t, project, filepath.Join(harness.root, "starts-ledger"))
		memberID := attachAndPublish(t, fixture, "alpha", "start", "queue")
		fixture.request(map[string]any{"request_id": "pause", "subject": "alpha", "command": "pause", "gate": "before_start"})
		channel := firstChannelID(t, harness, project)
		sent := make(chan commandResult, 1)
		go func() {
			data, err := harness.runResult(project, "chat", "send", "--channel", channel, "--to", memberID, "--text", "competing starts", "--priority", "normal", "--json")
			sent <- commandResult{data: data, err: err}
		}()
		gate := fixture.waitGate("pause", "alpha", "before_start", "")
		deliveryID := gate.Delivery
		response := fixture.request(map[string]any{"request_id": "race", "subject": "alpha", "command": "race_start", "delivery_id": deliveryID})
		result := decodeObject(t, response.Result)
		if result["execute_responses"] != json.Number("1") {
			t.Fatalf("race result=%s", response.Result)
		}
		fixture.request(map[string]any{"request_id": "release", "subject": "alpha", "command": "release", "gate": "before_start"})
		admitted := <-sent
		if admitted.err != nil {
			t.Fatalf("send=%v %s", admitted.err, admitted.data)
		}
		waitDeliveryState(t, harness, project, deliveryID, "succeeded")
		if records := ledgerRecords(t, fixture, "alpha"); len(records) != 1 {
			t.Fatalf("ledger=%#v", records)
		}
	})

	t.Run("crash before native effect resolves unknown without effect", func(t *testing.T) {
		project := harness.project(t, "crash-before-effect")
		fixture := harness.startFixture(t, project, filepath.Join(harness.root, "before-ledger"))
		memberID := attachAndPublish(t, fixture, "alpha", "queue")
		fixture.request(map[string]any{"request_id": "pause", "subject": "alpha", "command": "pause", "gate": "before_native_effect"})
		_, deliveryID := sendDelivery(t, harness, project, memberID, "normal")
		fixture.waitGate("pause", "alpha", "before_native_effect", deliveryID)
		fixture.request(map[string]any{"request_id": "crash", "subject": "alpha", "command": "crash"})
		harness.run(t, project, "server", "down", "--force")
		harness.run(t, project, "server", "ensure") // startup recovery; reading never starts the server
		delivery := waitDeliveryState(t, harness, project, deliveryID, "outcome_unknown")
		if deliveryReasonCode(delivery) != "server_shutdown" {
			t.Fatalf("delivery=%#v", delivery)
		}
		if records := ledgerRecords(t, fixture, "alpha"); len(records) != 0 {
			t.Fatalf("ledger=%#v", records)
		}
	})

	t.Run("crash after native effect never retries", func(t *testing.T) {
		project := harness.project(t, "crash-after-effect")
		stateDir := filepath.Join(harness.root, "after-ledger")
		fixture := harness.startFixture(t, project, stateDir)
		memberID := attachAndPublish(t, fixture, "alpha", "queue")
		fixture.request(map[string]any{"request_id": "pause", "subject": "alpha", "command": "pause", "gate": "after_native_effect"})
		_, deliveryID := sendDelivery(t, harness, project, memberID, "normal")
		fixture.waitGate("pause", "alpha", "after_native_effect", deliveryID)
		if records := ledgerRecords(t, fixture, "alpha"); len(records) != 1 {
			t.Fatalf("ledger before crash=%#v", records)
		}
		fixture.kill()
		harness.run(t, project, "server", "down", "--force")
		harness.run(t, project, "server", "ensure") // startup recovery; reading never starts the server
		restarted := harness.startFixture(t, project, stateDir)
		delivery := waitDeliveryState(t, harness, project, deliveryID, "outcome_unknown")
		if deliveryReasonCode(delivery) != "server_shutdown" {
			t.Fatalf("delivery=%#v", delivery)
		}
		if records := ledgerRecords(t, restarted, "alpha"); len(records) != 1 {
			t.Fatalf("ledger after restart=%#v", records)
		}
	})

	t.Run("lost finish response has one effect and terminal truth", func(t *testing.T) {
		project := harness.project(t, "lost-finish")
		stateDir := filepath.Join(harness.root, "lost-ledger")
		fixture := harness.startFixture(t, project, stateDir)
		memberID := attachAndPublish(t, fixture, "alpha", "queue")
		fixture.request(map[string]any{"request_id": "drop", "subject": "alpha", "command": "set_native", "finish_mode": "drop_response_exit"})
		_, deliveryID := sendDelivery(t, harness, project, memberID, "normal")
		if !fixture.waitExit(5 * time.Second) {
			t.Fatal("fixture did not exit after raw finish write")
		}
		current := decodeObject(t, harness.run(t, project, "chat", "delivery", deliveryID, "--json"))
		if current["state"] == "executing" {
			harness.run(t, project, "server", "down", "--force")
		}
		harness.run(t, project, "server", "ensure") // startup recovery; reading never starts the server
		restarted := harness.startFixture(t, project, stateDir)
		delivery := waitDeliveryState(t, harness, project, deliveryID, "succeeded", "outcome_unknown")
		if state := delivery["state"]; state != "succeeded" && state != "outcome_unknown" {
			t.Fatalf("delivery=%#v", delivery)
		}
		if records := ledgerRecords(t, restarted, "alpha"); len(records) != 1 {
			t.Fatalf("ledger=%#v", records)
		}
	})

	t.Run("racing redelivery creates one successor", func(t *testing.T) {
		project := harness.project(t, "redelivery-race")
		fixture := harness.startFixture(t, project, filepath.Join(harness.root, "redelivery-ledger"))
		memberID := attachAndPublish(t, fixture, "alpha", "queue")
		fixture.request(map[string]any{"request_id": "fail-native", "subject": "alpha", "command": "set_native", "native_outcome": "failed"})
		messageID, failedID := sendDelivery(t, harness, project, memberID, "normal")
		waitDeliveryState(t, harness, project, failedID, "failed")
		fixture.request(map[string]any{"request_id": "restore-native", "subject": "alpha", "command": "set_native", "native_outcome": "succeeded"})
		results := make(chan commandResult, 2)
		for _, key := range []string{"redeliver-race-a", "redeliver-race-b"} {
			go func(key string) {
				data, err := harness.runResult(project, "chat", "redeliver", messageID, "--recipient", memberID,
					"--predecessor", failedID, "--priority", "normal", "--idempotency-key", key, "--json")
				results <- commandResult{data: data, err: err}
			}(key)
		}
		successes, conflicts := 0, 0
		var successorID string
		for range 2 {
			result := <-results
			if result.err == nil {
				successes++
				successorID, _ = decodeObject(t, result.data)["delivery"].(map[string]any)["id"].(string)
			} else if bytes.Contains(result.data, []byte("delivery_not_latest")) {
				conflicts++
			} else {
				t.Fatalf("unexpected redelivery result: %v %s", result.err, result.data)
			}
		}
		if successes != 1 || conflicts != 1 || successorID == "" {
			t.Fatalf("redelivery race successes=%d conflicts=%d successor=%q", successes, conflicts, successorID)
		}
		waitDeliveryState(t, harness, project, successorID, "succeeded")
		if records := ledgerRecords(t, fixture, "alpha"); len(records) != 1 || len(ledgerDeliveryIDs(records[0])) != 1 || ledgerDeliveryIDs(records[0])[0] != successorID {
			t.Fatalf("ledger=%#v", records)
		}
	})

	t.Run("clean drain accepts timely finish", func(t *testing.T) {
		project := harness.project(t, "drain-finish")
		fixture := harness.startFixture(t, project, filepath.Join(harness.root, "drain-finish-ledger"))
		memberID := attachAndPublish(t, fixture, "alpha", "queue")
		fixture.request(map[string]any{"request_id": "pause", "subject": "alpha", "command": "pause", "gate": "before_finish"})
		_, deliveryID := sendDelivery(t, harness, project, memberID, "normal")
		fixture.waitGate("pause", "alpha", "before_finish", deliveryID)
		runtimeClient := harness.runtimeHTTP(t, project)
		down := make(chan commandResult, 1)
		go func() {
			data, err := harness.runResult(project, "server", "down")
			down <- commandResult{data: data, err: err}
		}()
		deadline := time.Now().Add(time.Second)
		observedStopping := false
		for time.Now().Before(deadline) {
			response, err := runtimeClient.Get("http://teamup.local/health/ready")
			if err == nil {
				_ = response.Body.Close()
			}
			if err == nil && response.StatusCode == http.StatusServiceUnavailable {
				observedStopping = true
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if !observedStopping {
			t.Fatal("server did not enter stopping state before drain deadline")
		}
		fixture.request(map[string]any{"request_id": "release", "subject": "alpha", "command": "release", "gate": "before_finish"})
		result := <-down
		if result.err != nil {
			t.Fatalf("server down: %v %s", result.err, result.data)
		}
		harness.run(t, project, "server", "ensure") // reading never starts the server
		delivery := waitDeliveryState(t, harness, project, deliveryID, "succeeded")
		if len(ledgerRecords(t, fixture, "alpha")) != 1 || delivery["state"] != "succeeded" {
			t.Fatalf("delivery=%#v", delivery)
		}
	})

	t.Run("drain deadline resolves executing without effect", func(t *testing.T) {
		project := harness.project(t, "drain-deadline")
		fixture := harness.startFixture(t, project, filepath.Join(harness.root, "drain-deadline-ledger"))
		memberID := attachAndPublish(t, fixture, "alpha", "queue")
		fixture.request(map[string]any{"request_id": "pause", "subject": "alpha", "command": "pause", "gate": "before_native_effect"})
		_, deliveryID := sendDelivery(t, harness, project, memberID, "normal")
		fixture.waitGate("pause", "alpha", "before_native_effect", deliveryID)
		harness.run(t, project, "server", "down", "--force")
		harness.run(t, project, "server", "ensure") // startup recovery; reading never starts the server
		delivery := waitDeliveryState(t, harness, project, deliveryID, "outcome_unknown")
		if deliveryReasonCode(delivery) != "server_shutdown" || len(ledgerRecords(t, fixture, "alpha")) != 0 {
			t.Fatalf("delivery=%#v", delivery)
		}
	})

	t.Run("hard-killed core reconciles executing work on restart", func(t *testing.T) {
		project := harness.project(t, "core-hard-kill")
		fixture := harness.startFixture(t, project, filepath.Join(harness.root, "core-hard-kill-ledger"))
		memberID := attachAndPublish(t, fixture, "alpha", "queue")
		fixture.request(map[string]any{"request_id": "pause", "subject": "alpha", "command": "pause", "gate": "before_native_effect"})
		_, deliveryID := sendDelivery(t, harness, project, memberID, "normal")
		fixture.waitGate("pause", "alpha", "before_native_effect", deliveryID)
		status := decodeObject(t, harness.run(t, project, "server", "status", "--json"))
		pidValue, ok := status["pid"].(json.Number)
		if !ok {
			t.Fatalf("runtime status omitted numeric pid: %#v", status)
		}
		pid, err := strconv.Atoi(pidValue.String())
		if err != nil || pid <= 1 {
			t.Fatalf("invalid runtime pid %q", pidValue)
		}
		process, err := os.FindProcess(pid)
		if err != nil {
			t.Fatalf("hard kill core pid %d: %v", pid, err)
		}
		if err := process.Kill(); err != nil {
			t.Fatalf("hard kill core pid %d: %v", pid, err)
		}
		harness.run(t, project, "server", "ensure") // reading never starts the server
		delivery := waitDeliveryState(t, harness, project, deliveryID, "outcome_unknown")
		if deliveryReasonCode(delivery) != "server_restart" || len(ledgerRecords(t, fixture, "alpha")) != 0 {
			t.Fatalf("delivery=%#v", delivery)
		}
	})

	for _, test := range []struct {
		name, gate, state, code string
		effects                 int
	}{
		{"dismiss before start", "before_start", "cancelled", "member_dismissed", 0},
		{"dismiss after start commit", "after_start_commit", "outcome_unknown", "member_dismissed", 0},
		{"dismiss before native effect", "before_native_effect", "outcome_unknown", "member_dismissed", 0},
		{"dismiss after native effect", "after_native_effect", "outcome_unknown", "member_dismissed", 1},
		{"dismiss before finish", "before_finish", "outcome_unknown", "member_dismissed", 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			project := harness.project(t, strings.ReplaceAll(test.name, " ", "-"))
			fixture := harness.startFixture(t, project, filepath.Join(harness.root, strings.ReplaceAll(test.name, " ", "-")+"-ledger"))
			memberID := attachAndPublish(t, fixture, "alpha", "queue")
			fixture.request(map[string]any{"request_id": "pause", "subject": "alpha", "command": "pause", "gate": test.gate})
			_, deliveryID := sendDelivery(t, harness, project, memberID, "normal")
			fixture.waitGate("pause", "alpha", test.gate, deliveryID)
			api := harness.api(t, project)
			handle := api.operator()
			api.dismiss(memberID, handle)
			delivery := waitDeliveryState(t, harness, project, deliveryID, test.state)
			if deliveryReasonCode(delivery) != test.code || len(ledgerRecords(t, fixture, "alpha")) != test.effects {
				t.Fatalf("delivery=%#v", delivery)
			}
			api.request(http.MethodDelete, "/v1/session", nil, handle)
		})
	}
}

func TestCoreAlphaTwoAgentFlow(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping external core-alpha flow")
	}
	harness := newConformanceHarness(t)
	project := harness.project(t, "core-alpha")
	stateDir := filepath.Join(harness.root, "core-alpha-ledger")
	fixture := harness.startFixture(t, project, stateDir)
	alphaID := attachAndPublish(t, fixture, "alpha", "queue", "steer")
	bravoID := attachAndPublish(t, fixture, "bravo", "queue", "steer")
	channelID := firstChannelID(t, harness, project)
	members := decodeObject(t, harness.run(t, project, "chat", "members", "--json"))
	var humanID string
	for _, item := range members["members"].([]any) {
		member := item.(map[string]any)
		if member["kind"] == "human" {
			humanID, _ = member["id"].(string)
		}
	}
	if humanID == "" {
		t.Fatal("member list omitted the project human")
	}

	sentRaw := harness.run(t, project, "chat", "send", "--channel", channelID,
		"--to", humanID, "--to", alphaID, "--to", bravoID, "--text", "mixed collaboration",
		"--priority", "normal", "--json")
	sent := decodeObject(t, sentRaw)
	messageDocument := sent["message"].(map[string]any)
	messageID, _ := messageDocument["id"].(string)
	messageSequence := messageDocument["accepted_sequence"]
	deliveries := sent["recipient_results"].([]any)
	if messageID == "" || len(deliveries) != 3 {
		t.Fatalf("mixed send=%s", sentRaw)
	}
	for _, item := range deliveries {
		result := item.(map[string]any)
		if result["recipient_member_id"] == humanID {
			if result["delivery_id"] != nil || result["disposition"] != "inbox" {
				t.Fatalf("human result=%+v", result)
			}
			continue
		}
		deliveryID := result["delivery_id"].(string)
		waitDeliveryState(t, harness, project, deliveryID, "succeeded")
	}
	if len(ledgerRecords(t, fixture, "alpha")) != 1 || len(ledgerRecords(t, fixture, "bravo")) != 1 {
		t.Fatal("two-agent delivery did not create one isolated effect per subject")
	}
	inboxRaw := harness.run(t, project, "chat", "inbox", "--json")
	inbox := decodeObject(t, inboxRaw)
	found := false
	for _, item := range inbox["messages"].([]any) {
		if item.(map[string]any)["id"] == messageID {
			found = true
		}
	}
	if !found {
		t.Fatalf("human inbox omitted mixed message: %s", inboxRaw)
	}
	harness.run(t, project, "chat", "acknowledge", messageID, "--json")

	offlineAPI := harness.api(t, project)
	offlineOperator := offlineAPI.operator()
	status, humanBeforeAgentSend := offlineAPI.request(http.MethodGet, "/v1/members/"+humanID, nil, offlineOperator)
	if status != http.StatusOK || humanBeforeAgentSend["status"] != "offline" {
		t.Fatalf("human was not offline before agent-authored admission: status=%d member=%#v", status, humanBeforeAgentSend)
	}
	offlineAPI.request(http.MethodDelete, "/v1/session", nil, offlineOperator)

	agentSent := fixture.request(map[string]any{"request_id": "alpha-to-human", "subject": "alpha", "command": "send_message",
		"channel_id": channelID, "recipient_member_id": humanID, "text": "agent to offline human"})
	agentAdmission := decodeObject(t, agentSent.Result)
	agentMessage, _ := agentAdmission["message"].(map[string]any)
	agentMessageID, _ := agentMessage["id"].(string)
	agentInitial, initialOK := agentAdmission["recipient_results"].([]any)
	if agentMessageID == "" || !initialOK || len(agentInitial) != 1 || agentInitial[0].(map[string]any)["delivery_id"] != nil || agentMessage["sender_member_id"] != alphaID {
		t.Fatalf("agent admission did not remain inbox-only: %s", agentSent.Result)
	}
	deliveryPage := decodeObject(t, harness.run(t, project, "chat", "deliveries", "--message", agentMessageID, "--json"))
	if values, ok := deliveryPage["deliveries"].([]any); !ok || len(values) != 0 {
		t.Fatalf("agent-to-human message created native deliveries: %#v", deliveryPage)
	}
	agentInboxRaw := harness.run(t, project, "chat", "inbox", "--json")
	agentInbox := decodeObject(t, agentInboxRaw)
	agentFound := false
	for _, item := range agentInbox["messages"].([]any) {
		message := item.(map[string]any)
		if message["id"] == agentMessageID && message["sender_member_id"] == alphaID {
			agentFound = true
		}
	}
	if !agentFound {
		t.Fatalf("agent-authored message did not appear in later human inbox: %s", agentInboxRaw)
	}

	fixture.request(map[string]any{"request_id": "close-bravo", "subject": "bravo", "command": "close"})
	offlineRaw := harness.run(t, project, "chat", "send", "--channel", channelID, "--to", bravoID,
		"--text", "offline queued message", "--json")
	offline := decodeObject(t, offlineRaw)
	initial := offline["recipient_results"].([]any)
	if len(initial) != 1 || initial[0].(map[string]any)["recipient"].(map[string]any)["status"] != "offline" || initial[0].(map[string]any)["disposition"] != "queued" || initial[0].(map[string]any)["queue_location"] != "teamup" {
		t.Fatalf("offline message did not remain queued: %s", offlineRaw)
	}
	offlineMessage := offline["message"].(map[string]any)["id"].(string)
	if shown := harness.run(t, project, "chat", "show", offlineMessage, "--json"); !bytes.Contains(shown, []byte("offline queued message")) {
		t.Fatalf("offline history missing: %s", shown)
	}

	api := harness.api(t, project)
	operator := api.operator()
	historyBeforeInstruction := decodeObject(t, harness.run(t, project, "chat", "history", "--json"))["messages"]
	api.updateInstruction(channelID, "Use the revised fixture instruction.", operator)
	historyAfterInstruction := decodeObject(t, harness.run(t, project, "chat", "history", "--json"))["messages"]
	beforeJSON, _ := json.Marshal(historyBeforeInstruction)
	afterJSON, _ := json.Marshal(historyAfterInstruction)
	if !bytes.Equal(beforeJSON, afterJSON) {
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
	bravoRestart := restarted.request(map[string]any{"request_id": "restart-bravo", "subject": "bravo", "command": "reconnect", "display_name": "Bravo"})
	if memberIDFromAttach(t, alphaRestart) != replacementID || memberIDFromAttach(t, bravoRestart) != bravoID {
		t.Fatal("restart substituted stable member identity")
	}
	snapshot := harness.run(t, project, "chat", "snapshot", "--json")
	if bytes.Contains(snapshot, []byte("fixture/queue")) {
		t.Fatalf("restart retained process-local status: %s", snapshot)
	}
	if history := harness.run(t, project, "chat", "show", messageID, "--json"); !bytes.Contains(history, []byte("mixed collaboration")) {
		t.Fatalf("restart lost durable message: %s", history)
	}
	restartedAPI := harness.api(t, project)
	status, attachedOperator := restartedAPI.request(http.MethodPost, "/v1/sessions/operator", map[string]any{"attach_human": true}, "")
	if status != http.StatusCreated {
		t.Fatalf("post-restart attached operator status=%d response=%#v", status, attachedOperator)
	}
	attachedHandle := attachedOperator["session_handle"].(string)
	status, restartedSnapshot := restartedAPI.request(http.MethodGet, "/v1/snapshot", nil, attachedHandle)
	caller := restartedSnapshot["caller"].(map[string]any)
	if status != http.StatusOK || caller["inbox_cursor"] != messageSequence {
		t.Fatalf("restart lost acknowledged inbox cursor: sequence=%v snapshot=%#v", messageSequence, restartedSnapshot)
	}
	restartedAPI.request(http.MethodDelete, "/v1/session", nil, attachedHandle)
	for _, public := range [][]byte{membersToBytes(members), inboxRaw, agentInboxRaw, snapshot} {
		for _, forbidden := range []string{"session_handle", "effects.ndjson", "gate_reached"} {
			if bytes.Contains(public, []byte(forbidden)) {
				t.Fatalf("public artifact leaked %q: %s", forbidden, public)
			}
		}
	}
}

func membersToBytes(value map[string]any) []byte {
	data, _ := json.Marshal(value)
	return data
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
