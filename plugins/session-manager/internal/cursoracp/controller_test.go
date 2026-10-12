package cursoracp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/acp"
)

const cursorFixtureSession = "22222222-2222-4222-8222-222222222222"

func TestControllerLifecycleSettingsAndBlockingRequests(t *testing.T) {
	controller := launchCursorFixture(t, "normal")
	if pid := controller.ProcessID(); pid <= 0 || pid != controller.inner.ProcessID() {
		t.Fatalf("wrapper native process identity=%d, want %d", pid, controller.inner.ProcessID())
	}
	capabilities, err := controller.Initialize(testCursorContext(t))
	if err != nil {
		t.Fatal(err)
	}
	if capabilities.ProtocolVersion != 1 || !capabilities.LoadSession || !capabilities.ImagePrompt ||
		!capabilities.ListSessions || capabilities.CloseSession || controller.Version() != "" {
		t.Fatalf("capabilities = %#v", capabilities)
	}
	if err = controller.Authenticate(testCursorContext(t)); err != nil {
		t.Fatal(err)
	}
	workspace := filepath.Clean(t.TempDir())
	server := MCPServer{Type: "http", Name: "teamup", URL: "http://127.0.0.1:54321/mcp",
		Headers: []HTTPHeader{{Name: "Authorization", Value: "Bearer fixture"}}}
	session, err := controller.NewSession(testCursorContext(t), workspace, []MCPServer{server})
	if err != nil {
		t.Fatal(err)
	}
	if session.ID != cursorFixtureSession || len(session.ConfigOptions) != 1 || session.Modes["currentModeId"] != "agent" || session.Models["currentModelId"] != "cursor-small" {
		t.Fatalf("session = %#v", session)
	}
	loaded, err := controller.LoadSession(testCursorContext(t), workspace, cursorFixtureSession, []MCPServer{server})
	if err != nil || loaded.ID != cursorFixtureSession {
		t.Fatalf("load = %#v, %v", loaded, err)
	}
	listed, err := controller.ListSessions(testCursorContext(t), workspace)
	if err != nil || len(listed) != 1 || listed[0].ID != cursorFixtureSession || listed[0].CWD != workspace {
		t.Fatalf("list = %#v, %v", listed, err)
	}
	if err = controller.SetMode(testCursorContext(t), cursorFixtureSession, "plan"); err != nil {
		t.Fatal(err)
	}
	if err = controller.SetModel(testCursorContext(t), cursorFixtureSession, "cursor-small"); err != nil {
		t.Fatal(err)
	}
	if err = controller.SetConfigOption(testCursorContext(t), cursorFixtureSession, "effort", "low"); err != nil {
		t.Fatal(err)
	}
	task, err := controller.StartPrompt(testCursorContext(t), cursorFixtureSession, "exercise Cursor ACP", PromptOptions{})
	if err != nil {
		t.Fatal(err)
	}
	result, err := task.Wait(testCursorContext(t))
	if err != nil || result.StopReason != "end_turn" {
		t.Fatalf("prompt = %#v, %v; stderr=%s", result, err, controller.Stderr())
	}
	if _, err = controller.Cancel(testCursorContext(t), cursorFixtureSession); err == nil {
		t.Fatal("cancel without an active task should fail with no effect")
	}
	if len(controller.Updates()) != 1 {
		t.Fatalf("updates = %d", len(controller.Updates()))
	}
	select {
	case <-controller.Faulted():
		t.Fatal("healthy wrapper faulted")
	default:
	}
}

func TestControllerAcceptsOptionalAgentInfo(t *testing.T) {
	controller := launchCursorFixture(t, "agent-info")
	if _, err := controller.Initialize(testCursorContext(t)); err != nil {
		t.Fatalf("optional agentInfo rejected: %v", err)
	}
}

func TestControllerRejectsInvalidRequests(t *testing.T) {
	controller := launchCursorFixture(t, "normal")
	if _, err := controller.Initialize(testCursorContext(t)); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"", "edit", " agent"} {
		if err := controller.SetMode(testCursorContext(t), cursorFixtureSession, mode); err == nil {
			t.Fatalf("invalid mode %q was accepted", mode)
		}
	}
	if acp.ValidSessionID("not-a-session") {
		t.Fatal("invalid native identity was accepted")
	}
}

