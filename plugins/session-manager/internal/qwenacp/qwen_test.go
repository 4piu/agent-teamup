package qwenacp

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/copilotacp"
)

const fixtureSession = "00000000-0000-7000-8000-000000000003"

func TestProbeAcceptsPinnedQwenACPShape(t *testing.T) {
	observation, err := Probe(context.Background(), fixtureProbeOptions(t, ""))
	if err != nil {
		t.Fatal(err)
	}
	if observation.Version != PinnedVersion || !observation.Capabilities.AudioPrompt || !observation.Capabilities.ResumeSession {
		t.Fatalf("observation=%+v", observation)
	}
}

func TestProbeRejectsQwenDrift(t *testing.T) {
	for _, scenario := range []string{"wrong-version", "wrong-agent", "missing-audio", "unexpected-close", "no-auth"} {
		t.Run(scenario, func(t *testing.T) {
			if _, err := Probe(context.Background(), fixtureProbeOptions(t, scenario)); err == nil {
				t.Fatal("drifted Qwen fixture was accepted")
			}
		})
	}
}

func TestControllerLifecycleAndScalarSettings(t *testing.T) {
	controller, err := Launch(testContext(t), LaunchOptions{
		Executable: os.Args[0], ArgumentPrefix: []string{"-test.run=^TestQwenACPHelper$", "--"},
		Directory: filepath.Clean(t.TempDir()), Environment: append(os.Environ(), "TEAMUP_QWEN_ACP_HELPER=1"), Model: "qwen-cheap", CloseGrace: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer controller.Close(context.Background())
	if _, err = controller.Initialize(testContext(t)); err != nil {
		t.Fatal(err)
	}
	if err = controller.Authenticate(testContext(t), "openai"); err != nil {
		t.Fatal(err)
	}
	workspace := filepath.Clean(t.TempDir())
	servers := []MCPServer{{Type: "http", Name: "teamup", URL: "http://127.0.0.1:19291/mcp", Headers: []copilotacp.HTTPHeader{{Name: "Authorization", Value: "Bearer fixture"}}}}
	session, err := controller.NewSession(testContext(t), workspace, servers)
	if err != nil || session.ID != fixtureSession {
		t.Fatalf("session=%+v err=%v", session, err)
	}
	for _, update := range []struct{ id, value string }{{"model", "qwen-cheap"}, {"reasoning_effort", "low"}, {"mode", "yolo"}} {
		var updateErr error
		switch update.id {
		case "model":
			updateErr = controller.SetModel(testContext(t), session.ID, update.value)
		case "reasoning_effort":
			updateErr = controller.SetReasoningEffort(testContext(t), session.ID, update.value)
		case "mode":
			updateErr = controller.SetMode(testContext(t), session.ID, update.value)
		}
		if updateErr != nil {
			t.Fatal(updateErr)
		}
	}
	if result, promptErr := controller.Prompt(testContext(t), session.ID, "test"); promptErr != nil || result.StopReason != "end_turn" {
		t.Fatalf("result=%+v err=%v", result, promptErr)
	}
	if loaded, loadErr := controller.LoadSession(testContext(t), workspace, session.ID, servers); loadErr != nil || loaded.ID != session.ID {
		t.Fatalf("loaded=%+v err=%v", loaded, loadErr)
	}
	reference, err := NativeConversationReference(session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if copilotReference, _ := copilotacp.NativeConversationReference(session.ID); reference == copilotReference {
		t.Fatal("Qwen and Copilot conversation reference domains merged")
	}
	resolved, err := controller.ResolveSessionReference(testContext(t), workspace, reference)
	if err != nil || resolved.ID != session.ID || resolved.CWD != workspace {
		t.Fatalf("resolved=%+v err=%v", resolved, err)
	}
}

func fixtureProbeOptions(t *testing.T, scenario string) ProbeOptions {
	t.Helper()
	return ProbeOptions{Executable: os.Args[0], ArgumentPrefix: []string{"-test.run=^TestQwenACPHelper$", "--"}, Directory: filepath.Clean(t.TempDir()), Environment: append(os.Environ(), "TEAMUP_QWEN_ACP_HELPER=1", "TEAMUP_QWEN_ACP_SCENARIO="+scenario), Timeout: 3 * time.Second}
}

func testContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestQwenACPHelper(t *testing.T) {
	if os.Getenv("TEAMUP_QWEN_ACP_HELPER") != "1" {
		return
	}
	if os.Args[len(os.Args)-1] == "--version" {
		version := PinnedVersion
		if os.Getenv("TEAMUP_QWEN_ACP_SCENARIO") == "wrong-version" {
			version = "0.24.3"
		}
		_, _ = os.Stdout.WriteString(version + "\n")
		os.Exit(0)
	}
	reader := bufio.NewScanner(os.Stdin)
	for reader.Scan() {
		var request struct {
			ID     int64           `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(reader.Bytes(), &request) != nil {
			os.Exit(8)
		}
		result := qwenFixtureResponse(request.Method, request.Params)
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"jsonrpc": "2.0", "id": request.ID, "result": result})
	}
	os.Exit(0)
}

func qwenFixtureResponse(method string, params json.RawMessage) any {
	scenario := os.Getenv("TEAMUP_QWEN_ACP_SCENARIO")
	switch method {
	case "initialize":
		agent := "qwen-code"
		if scenario == "wrong-agent" {
			agent = "qwen"
		}
		auth := []any{map[string]string{"id": "openai"}}
		if scenario == "no-auth" {
			auth = nil
		}
		sessions := map[string]any{"list": map[string]any{}, "resume": map[string]any{}}
		if scenario == "unexpected-close" {
			sessions["close"] = map[string]any{}
		}
		return map[string]any{"protocolVersion": 1, "agentInfo": map[string]string{"name": agent, "version": PinnedVersion}, "authMethods": auth, "agentCapabilities": map[string]any{
			"loadSession": true, "promptCapabilities": map[string]bool{"image": true, "audio": scenario != "missing-audio", "embeddedContext": true},
			"mcpCapabilities": map[string]bool{"http": true, "sse": true}, "sessionCapabilities": sessions,
		}}
	case "session/new":
		return map[string]any{"sessionId": fixtureSession, "configOptions": []any{}}
	case "authenticate":
		var request struct {
			MethodID string `json:"methodId"`
		}
		if json.Unmarshal(params, &request) != nil || request.MethodID != "openai" {
			os.Exit(7)
		}
		return map[string]any{}
	case "session/load":
		return map[string]any{"configOptions": []any{}}
	case "session/list":
		var request struct {
			CWD string `json:"cwd"`
		}
		if json.Unmarshal(params, &request) != nil || request.CWD == "" {
			os.Exit(7)
		}
		return map[string]any{"sessions": []any{map[string]any{"sessionId": fixtureSession, "cwd": request.CWD}}}
	case "session/set_config_option":
		var value struct {
			Value string `json:"value"`
		}
		if json.Unmarshal(params, &value) != nil || value.Value == "" {
			os.Exit(7)
		}
		return map[string]any{"configOptions": []any{}}
	case "session/prompt":
		return map[string]string{"stopReason": "end_turn"}
	default:
		os.Exit(6)
	}
	return nil
}
