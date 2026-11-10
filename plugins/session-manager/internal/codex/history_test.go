package codex

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

const historyThread = "00000000-0000-7000-8000-000000000301"

// historyTransport answers each request from a handler and records the
// methods it saw, so a test can prove a read called nothing else.
type historyTransport struct {
	incoming chan []byte
	closed   chan struct{}
	once     sync.Once
	handle   func(method string, params map[string]any) (result any, rpcCode int, rpcMessage string)
	mu       sync.Mutex
	methods  []string
	params   []map[string]any
}

func (transport *historyTransport) ReadMessage() ([]byte, error) {
	select {
	case message := <-transport.incoming:
		return message, nil
	case <-transport.closed:
		return nil, io.EOF
	}
}

func (transport *historyTransport) WriteMessage(_ context.Context, message []byte) error {
	var request struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params map[string]any  `json:"params"`
	}
	if err := json.Unmarshal(message, &request); err != nil {
		return err
	}
	transport.mu.Lock()
	transport.methods = append(transport.methods, request.Method)
	transport.params = append(transport.params, request.Params)
	transport.mu.Unlock()
	result, code, text := transport.handle(request.Method, request.Params)
	if code != 0 {
		return transport.emit(map[string]any{"id": request.ID, "error": map[string]any{"code": code, "message": text}})
	}
	return transport.emit(map[string]any{"id": request.ID, "result": result})
}

func (transport *historyTransport) Close() error {
	transport.once.Do(func() { close(transport.closed) })
	return nil
}

func (transport *historyTransport) emit(value any) error {
	message, err := json.Marshal(value)
	if err != nil {
		return err
	}
	select {
	case transport.incoming <- message:
		return nil
	case <-transport.closed:
		return io.EOF
	}
}

func historyController(t *testing.T, handle func(method string, params map[string]any) (any, int, string)) (*Controller, *historyTransport) {
	t.Helper()
	transport := &historyTransport{incoming: make(chan []byte, 64), closed: make(chan struct{}), handle: handle}
	controller := newController(transport, "", time.Second, true)
	go controller.readLoop()
	t.Cleanup(func() {
		if err := controller.Close(testContext(t)); err != nil {
			t.Error(err)
		}
	})
	return controller, transport
}

func TestListTurnsSendsReadParametersAndDecodesTurns(t *testing.T) {
	controller, transport := historyController(t, func(method string, params map[string]any) (any, int, string) {
		return map[string]any{"data": []any{
			map[string]any{"id": "turn-b", "status": "failed", "startedAt": 10, "completedAt": 12, "itemsView": "summary",
				"error": map[string]any{"message": "limit", "codexErrorInfo": "usageLimitExceeded"},
				"items": []any{
					map[string]any{"type": "userMessage", "id": "u1", "clientId": "inp_a", "content": []any{map[string]any{"type": "text", "text": "hi"}}},
					map[string]any{"type": "futureThing", "id": "f1", "extra": 1},
					map[string]any{"type": "agentMessage", "id": "a1", "text": "", "phase": "final_answer"},
				}},
			map[string]any{"id": "turn-a", "status": "inProgress", "startedAt": 5, "completedAt": nil, "items": []any{}},
		}, "nextCursor": "next"}, 0, ""
	})
	page, err := controller.ListTurns(testContext(t), historyThread, "cur", 7, ItemsSummary)
	if err != nil {
		t.Fatal(err)
	}
	if page.NextCursor != "next" || len(page.Turns) != 2 {
		t.Fatalf("%+v", page)
	}
	first := page.Turns[0]
	message, kind := first.FailureInfo()
	if first.Status != "failed" || message != "limit" || kind != "usageLimitExceeded" || *first.StartedAt != 10 || *first.CompletedAt != 12 {
		t.Fatalf("%+v", first)
	}
	if len(first.Items) != 3 || first.Items[0].ClientID != "inp_a" || first.Items[0].Content[0].Text != "hi" ||
		first.Items[1].Type != "futureThing" || len(first.Items[1].Raw) == 0 || first.Items[2].Phase != "final_answer" || first.Items[2].Text != "" {
		t.Fatalf("%+v", first.Items)
	}
	if page.Turns[1].CompletedAt != nil {
		t.Fatalf("%+v", page.Turns[1])
	}
	sent := transport.params[0]
	if len(transport.methods) != 1 || transport.methods[0] != "thread/turns/list" || sent["sortDirection"] != "desc" ||
		sent["itemsView"] != "summary" || sent["limit"] != float64(7) || sent["cursor"] != "cur" || sent["threadId"] != historyThread {
		t.Fatalf("methods=%v params=%v", transport.methods, sent)
	}
}