func launchCursorFixture(t *testing.T, mode string) *Controller {
	t.Helper()
	controller, err := Launch(context.Background(), LaunchOptions{
		Executable: os.Args[0], ArgumentPrefix: []string{"-test.run=^TestCursorControllerHelper$", "--"},
		Directory:   filepath.Clean(t.TempDir()),
		Environment: append(os.Environ(), "TEAMUP_CURSOR_CONTROLLER_HELPER=1", "TEAMUP_CURSOR_CONTROLLER_MODE="+mode),
		CloseGrace:  time.Second,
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

func testCursorContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestCursorControllerHelper(t *testing.T) {
	if os.Getenv("TEAMUP_CURSOR_CONTROLLER_HELPER") != "1" {
		return
	}
	last := os.Args[len(os.Args)-1]
	if last == "--version" {
		if marker := os.Getenv("TEAMUP_CURSOR_VERSION_MARKER"); marker != "" {
			_ = os.WriteFile(marker, []byte("version subprocess ran"), 0600)
		}
		_, _ = os.Stdout.WriteString(PinnedVersion + "\n")
		os.Exit(0)
	}
	if last != "acp" {
		os.Exit(9)
	}
	mode := os.Getenv("TEAMUP_CURSOR_CONTROLLER_MODE")
	reader := bufio.NewScanner(os.Stdin)
	writer := json.NewEncoder(os.Stdout)
	workspace := ""
	for reader.Scan() {
		var request struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Method  string          `json:"method"`
			Params  json.RawMessage `json:"params"`
			Result  json.RawMessage `json:"result"`
			Error   json.RawMessage `json:"error"`
		}
		if json.Unmarshal(reader.Bytes(), &request) != nil {
			os.Exit(8)
		}
		if request.Method == "session/cancel" {
			continue
		}
		var id int64
		if json.Unmarshal(request.ID, &id) != nil {
			os.Exit(7)
		}
		switch request.Method {
		case "initialize":
			result := map[string]any{
				"protocolVersion": 1,
				"agentCapabilities": map[string]any{
					"loadSession": true, "mcpCapabilities": map[string]bool{"http": true, "sse": true},
					"promptCapabilities": map[string]bool{"image": true}, "sessionCapabilities": map[string]any{"list": map[string]any{}},
				},
			}
			if mode == "agent-info" {
				result["agentInfo"] = map[string]string{"name": "cursor", "version": PinnedVersion}
			}
			writeCursorResult(writer, id, result)
		case "authenticate":
			if !strings.Contains(string(request.Params), `"methodId":"cursor_login"`) {
				os.Exit(6)
			}
			writeCursorResult(writer, id, map[string]any{})
		case "session/new":
			var params struct {
				CWD string `json:"cwd"`
			}
			_ = json.Unmarshal(request.Params, &params)
			workspace = params.CWD
			writeCursorResult(writer, id, map[string]any{
				"sessionId":     cursorFixtureSession,
				"configOptions": []any{map[string]any{"id": "effort", "currentValue": "low"}},
				"modes":         map[string]any{"currentModeId": "agent"}, "models": map[string]any{"currentModelId": "cursor-small"},
			})
		case "session/load":
			writeCursorResult(writer, id, map[string]any{"modes": map[string]any{"currentModeId": "agent"}})
		case "session/list":
			writeCursorResult(writer, id, map[string]any{"sessions": []any{
				map[string]any{"sessionId": cursorFixtureSession, "cwd": workspace, "title": "fixture"},
			}})
		case "session/set_mode", "session/set_model", "session/set_config_option":
			writeCursorResult(writer, id, map[string]any{})
		case "session/prompt":
			permissionID := id + 1000
			_ = writer.Encode(map[string]any{"jsonrpc": "2.0", "id": permissionID, "method": "session/request_permission",
				"params": map[string]any{"options": []any{map[string]any{"optionId": "allow", "kind": "allow_always"}}}})
			if !reader.Scan() || !strings.Contains(reader.Text(), `"result":{"outcome":{"outcome":"cancelled"}}`) || strings.Contains(reader.Text(), "optionId") {
				os.Exit(5)
			}
			_ = writer.Encode(map[string]any{"jsonrpc": "2.0", "method": "cursor/update_todos", "params": map[string]any{"todos": []any{}}})
			askID := id + 2000
			_ = writer.Encode(map[string]any{"jsonrpc": "2.0", "id": askID, "method": "cursor/ask_question", "params": map[string]any{"question": "choose"}})
			if !reader.Scan() || !strings.Contains(reader.Text(), `"code":-32601`) {
				os.Exit(4)
			}
			_ = writer.Encode(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": cursorFixtureSession, "update": map[string]any{"sessionUpdate": "agent_message_chunk"}}})
			writeCursorResult(writer, id, map[string]string{"stopReason": "end_turn"})
		default:
			_ = writer.Encode(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": -32601, "message": fmt.Sprintf("unsupported %s", request.Method)}})
		}
	}
	os.Exit(0)
}

func TestWorkerLaunchDoesNotStartAVersionProbe(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "version-probe")
	t.Setenv("TEAMUP_CURSOR_VERSION_MARKER", marker)
	controller := launchCursorFixture(t, "normal")
	if _, err := controller.Initialize(testCursorContext(t)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("worker launch started a separate version process: %v", err)
	}
}

func writeCursorResult(writer *json.Encoder, id int64, result any) {
	_ = writer.Encode(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
}
