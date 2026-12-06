package acp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"

	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
)

const fixtureSessionID = "11111111-1111-4111-8111-111111111111"

func TestControllerCreateLoadPromptPermissionAndClose(t *testing.T) {
	controller := launchFixture(t, "normal")
	pid := controller.ProcessID()
	if identity, err := nativeprocess.LocalObserver().Capture(pid); err != nil || !identity.Valid() {
		t.Fatalf("native process %d identity=%+v: %v", pid, identity, err)
	}
	capabilities, err := controller.Initialize(testContext(t))
	if err != nil {
		t.Fatal(err)
	}
	if capabilities.ProtocolVersion != 1 || capabilities.AgentName != "copilot" || capabilities.AgentVersion != "1.0.105" || !capabilities.LoadSession || !capabilities.HTTPMCP || !capabilities.SSEMCP || !capabilities.CloseSession || !capabilities.ListSessions {
		t.Fatalf("capabilities = %#v", capabilities)
	}
	server := fixtureServer()
	session, err := controller.NewSession(testContext(t), t.TempDir(), []MCPServer{server})
	if err != nil {
		t.Fatal(err)
	}
	if session.ID != fixtureSessionID || len(session.ConfigOptions) != 1 {
		t.Fatalf("session = %#v", session)
	}
	loaded, err := controller.LoadSession(testContext(t), filepath.Clean(t.TempDir()), fixtureSessionID, []MCPServer{server})
	if err != nil || loaded.ID != fixtureSessionID {
		t.Fatalf("load = %#v, %v", loaded, err)
	}
	workspace := filepath.Clean(t.TempDir())
	listed, err := controller.ListSessions(testContext(t), workspace)
	if err != nil || len(listed) != 1 || listed[0].ID != fixtureSessionID || listed[0].CWD != workspace {
		t.Fatalf("list = %#v, %v", listed, err)
	}
	first, err := controller.ListSessionPage(testContext(t), workspace, nil)
	if err != nil || len(first.Sessions) != 1 || first.NextCursor == nil || *first.NextCursor != "p2" {
		t.Fatalf("first page = %#v, %v", first, err)
	}
	second, err := controller.ListSessionPage(testContext(t), workspace, first.NextCursor)
	if err != nil || len(second.Sessions) != 0 || second.NextCursor != nil {
		t.Fatalf("second page = %#v, %v", second, err)
	}
	result, err := controller.Prompt(testContext(t), fixtureSessionID, "call the Teamup attach tool")
	if err != nil || result.SessionID != fixtureSessionID || result.StopReason != "end_turn" {
		t.Fatalf("prompt = %#v, %v", result, err)
	}
	if _, err = controller.Cancel(testContext(t), fixtureSessionID); err == nil {
		t.Fatal("cancel without an active task should fail with no effect")
	}
	if err = controller.CloseSession(testContext(t), fixtureSessionID); err != nil {
		t.Fatal(err)
	}
}

func TestControllerPromptLossIsOutcomeUnknown(t *testing.T) {
	controller := launchFixture(t, "drop-prompt")
	if _, err := controller.Initialize(testContext(t)); err != nil {
		t.Fatal(err)
	}
	_, err := controller.Prompt(testContext(t), fixtureSessionID, "one native effect")
	failure, ok := AsControllerError(err)
	if !ok || !failure.OutcomeUnknown || failure.DefiniteNoEffect {
		t.Fatalf("prompt loss = %#v, %v", failure, err)
	}
}

func TestControllerRejectsUnsafeSessionInputBeforeWrite(t *testing.T) {
	controller := launchFixture(t, "normal")
	for _, test := range []struct {
		name    string
		cwd     string
		servers []MCPServer
	}{
		{"relative cwd", ".", []MCPServer{fixtureServer()}},
		{"too many servers", t.TempDir(), make([]MCPServer, 9)},
		{"non-loopback", t.TempDir(), []MCPServer{{Type: "http", Name: "teamup", URL: "http://localhost:1/mcp", Headers: []HTTPHeader{{Name: "Authorization", Value: "Bearer x"}}}}},
		{"no auth header", t.TempDir(), []MCPServer{{Type: "http", Name: "teamup", URL: "http://127.0.0.1:1/mcp"}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := controller.NewSession(testContext(t), test.cwd, test.servers); err == nil {
				t.Fatal("invalid session request succeeded")
			}
		})
	}
}