func TestListTurnsOmitsEmptyCursorAndRefusesBadInput(t *testing.T) {
	controller, transport := historyController(t, func(string, map[string]any) (any, int, string) {
		return map[string]any{"data": []any{}, "nextCursor": nil}, 0, ""
	})
	page, err := controller.ListTurns(testContext(t), historyThread, "", 1, ItemsFull)
	if err != nil || page.NextCursor != "" || len(page.Turns) != 0 {
		t.Fatalf("%+v %v", page, err)
	}
	if _, present := transport.params[0]["cursor"]; present {
		t.Fatalf("empty cursor was sent: %v", transport.params[0])
	}
	for name, call := range map[string]func() error{
		"zero limit": func() error {
			_, err := controller.ListTurns(testContext(t), historyThread, "", 0, ItemsFull)
			return err
		},
		"bad view":   func() error { _, err := controller.ListTurns(testContext(t), historyThread, "", 1, "all"); return err },
		"bad thread": func() error { _, err := controller.ListTurns(testContext(t), "x", "", 1, ItemsFull); return err },
		"items zero": func() error { _, err := controller.ListItems(testContext(t), historyThread, "t", "", 0); return err },
		"no turn":    func() error { _, err := controller.ListItems(testContext(t), historyThread, "", "", 1); return err },
	} {
		if call() == nil {
			t.Fatalf("%s accepted", name)
		}
	}
	if len(transport.methods) != 1 {
		t.Fatalf("invalid input reached the server: %v", transport.methods)
	}
}

func TestListTurnsMethodNotFoundIsUnsupportedAndThreadNotFoundIsDistinct(t *testing.T) {
	controller, _ := historyController(t, func(method string, params map[string]any) (any, int, string) {
		if method == "thread/items/list" {
			return nil, -32600, "no rollout found for thread id " + historyThread
		}
		return nil, -32601, "Method not found"
	})
	_, err := controller.ListTurns(testContext(t), historyThread, "", 1, ItemsSummary)
	var unsupported *Unsupported
	if !errors.As(err, &unsupported) || unsupported.Method != "thread/turns/list" || IsThreadNotFound(err) {
		t.Fatalf("%v", err)
	}
	_, err = controller.ListItems(testContext(t), historyThread, "turn", "", 1)
	if errors.As(err, &unsupported) && unsupported.Method == "thread/items/list" || !IsThreadNotFound(err) {
		t.Fatalf("%v", err)
	}
}

func TestListItemsDecodesRowsAndReadsAreNonMutating(t *testing.T) {
	controller, transport := historyController(t, func(method string, params map[string]any) (any, int, string) {
		return map[string]any{"data": []any{map[string]any{
			"turnId": "turn-a", "startedAtMs": 1000, "completedAtMs": 2000,
			"item": map[string]any{"type": "commandExecution", "id": "exec-1", "command": "ls", "status": "completed", "exitCode": 0, "aggregatedOutput": "out"},
		}}, "nextCursor": nil}, 0, ""
	})
	page, err := controller.ListItems(testContext(t), historyThread, "turn-a", "", 5)
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("%+v %v", page, err)
	}
	row := page.Items[0]
	if row.TurnID != "turn-a" || *row.StartedAtMs != 1000 || row.Item.Command != "ls" || *row.Item.ExitCode != 0 || *row.Item.AggregatedOutput != "out" {
		t.Fatalf("%+v", row)
	}
	for _, method := range transport.methods {
		if method == "thread/resume" || method == "turn/start" || method == "thread/start" {
			t.Fatalf("a read called %s", method)
		}
	}
}

func TestThreadStatusReadsMetadataOnly(t *testing.T) {
	controller, transport := historyController(t, func(method string, params map[string]any) (any, int, string) {
		return map[string]any{"thread": map[string]any{"id": historyThread, "sessionId": historyThread, "source": "appServer", "status": map[string]any{"type": "notLoaded"}, "turns": []any{}}}, 0, ""
	})
	status, err := controller.ThreadStatus(testContext(t), historyThread)
	if err != nil || status != "notLoaded" {
		t.Fatalf("%q %v", status, err)
	}
	if transport.methods[0] != "thread/read" || transport.params[0]["includeTurns"] != false {
		t.Fatalf("%v %v", transport.methods, transport.params)
	}
}

