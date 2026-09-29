package cursoracp

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestProbeAcceptsPinnedCursorShape(t *testing.T) {
	observation, err := Probe(context.Background(), ProbeOptions{
		Executable:     os.Args[0],
		ArgumentPrefix: []string{"-test.run=^TestCursorProbeHelper$", "--"},
		Directory:      filepath.Clean(t.TempDir()),
		Environment:    append(os.Environ(), "TEAMUP_CURSOR_PROBE_HELPER=1"),
		Timeout:        3 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	if observation.Version != PinnedVersion || !observation.Capabilities.ImagePrompt ||
		!observation.Capabilities.ListSessions || observation.Capabilities.CloseSession {
		t.Fatalf("observation = %#v", observation)
	}
}

func TestProbeAcceptsOptionalCapabilityAndAgentInfoChanges(t *testing.T) {
	for _, test := range []struct {
		name string
		mode string
	}{
		{name: "optional image", mode: "missing-image"},
		{name: "agent info", mode: "agent-info"},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := Probe(context.Background(), ProbeOptions{
				Executable: os.Args[0], ArgumentPrefix: []string{"-test.run=^TestCursorProbeHelper$", "--"}, Directory: filepath.Clean(t.TempDir()),
				Environment: append(os.Environ(), "TEAMUP_CURSOR_PROBE_HELPER=1", "TEAMUP_CURSOR_PROBE_MODE="+test.mode),
				Timeout:     3 * time.Second,
			})
			if err != nil {
				t.Fatalf("optional Cursor field rejected: %v", err)
			}
		})
	}
}

func TestProbeRejectsMissingManagedCapability(t *testing.T) {
	_, err := Probe(context.Background(), ProbeOptions{
		Executable: os.Args[0], ArgumentPrefix: []string{"-test.run=^TestCursorProbeHelper$", "--"}, Directory: filepath.Clean(t.TempDir()),
		Environment: append(os.Environ(), "TEAMUP_CURSOR_PROBE_HELPER=1", "TEAMUP_CURSOR_PROBE_MODE=missing-http"),
		Timeout:     3 * time.Second,
	})
	if err == nil {
		t.Fatal("missing HTTP MCP capability was accepted")
	}
}

func TestCursorProbeHelper(t *testing.T) {
	if os.Getenv("TEAMUP_CURSOR_PROBE_HELPER") != "1" {
		return
	}
	mode := os.Getenv("TEAMUP_CURSOR_PROBE_MODE")
	last := os.Args[len(os.Args)-1]
	if last == "--version" {
		if mode == "wrong-version" {
			_, _ = os.Stdout.WriteString("2026.09.17-wrong\n")
		} else {
			_, _ = os.Stdout.WriteString(PinnedVersion + "\n")
		}
		os.Exit(0)
	}
	if last != "acp" {
		os.Exit(9)
	}
	reader := bufio.NewScanner(os.Stdin)
	if !reader.Scan() {
		os.Exit(8)
	}
	var request struct {
		ID int64 `json:"id"`
	}
	if json.Unmarshal(reader.Bytes(), &request) != nil || request.ID != 1 {
		os.Exit(7)
	}
	capabilities := map[string]any{
		"loadSession":         true,
		"mcpCapabilities":     map[string]bool{"http": mode != "missing-http", "sse": true},
		"promptCapabilities":  map[string]bool{"audio": false, "embeddedContext": false, "image": mode != "missing-image"},
		"sessionCapabilities": map[string]any{"list": map[string]any{}},
	}
	result := map[string]any{"protocolVersion": 1, "agentCapabilities": capabilities,
		"authMethods": []any{map[string]string{"id": "cursor_login", "name": "Cursor Login"}}}
	if mode == "agent-info" {
		result["agentInfo"] = map[string]string{"name": "cursor", "version": PinnedVersion}
	}
	_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"jsonrpc": "2.0", "id": request.ID, "result": result})
	for reader.Scan() {
	}
	os.Exit(0)
}