func TestControllerCloseConfirmsForcedStopAfterGrace(t *testing.T) {
	const grace = 300 * time.Millisecond
	controller, err := Launch(context.Background(), LaunchOptions{
		Executable: os.Args[0], Args: []string{"-test.run=^TestACPHelperProcess$"}, Directory: t.TempDir(),
		Environment: append(os.Environ(), "TEAMUP_ACP_HELPER=1", "TEAMUP_ACP_HELPER_MODE=ignore-close"), CloseGrace: grace,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = controller.Initialize(testContext(t)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	started := time.Now()
	if err = controller.Close(ctx); err != nil {
		t.Fatalf("forced close = %v", err)
	}
	elapsed := time.Since(started)
	if elapsed < grace {
		t.Fatalf("forced close took %v, want at least the %v grace", elapsed, grace)
	}
	if runtime.GOOS == "windows" && elapsed >= 550*time.Millisecond {
		t.Fatalf("Windows job survived the first grace: close took %v", elapsed)
	}
	select {
	case <-controller.Done():
	case <-time.After(time.Second):
		t.Fatal("forced process stop was not observed")
	}
}

func fixtureServer() MCPServer {
	return MCPServer{Type: "http", Name: "teamup", URL: "http://127.0.0.1:54321/mcp", Headers: []HTTPHeader{{Name: "Authorization", Value: "Bearer fixture"}}}
}

func launchFixture(t *testing.T, mode string) *Controller {
	t.Helper()
	controller, err := Launch(context.Background(), LaunchOptions{
		Executable: os.Args[0], Args: []string{"-test.run=^TestACPHelperProcess$"}, Directory: t.TempDir(),
		Environment: append(os.Environ(), "TEAMUP_ACP_HELPER=1", "TEAMUP_ACP_HELPER_MODE="+mode), CloseGrace: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = controller.Close(ctx)
	})
	return controller
}

func testContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestACPHelperProcess(t *testing.T) {
	if os.Getenv("TEAMUP_ACP_HELPER") != "1" {
		return
	}
	if os.Getenv("TEAMUP_ACP_HELPER_MODE") == "ignore-close" {
		signal.Ignore(syscall.SIGTERM)
	}
	reader := bufio.NewScanner(os.Stdin)
	writer := json.NewEncoder(os.Stdout)
	for reader.Scan() {
		var request envelope
		if json.Unmarshal(reader.Bytes(), &request) != nil {
			os.Exit(9)
		}
		if request.Method == "session/cancel" {
			continue
		}
		var id int64
		if json.Unmarshal(request.ID, &id) != nil {
			os.Exit(8)
		}
		switch request.Method {
		case "initialize":
			writeFixtureResult(writer, id, map[string]any{
				"protocolVersion": 1,
				"agentInfo":       map[string]string{"name": "copilot", "version": "1.0.105"},
				"agentCapabilities": map[string]any{
					"loadSession": true, "mcpCapabilities": map[string]bool{"http": true, "sse": true},
					"sessionCapabilities": map[string]any{"close": map[string]any{}, "list": map[string]any{}},
				},
			})
		case "session/new":
			writeFixtureResult(writer, id, map[string]any{"sessionId": fixtureSessionID, "configOptions": []any{map[string]any{"id": "model"}}})
		case "session/load":
			writeFixtureResult(writer, id, map[string]any{})
		case "session/list":
			var params struct {
				CWD    string  `json:"cwd"`
				Cursor *string `json:"cursor"`
			}
			if json.Unmarshal(request.Params, &params) != nil || params.CWD == "" {
				os.Exit(5)
			}
			if params.Cursor != nil {
				if *params.Cursor != "p2" {
					os.Exit(5)
				}
				writeFixtureResult(writer, id, map[string]any{"sessions": []any{}})
				break
			}
			writeFixtureResult(writer, id, map[string]any{"sessions": []any{map[string]any{"sessionId": fixtureSessionID, "cwd": params.CWD}}, "nextCursor": "p2"})
		case "session/prompt":
			if os.Getenv("TEAMUP_ACP_HELPER_MODE") == "drop-prompt" {
				os.Exit(0)
			}
			permissionID := id + 1000
			_ = writer.Encode(map[string]any{
				"jsonrpc": "2.0", "id": permissionID, "method": "session/request_permission",
				"params": map[string]any{"sessionId": fixtureSessionID, "toolCall": map[string]any{"toolCallId": "tool-1"}, "options": []any{map[string]any{"optionId": "allow", "name": "Allow", "kind": "allow_always"}}},
			})
			if !reader.Scan() {
				os.Exit(7)
			}
			var permission envelope
			if json.Unmarshal(reader.Bytes(), &permission) != nil || string(permission.ID) != fmt.Sprint(permissionID) || string(permission.Result) != `{"outcome":{"outcome":"cancelled"}}` {
				os.Exit(6)
			}
			writeFixtureResult(writer, id, map[string]string{"stopReason": "end_turn"})
		case "session/close":
			writeFixtureResult(writer, id, map[string]any{})
		default:
			_ = writer.Encode(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": -32601, "message": "not found"}})
		}
	}
	if os.Getenv("TEAMUP_ACP_HELPER_MODE") == "ignore-close" {
		time.Sleep(30 * time.Second)
	}
	os.Exit(0)
}

func writeFixtureResult(writer *json.Encoder, id int64, result any) {
	_ = writer.Encode(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
}