func TestLiveItemsReturnsRetainedItemNotificationsOfOneThread(t *testing.T) {
	controller, transport := historyController(t, func(string, map[string]any) (any, int, string) { return map[string]any{}, 0, "" })
	started := map[string]any{"threadId": historyThread, "turnId": "turn-a", "item": map[string]any{"type": "commandExecution", "id": "exec-1", "command": "sleep 20", "status": "inProgress", "startedAtMs": 1792279216458}}
	for _, notification := range []map[string]any{
		{"method": "item/started", "params": started},
		{"method": "item/started", "params": map[string]any{"threadId": "00000000-0000-7000-8000-000000000399", "turnId": "x", "item": map[string]any{"type": "commandExecution", "id": "other"}}},
		{"method": "item/agentMessage/delta", "params": map[string]any{"threadId": historyThread}},
		{"method": "item/completed", "params": map[string]any{"threadId": historyThread, "turnId": "turn-a", "item": map[string]any{"type": "commandExecution", "id": "exec-1", "status": "completed"}}},
	} {
		if err := transport.emit(notification); err != nil {
			t.Fatal(err)
		}
	}
	notificationBarrier(t, controller)
	items := controller.LiveItems(historyThread)
	if len(items) != 2 || items[0].Method != "item/started" || items[0].Item.ID != "exec-1" || items[0].Item.Status != "inProgress" ||
		items[0].TurnID != "turn-a" || *items[0].Item.StartedAtMs != 1792279216458 || items[1].Method != "item/completed" || items[0].Sequence >= items[1].Sequence {
		t.Fatalf("%+v", items)
	}
	if again := controller.LiveItems(historyThread); len(again) != 2 {
		t.Fatalf("a read consumed the buffer: %+v", again)
	}
	if LiveNotificationRetention != 4096 {
		t.Fatal(LiveNotificationRetention)
	}
}

// A thread is loaded again with exactly the settings the controller used to
// start or resume it, and a thread it never loaded is refused.
func TestLoadThreadReusesTheSettingsOfTheEarlierResume(t *testing.T) {
	work := t.TempDir()
	controller, transport := historyController(t, func(method string, params map[string]any) (any, int, string) {
		if method != "thread/resume" {
			return map[string]any{}, 0, ""
		}
		return map[string]any{
			"thread": map[string]any{"id": historyThread, "sessionId": historyThread, "cliVersion": "", "cwd": work, "model": "m", "reasoningEffort": "low",
				"source": "appServer", "parentThreadId": nil, "status": map[string]any{"type": "idle"}, "turns": []any{}},
			"cwd": work, "model": "m", "reasoningEffort": "low", "sandbox": map[string]any{"type": "dangerFullAccess"}, "approvalPolicy": "never",
		}, 0, ""
	})
	if err := controller.LoadThread(testContext(t), historyThread); !errors.Is(err, ErrNotLoadable) {
		t.Fatalf("a thread never loaded by this controller = %v", err)
	}
	options := ResumeOptions{ThreadID: historyThread, CWD: work, Model: "m", ReasoningEffort: "low", Sandbox: "danger-full-access",
		Config: map[string]any{"mcp_servers": map[string]any{"teamup": map[string]any{"command": "x"}}}}
	if _, err := controller.Resume(testContext(t), options); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if err := controller.LoadThread(testContext(t), historyThread); err != nil {
		t.Fatal(err)
	}
	transport.mu.Lock()
	defer transport.mu.Unlock()
	if len(transport.params) != 2 {
		t.Fatalf("calls = %v", transport.methods)
	}
	first, second := transport.params[0], transport.params[1]
	for _, key := range []string{"threadId", "cwd", "model", "sandbox", "approvalPolicy"} {
		if first[key] != second[key] {
			t.Fatalf("%s changed on load: %v -> %v", key, first[key], second[key])
		}
	}
	if encoded(first["config"]) != encoded(second["config"]) || !strings.Contains(encoded(second["config"]), "mcp_servers") {
		t.Fatalf("config changed on load: %v -> %v", first["config"], second["config"])
	}
}

func encoded(value any) string { data, _ := json.Marshal(value); return string(data) }
