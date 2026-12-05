//go:build linux || darwin

package codex

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

const (
	sharedFixtureThreadID = "00000000-0000-7000-8000-000000000072"
	sharedFixtureTurnID   = "00000000-0000-7001-8000-000000000073"
)

func TestTwoControllersShareOneUnixWebSocketAppServer(t *testing.T) {
	workspace := privateDir(t)
	fixture := newSharedAppServerFixture(t, workspace)
	first, err := connectUnixController(testContext(t), fixture.socketPath, PinnedVersion, time.Second, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close(testContext(t))
	second, err := connectUnixController(testContext(t), fixture.socketPath, PinnedVersion, time.Second, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close(testContext(t))

	started, err := first.Start(testContext(t), profileStart(workspace))
	if err != nil || started.Thread.ID != sharedFixtureThreadID {
		t.Fatalf("start=%+v err=%v", started, err)
	}
	resumed, err := second.Resume(testContext(t), profileResume(sharedFixtureThreadID, workspace))
	if err != nil || resumed.Thread.ID != sharedFixtureThreadID {
		t.Fatalf("resume=%+v err=%v", resumed, err)
	}
	updated, err := second.UpdateSettings(testContext(t), sharedFixtureThreadID, "fixture-model", "medium")
	if err != nil || updated.ReasoningEffort != "medium" {
		t.Fatalf("settings=%+v err=%v", updated, err)
	}
	read, err := first.Read(testContext(t), sharedFixtureThreadID, false)
	if err != nil || read.ReasoningEffort == nil || *read.ReasoningEffort != "medium" {
		t.Fatalf("cross-client read=%+v err=%v", read, err)
	}
	if !waitForSharedCondition(time.Second, func() bool {
		return controllerSawSettings(first, sharedFixtureThreadID, "medium")
	}) {
		t.Fatal("origin controller did not observe the other client's settings notification")
	}
	turn, err := second.StartOnboarding(testContext(t), sharedFixtureThreadID, "shared-start", "begin shared work")
	if err != nil || turn.ID != sharedFixtureTurnID || turn.Status != "inProgress" {
		t.Fatalf("active turn=%+v err=%v", turn, err)
	}
	steered, err := first.Steer(testContext(t), sharedFixtureThreadID, sharedFixtureTurnID, "shared-steer", "apply the correction")
	if err != nil || steered.ThreadID != sharedFixtureThreadID || steered.TurnID != sharedFixtureTurnID {
		t.Fatalf("cross-client steer=%+v err=%v", steered, err)
	}
	if !waitForSharedCondition(time.Second, func() bool {
		return controllerSawCorrelation(second, "item/started", sharedFixtureThreadID, sharedFixtureTurnID, "shared-steer")
	}) {
		t.Fatal("origin controller did not observe the other client's correlated steer event")
	}
	if got := fixture.steerEffectCount("shared-steer"); got != 1 {
		t.Fatalf("steer effects=%d, want exactly one", got)
	}
	if err = second.Close(testContext(t)); err != nil {
		t.Fatal(err)
	}
	if _, err = first.Read(testContext(t), sharedFixtureThreadID, false); err != nil {
		t.Fatalf("remaining controller failed after peer disconnect: %v", err)
	}
}

func TestSharedUnixWebSocketServerExitTerminatesEveryController(t *testing.T) {
	workspace := privateDir(t)
	fixture := newSharedAppServerFixture(t, workspace)
	first, err := connectUnixController(testContext(t), fixture.socketPath, PinnedVersion, time.Second, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close(context.Background())
	second, err := connectUnixController(testContext(t), fixture.socketPath, PinnedVersion, time.Second, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close(context.Background())
	started, err := first.Start(testContext(t), profileStart(workspace))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = second.Resume(testContext(t), profileResume(started.Thread.ID, workspace)); err != nil {
		t.Fatal(err)
	}

	fixture.stop()
	for index, controller := range []*Controller{first, second} {
		select {
		case <-controller.Done():
		case <-time.After(time.Second):
			t.Fatalf("controller %d did not observe shared server exit", index)
		}
		_, readErr := controller.Read(testContext(t), sharedFixtureThreadID, false)
		native, ok := AsControllerError(readErr)
		if !ok || native.Kind != ErrorTransport || !native.DefiniteNoEffect || native.OutcomeUnknown {
			t.Fatalf("controller %d post-exit read=%+v err=%v", index, native, readErr)
		}
	}
}

func TestSharedUnixWebSocketMutationAfterPeerExitIsDefiniteNoEffect(t *testing.T) {
	fixture := newSharedAppServerFixture(t, privateDir(t))
	controller, err := connectUnixController(testContext(t), fixture.socketPath, PinnedVersion, time.Second, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer controller.Close(context.Background())
	fixture.stop()
	select {
	case <-controller.Done():
	case <-time.After(time.Second):
		t.Fatal("controller did not observe peer exit")
	}
	_, err = controller.Start(testContext(t), profileStart(privateDir(t)))
	native, ok := AsControllerError(err)
	if !ok || native.Kind != ErrorTransport || !native.DefiniteNoEffect || native.OutcomeUnknown {
		t.Fatalf("post-exit mutation=%+v err=%v", native, err)
	}
}

func TestSharedUnixWebSocketLostMutationResponseIsUnknownAndNotRetried(t *testing.T) {
	workspace := privateDir(t)
	fixture := newSharedAppServerFixture(t, workspace)
	fixture.dropNextResponse("thread/start")
	controller, err := connectUnixController(testContext(t), fixture.socketPath, PinnedVersion, time.Second, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer controller.Close(context.Background())
	_, err = controller.Start(testContext(t), profileStart(workspace))
	native, ok := AsControllerError(err)
	if !ok || native.Kind != ErrorTransport || native.DefiniteNoEffect || !native.OutcomeUnknown {
		t.Fatalf("lost mutation response=%+v err=%v", native, err)
	}
	if got := fixture.droppedEffectCount("thread/start"); got != 1 {
		t.Fatalf("native mutation effects=%d, want exactly one", got)
	}
	if thread := fixture.copyThread(); thread == nil || thread["id"] != sharedFixtureThreadID {
		t.Fatalf("accepted mutation did not reach native state: %+v", thread)
	}
}

func TestSharedUnixWebSocketAttachableControllerIgnoresValidatedBroadcastUserInput(t *testing.T) {
	workspace := privateDir(t)
	fixture := newSharedAppServerFixture(t, workspace)
	controller, err := connectUnixController(testContext(t), fixture.socketPath, PinnedVersion, time.Second, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer controller.Close(testContext(t))
	controller.ignoreSharedUserInput.Store(true)
	if _, err = controller.Start(testContext(t), profileStart(workspace)); err != nil {
		t.Fatal(err)
	}
	fixture.broadcastRequest(0, "item/tool/requestUserInput", map[string]any{
		"threadId": sharedFixtureThreadID,
		"turnId":   sharedFixtureTurnID,
		"itemId":   "fixture-request-user-input",
		"questions": []map[string]any{{
			"id": "choice", "header": "Choice", "question": "Choose one",
			"options": []map[string]string{{"label": "A", "description": "Choose A"}},
		}},
		"isBlocking": true,
	})
	if !waitForSharedCondition(time.Second, func() bool {
		_, readErr := controller.Read(testContext(t), sharedFixtureThreadID, false)
		return readErr == nil
	}) {
		t.Fatal("attachable controller did not remain usable after broadcast user input")
	}
	if got := fixture.serverRequestResponseCount(); got != 0 {
		t.Fatalf("Teamup answered a foreign user-input request %d times", got)
	}
}

func TestValidServerRequestID(t *testing.T) {
	for _, test := range []struct {
		name string
		raw  string
		want bool
	}{
		{name: "zero", raw: `0`, want: true},
		{name: "negative", raw: `-1`, want: true},
		{name: "string", raw: `"request-1"`, want: true},
		{name: "null", raw: `null`, want: false},
		{name: "empty string", raw: `""`, want: false},
		{name: "object", raw: `{}`, want: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := validServerRequestID(json.RawMessage(test.raw)); got != test.want {
				t.Fatalf("validServerRequestID(%s)=%t, want %t", test.raw, got, test.want)
			}
		})
	}
}

func TestSharedUnixWebSocketAttachableControllerRejectsMalformedBroadcastUserInput(t *testing.T) {
	fixture := newSharedAppServerFixture(t, privateDir(t))
	controller, err := connectUnixController(testContext(t), fixture.socketPath, PinnedVersion, time.Second, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	controller.ignoreSharedUserInput.Store(true)
	fixture.broadcastRequest(0, "item/tool/requestUserInput", map[string]any{})
	select {
	case <-controller.Done():
	case <-time.After(time.Second):
		t.Fatal("attachable controller did not reject malformed broadcast user input")
	}
	controller.mu.Lock()
	terminal := controller.terminalErr
	controller.mu.Unlock()
	native, ok := AsControllerError(terminal)
	if !ok || native.Kind != ErrorProtocol || native.Method != "item/tool/requestUserInput" || native.Message != "unexpected server request" {
		t.Fatalf("malformed broadcast terminal=%+v err=%v", native, terminal)
	}
	if err = controller.Close(testContext(t)); err != nil {
		t.Fatal(err)
	}
	if got := fixture.serverRequestResponseCount(); got != 0 {
		t.Fatalf("Teamup answered malformed user-input request %d times", got)
	}
}

func TestSharedUnixWebSocketServerRequestsFailClosedWithoutAnswer(t *testing.T) {
	methods := []string{
		"item/commandExecution/requestApproval",
		"item/fileChange/requestApproval",
		"item/tool/requestUserInput",
		"mcpServer/elicitation/request",
		"item/permissions/requestApproval",
		"item/tool/call",
		"account/chatgptAuthTokens/refresh",
		"attestation/generate",
		"currentTime/read",
		"applyPatchApproval",
		"execCommandApproval",
	}
	for _, method := range methods {
		t.Run(method, func(t *testing.T) {
			fixture := newSharedAppServerFixture(t, privateDir(t))
			controller, err := connectUnixController(testContext(t), fixture.socketPath, PinnedVersion, time.Second, time.Second)
			if err != nil {
				t.Fatal(err)
			}
			fixture.broadcastRequest(9001, method, map[string]any{})
			select {
			case <-controller.Done():
			case <-time.After(time.Second):
				t.Fatal("controller did not fail on an unowned server request")
			}
			controller.mu.Lock()
			terminal := controller.terminalErr
			controller.mu.Unlock()
			native, ok := AsControllerError(terminal)
			if !ok || native.Kind != ErrorProtocol || native.Message != "unexpected server request" {
				t.Fatalf("terminal=%+v err=%v", native, terminal)
			}
			if err = controller.Close(testContext(t)); err != nil {
				t.Fatal(err)
			}
			if !waitForSharedCondition(time.Second, func() bool { return fixture.peerCount() == 0 }) {
				t.Fatal("failed controller connection remained open")
			}
			if got := fixture.serverRequestResponseCount(); got != 0 {
				t.Fatalf("Teamup answered an unowned server request %d times", got)
			}
		})
	}
}

func controllerSawSettings(controller *Controller, threadID, effort string) bool {
	controller.mu.Lock()
	defer controller.mu.Unlock()
	for _, event := range controller.notificationHistory {
		if event.Method != "thread/settings/updated" {
			continue
		}
		var value struct {
			ThreadID       string `json:"threadId"`
			ThreadSettings struct {
				Effort *string `json:"effort"`
			} `json:"threadSettings"`
		}
		if json.Unmarshal(event.Params, &value) == nil && value.ThreadID == threadID && value.ThreadSettings.Effort != nil && *value.ThreadSettings.Effort == effort {
			return true
		}
	}
	return false
}

func controllerSawCorrelation(controller *Controller, method, threadID, turnID, correlation string) bool {
	controller.mu.Lock()
	defer controller.mu.Unlock()
	for _, event := range controller.notificationHistory {
		if event.Method != method {
			continue
		}
		var value struct {
			ThreadID string `json:"threadId"`
			TurnID   string `json:"turnId"`
			Item     struct {
				ClientID string `json:"clientId"`
			} `json:"item"`
		}
		if json.Unmarshal(event.Params, &value) == nil && value.ThreadID == threadID && value.TurnID == turnID && value.Item.ClientID == correlation {
			return true
		}
	}
	return false
}

func waitForSharedCondition(timeout time.Duration, condition func() bool) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if condition() {
			return true
		}
		time.Sleep(time.Millisecond)
	}
	return condition()
}

type sharedAppServerFixture struct {
	mu                     sync.Mutex
	peers                  map[*sharedFixturePeer]struct{}
	thread                 map[string]any
	steerEffects           map[string]int
	serverRequestResponses int
	dropResponseMethod     string
	droppedEffects         map[string]int
	workspace              string
	home                   string
	socketPath             string
	server                 *http.Server
	listener               net.Listener
	stopOnce               sync.Once
}

type sharedFixturePeer struct {
	connection *websocket.Conn
	writeMu    sync.Mutex
}

func newSharedAppServerFixture(t *testing.T, workspace string) *sharedAppServerFixture {
	t.Helper()
	directory := privateDir(t)
	listener, socketPath := listenTestUnixSocket(t, directory)
	if err := os.Chmod(socketPath, 0o600); err != nil {
		listener.Close()
		t.Fatal(err)
	}
	fixture := &sharedAppServerFixture{
		peers: make(map[*sharedFixturePeer]struct{}), steerEffects: make(map[string]int), droppedEffects: make(map[string]int), workspace: workspace,
		home: privateDir(t), socketPath: socketPath, listener: listener,
	}
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	fixture.server = &http.Server{Handler: http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		connection, err := upgrader.Upgrade(response, request, nil)
		if err != nil {
			return
		}
		peer := &sharedFixturePeer{connection: connection}
		fixture.mu.Lock()
		fixture.peers[peer] = struct{}{}
		fixture.mu.Unlock()
		defer func() {
			fixture.mu.Lock()
			delete(fixture.peers, peer)
			fixture.mu.Unlock()
			_ = connection.Close()
		}()
		fixture.servePeer(peer)
	})}
	go func() { _ = fixture.server.Serve(listener) }()
	t.Cleanup(fixture.stop)
	return fixture
}

func (fixture *sharedAppServerFixture) servePeer(peer *sharedFixturePeer) {
	for {
		messageType, data, err := peer.connection.ReadMessage()
		if err != nil || messageType != websocket.TextMessage {
			return
		}
		var request struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(data, &request) != nil {
			return
		}
		if request.Method == "" {
			fixture.mu.Lock()
			fixture.serverRequestResponses++
			fixture.mu.Unlock()
			return
		}
		if len(request.ID) == 0 {
			if request.Method != "initialized" {
				return
			}
			continue
		}
		if !fixture.handleRequest(peer, request.ID, request.Method, request.Params) {
			return
		}
	}
}

func (fixture *sharedAppServerFixture) handleRequest(peer *sharedFixturePeer, id json.RawMessage, method string, raw json.RawMessage) bool {
	switch method {
	case "initialize":
		return peer.write(map[string]any{"id": json.RawMessage(id), "result": map[string]any{
			"userAgent": "codex-cli/" + PinnedVersion, "platformFamily": "unix", "platformOs": hostPlatformOS(), "codexHome": fixture.home,
		}}) == nil
	case "thread/start":
		var params struct {
			CWD     string `json:"cwd"`
			Model   string `json:"model"`
			Effort  string `json:"effort"`
			Sandbox string `json:"sandbox"`
		}
		if json.Unmarshal(raw, &params) != nil || params.CWD != fixture.workspace || params.Model != "fixture-model" || params.Sandbox != "danger-full-access" {
			return false
		}
		var complete map[string]any
		if json.Unmarshal(raw, &complete) != nil {
			return false
		}
		config, _ := complete["config"].(map[string]any)
		effort, _ := config["model_reasoning_effort"].(string)
		if effort == "" {
			return false
		}
		fixture.mu.Lock()
		fixture.thread = fixture.threadShape(params.Model, effort)
		envelope := fixture.envelopeLocked()
		dropResponse := fixture.dropResponseMethod == "thread/start"
		if dropResponse {
			fixture.dropResponseMethod = ""
			fixture.droppedEffects["thread/start"]++
		}
		fixture.mu.Unlock()
		if dropResponse {
			_ = peer.connection.Close()
			return false
		}
		if peer.write(map[string]any{"id": json.RawMessage(id), "result": envelope}) != nil {
			return false
		}
		fixture.broadcast("thread/started", map[string]any{"thread": fixture.copyThread()})
		return true
	case "thread/resume":
		fixture.mu.Lock()
		envelope := fixture.envelopeLocked()
		fixture.mu.Unlock()
		return envelope != nil && peer.write(map[string]any{"id": json.RawMessage(id), "result": envelope}) == nil
	case "thread/read":
		thread := fixture.copyThread()
		return thread != nil && peer.write(map[string]any{"id": json.RawMessage(id), "result": map[string]any{"thread": thread}}) == nil
	case "thread/settings/update":
		var params struct {
			ThreadID string `json:"threadId"`
			Model    string `json:"model"`
			Effort   string `json:"effort"`
		}
		if json.Unmarshal(raw, &params) != nil || params.ThreadID != sharedFixtureThreadID || params.Model == "" || params.Effort == "" {
			return false
		}
		fixture.mu.Lock()
		fixture.thread["model"] = params.Model
		fixture.thread["reasoningEffort"] = params.Effort
		fixture.mu.Unlock()
		if peer.write(map[string]any{"id": json.RawMessage(id), "result": map[string]any{}}) != nil {
			return false
		}
		fixture.broadcast("thread/settings/updated", map[string]any{
			"threadId": params.ThreadID, "threadSettings": map[string]any{"model": params.Model, "effort": params.Effort},
		})
		return true
	case "turn/start":
		var params struct {
			ThreadID    string `json:"threadId"`
			Correlation string `json:"clientUserMessageId"`
			Input       []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"input"`
		}
		if json.Unmarshal(raw, &params) != nil || params.ThreadID != sharedFixtureThreadID || params.Correlation != "shared-start" ||
			len(params.Input) != 1 || params.Input[0].Type != "text" || params.Input[0].Text != "begin shared work" {
			return false
		}
		turn := map[string]any{
			"id": sharedFixtureTurnID, "status": "inProgress",
			"items": []any{map[string]any{"type": "userMessage", "clientId": params.Correlation}},
		}
		fixture.mu.Lock()
		if fixture.thread == nil || fixture.thread["status"].(map[string]any)["type"] != "idle" {
			fixture.mu.Unlock()
			return false
		}
		fixture.thread["status"] = map[string]any{"type": "active"}
		fixture.thread["turns"] = []any{turn}
		fixture.mu.Unlock()
		if peer.write(map[string]any{"id": json.RawMessage(id), "result": map[string]any{"turn": turn}}) != nil {
			return false
		}
		fixture.broadcast("turn/started", map[string]any{"threadId": params.ThreadID, "turn": turn})
		return true
	case "turn/steer":
		var params struct {
			ThreadID       string `json:"threadId"`
			ExpectedTurnID string `json:"expectedTurnId"`
			Correlation    string `json:"clientUserMessageId"`
			Input          []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"input"`
		}
		if json.Unmarshal(raw, &params) != nil || params.ThreadID != sharedFixtureThreadID || params.ExpectedTurnID != sharedFixtureTurnID ||
			params.Correlation != "shared-steer" || len(params.Input) != 1 || params.Input[0].Type != "text" || params.Input[0].Text != "apply the correction" {
			return false
		}
		fixture.mu.Lock()
		if fixture.thread == nil || fixture.thread["status"].(map[string]any)["type"] != "active" || fixture.steerEffects[params.Correlation] != 0 {
			fixture.mu.Unlock()
			return false
		}
		fixture.steerEffects[params.Correlation]++
		fixture.mu.Unlock()
		if peer.write(map[string]any{"id": json.RawMessage(id), "result": map[string]any{"turnId": params.ExpectedTurnID}}) != nil {
			return false
		}
		fixture.broadcast("item/started", map[string]any{
			"threadId": params.ThreadID, "turnId": params.ExpectedTurnID,
			"item": map[string]any{"type": "userMessage", "clientId": params.Correlation, "text": params.Input[0].Text},
		})
		return true
	default:
		return false
	}
}

func (fixture *sharedAppServerFixture) steerEffectCount(correlation string) int {
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	return fixture.steerEffects[correlation]
}

func (fixture *sharedAppServerFixture) dropNextResponse(method string) {
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	fixture.dropResponseMethod = method
}

func (fixture *sharedAppServerFixture) droppedEffectCount(method string) int {
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	return fixture.droppedEffects[method]
}

func (fixture *sharedAppServerFixture) threadShape(model, effort string) map[string]any {
	return map[string]any{
		"id": sharedFixtureThreadID, "sessionId": sharedFixtureThreadID,
		"cliVersion": PinnedVersion, "cwd": fixture.workspace, "model": model,
		"reasoningEffort": effort, "source": "appServer", "parentThreadId": nil,
		"status": map[string]any{"type": "idle"}, "turns": []any{},
	}
}

func (fixture *sharedAppServerFixture) envelopeLocked() map[string]any {
	if fixture.thread == nil {
		return nil
	}
	return map[string]any{
		"thread": fixture.cloneThreadLocked(), "cwd": fixture.workspace,
		"model": fixture.thread["model"], "reasoningEffort": fixture.thread["reasoningEffort"],
		"sandbox": map[string]any{"type": "dangerFullAccess"}, "approvalPolicy": "never",
	}
}

func (fixture *sharedAppServerFixture) copyThread() map[string]any {
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	return fixture.cloneThreadLocked()
}

func (fixture *sharedAppServerFixture) cloneThreadLocked() map[string]any {
	if fixture.thread == nil {
		return nil
	}
	encoded, _ := json.Marshal(fixture.thread)
	var clone map[string]any
	_ = json.Unmarshal(encoded, &clone)
	return clone
}

func (fixture *sharedAppServerFixture) broadcast(method string, params any) {
	fixture.mu.Lock()
	peers := make([]*sharedFixturePeer, 0, len(fixture.peers))
	for peer := range fixture.peers {
		peers = append(peers, peer)
	}
	fixture.mu.Unlock()
	for _, peer := range peers {
		_ = peer.write(map[string]any{"method": method, "params": params})
	}
}

func (fixture *sharedAppServerFixture) broadcastRequest(id int64, method string, params any) {
	fixture.mu.Lock()
	peers := make([]*sharedFixturePeer, 0, len(fixture.peers))
	for peer := range fixture.peers {
		peers = append(peers, peer)
	}
	fixture.mu.Unlock()
	for _, peer := range peers {
		_ = peer.write(map[string]any{"id": id, "method": method, "params": params})
	}
}

func (fixture *sharedAppServerFixture) peerCount() int {
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	return len(fixture.peers)
}

func (fixture *sharedAppServerFixture) serverRequestResponseCount() int {
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	return fixture.serverRequestResponses
}

func (fixture *sharedAppServerFixture) stop() {
	fixture.stopOnce.Do(func() {
		fixture.mu.Lock()
		peers := make([]*sharedFixturePeer, 0, len(fixture.peers))
		for peer := range fixture.peers {
			peers = append(peers, peer)
		}
		fixture.mu.Unlock()
		for _, peer := range peers {
			_ = peer.connection.Close()
		}
		_ = fixture.server.Close()
		_ = fixture.listener.Close()
	})
}

func (peer *sharedFixturePeer) write(value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	peer.writeMu.Lock()
	defer peer.writeMu.Unlock()
	return peer.connection.WriteMessage(websocket.TextMessage, data)
}
