//go:build linux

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

const sharedFixtureThreadID = "00000000-0000-7000-8000-000000000072"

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
	if !controllerSawSettings(first, sharedFixtureThreadID, "medium") {
		t.Fatal("origin controller did not observe the other client's settings notification")
	}
	if err = second.Close(testContext(t)); err != nil {
		t.Fatal(err)
	}
	if _, err = first.Read(testContext(t), sharedFixtureThreadID, false); err != nil {
		t.Fatalf("remaining controller failed after peer disconnect: %v", err)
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

type sharedAppServerFixture struct {
	mu         sync.Mutex
	peers      map[*sharedFixturePeer]struct{}
	thread     map[string]any
	workspace  string
	home       string
	socketPath string
	server     *http.Server
	listener   net.Listener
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
		peers: make(map[*sharedFixturePeer]struct{}), workspace: workspace,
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
	t.Cleanup(func() {
		shutdownContext, cancel := contextWithTimeout()
		defer cancel()
		_ = fixture.server.Shutdown(shutdownContext)
		_ = fixture.listener.Close()
	})
	return fixture
}

func contextWithTimeout() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), time.Second)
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
		if json.Unmarshal(data, &request) != nil || request.Method == "" {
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
			"userAgent": "codex-cli/" + PinnedVersion, "platformFamily": "unix", "platformOs": "linux", "codexHome": fixture.home,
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
		fixture.mu.Unlock()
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
	default:
		return false
	}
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

func (peer *sharedFixturePeer) write(value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	peer.writeMu.Lock()
	defer peer.writeMu.Unlock()
	return peer.connection.WriteMessage(websocket.TextMessage, data)
}
