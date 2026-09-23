package grokacp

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

const fixtureSession = "00000000-0000-7000-8000-000000000001"

func TestProbeAcceptsPinnedGrokACPShape(t *testing.T) {
	observation, err := Probe(context.Background(), ProbeOptions{
		Executable: os.Args[0], ArgumentPrefix: []string{"-test.run=^TestGrokACPHelper$", "--"}, Directory: filepath.Clean(t.TempDir()), Timeout: 3 * time.Second,
		Environment: append(os.Environ(), "TEAMUP_GROK_ACP_HELPER=1"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if observation.Capabilities.MetadataVersion != PinnedVersion || !observation.Capabilities.ResumeSession {
		t.Fatalf("observation=%+v", observation)
	}
}

func TestProbeRejectsVersionAndCapabilityDrift(t *testing.T) {
	for _, scenario := range []string{"wrong-version", "missing-resume", "wrong-auth", "image"} {
		t.Run(scenario, func(t *testing.T) {
			_, err := Probe(context.Background(), ProbeOptions{
				Executable: os.Args[0], ArgumentPrefix: []string{"-test.run=^TestGrokACPHelper$", "--"}, Directory: filepath.Clean(t.TempDir()), Timeout: 3 * time.Second,
				Environment: append(os.Environ(), "TEAMUP_GROK_ACP_HELPER=1", "TEAMUP_GROK_ACP_SCENARIO="+scenario),
			})
			if err == nil {
				t.Fatal("drifted Grok fixture was accepted")
			}
		})
	}
}

func TestControllerUsesTypedSettingsAndExactLifecycle(t *testing.T) {
	controller, err := Launch(testContext(t), LaunchOptions{
		Executable: os.Args[0], ArgumentPrefix: []string{"-test.run=^TestGrokACPHelper$", "--"}, Directory: filepath.Clean(t.TempDir()), Model: "grok-fixture", ReasoningEffort: "low",
		Environment: append(os.Environ(), "TEAMUP_GROK_ACP_HELPER=1", "TEAMUP_GROK_ACP_LIFECYCLE=1"), CloseGrace: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer controller.Close(context.Background())
	if _, err = controller.Initialize(testContext(t)); err != nil {
		t.Fatal(err)
	}
	if err = controller.Authenticate(testContext(t)); err != nil {
		t.Fatal(err)
	}
	workspace := filepath.Clean(t.TempDir())
	servers := []MCPServer{{Type: "http", Name: "teamup", URL: "http://127.0.0.1:19291/mcp", Headers: []copilotacp.HTTPHeader{{Name: "Authorization", Value: "Bearer fixture"}}}}
	session, err := controller.NewSession(testContext(t), workspace, servers)
	if err != nil || session.ID != fixtureSession {
		t.Fatalf("session=%+v err=%v", session, err)
	}
	if err = controller.SetModel(testContext(t), session.ID, "grok-4.6"); err != nil {
		t.Fatal(err)
	}
	if err = controller.SetReasoningEffort(testContext(t), session.ID, "low"); err != nil {
		t.Fatal(err)
	}
	result, err := controller.Prompt(testContext(t), session.ID, "test")
	if err != nil || result.StopReason != "end_turn" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	loaded, err := controller.LoadSession(testContext(t), workspace, session.ID, servers)
	if err != nil || loaded.ID != session.ID {
		t.Fatalf("loaded=%+v err=%v", loaded, err)
	}
	reference, err := NativeConversationReference(session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if copilotReference, _ := copilotacp.NativeConversationReference(session.ID); reference == copilotReference {
		t.Fatal("Grok and Copilot conversation reference domains merged")
	}
	resolved, err := controller.ResolveSessionReference(testContext(t), workspace, reference)
	if err != nil || resolved.ID != session.ID || resolved.CWD != workspace {
		t.Fatalf("resolved=%+v err=%v", resolved, err)
	}
	if err = controller.CloseSession(testContext(t), session.ID); err != nil {
		t.Fatal(err)
	}
}

func testContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestGrokACPHelper(t *testing.T) {
	if os.Getenv("TEAMUP_GROK_ACP_HELPER") != "1" {
		return
	}
	args := os.Args
	if args[len(args)-1] == "--version" {
		version := PinnedVersion
		if os.Getenv("TEAMUP_GROK_ACP_SCENARIO") == "wrong-version" {
			version = "1.0.40"
		}
		_, _ = os.Stdout.WriteString("grok " + version + " (" + PinnedBuild + ")\n")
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
		result := helperResponse(request.Method, request.Params)
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"jsonrpc": "2.0", "id": request.ID, "result": result})
	}
	os.Exit(0)
}

func helperResponse(method string, params json.RawMessage) any {
	scenario := os.Getenv("TEAMUP_GROK_ACP_SCENARIO")
	switch method {
	case "initialize":
		resume := any(map[string]any{})
		if scenario == "missing-resume" {
			resume = nil
		}
		auth := "grok.com"
		if scenario == "wrong-auth" {
			auth = "other"
		}
		return map[string]any{
			"protocolVersion": 1,
			"agentCapabilities": map[string]any{
				"loadSession": true, "promptCapabilities": map[string]bool{"image": scenario == "image", "audio": false, "embeddedContext": true},
				"mcpCapabilities":     map[string]bool{"http": true, "sse": true},
				"sessionCapabilities": map[string]any{"list": map[string]any{}, "resume": resume, "close": map[string]any{}},
			},
			"authMethods": []any{map[string]string{"id": auth}},
			"_meta":       map[string]any{"grokShell": true, "agentVersion": PinnedVersion, "x.ai/mcp/sdk": true, "x.ai/pluginDirs": true},
		}
	case "session/new":
		return map[string]any{"sessionId": fixtureSession, "configOptions": []any{}}
	case "authenticate":
		var request struct {
			MethodID string `json:"methodId"`
		}
		if json.Unmarshal(params, &request) != nil || request.MethodID != "grok.com" {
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
			Value map[string]string `json:"value"`
		}
		if json.Unmarshal(params, &value) != nil || value.Value["value"] == "" {
			os.Exit(7)
		}
		return map[string]any{"configOptions": []any{}}
	case "session/prompt":
		return map[string]string{"stopReason": "end_turn"}
	case "session/close":
		return map[string]any{}
	default:
		os.Exit(6)
	}
	return nil
}
