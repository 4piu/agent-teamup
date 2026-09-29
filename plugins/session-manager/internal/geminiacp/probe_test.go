package geminiacp

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestProbeAcceptsPinnedGeminiShape(t *testing.T) {
	observation, err := Probe(context.Background(), ProbeOptions{
		Executable: os.Args[0], ArgumentPrefix: []string{"-test.run=^TestGeminiProbeHelper$", "--"},
		Directory: filepath.Clean(t.TempDir()), Environment: append(os.Environ(), "TEAMUP_GEMINI_PROBE_HELPER=1"), Timeout: 3 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	if observation.Version != PinnedVersion || observation.Capabilities.AgentName != "gemini-cli" ||
		!observation.Capabilities.AudioPrompt || !observation.Capabilities.EmbeddedContext || len(observation.Capabilities.AuthMethods) != 4 {
		t.Fatalf("observation = %#v", observation)
	}
}

func TestProbeRejectsWrongGeminiIdentity(t *testing.T) {
	for _, mode := range []string{"wrong-agent"} {
		t.Run(mode, func(t *testing.T) {
			_, err := Probe(context.Background(), ProbeOptions{
				Executable: os.Args[0], ArgumentPrefix: []string{"-test.run=^TestGeminiProbeHelper$", "--"}, Directory: filepath.Clean(t.TempDir()),
				Environment: append(os.Environ(), "TEAMUP_GEMINI_PROBE_HELPER=1", "TEAMUP_GEMINI_PROBE_MODE="+mode), Timeout: 3 * time.Second,
			})
			if err == nil {
				t.Fatal("drifted Gemini fixture was accepted")
			}
		})
	}
}

func TestProbeAllowsUnrelatedGeminiCapabilityChanges(t *testing.T) {
	for _, mode := range []string{"missing-audio", "wrong-auth"} {
		t.Run(mode, func(t *testing.T) {
			if _, err := Probe(context.Background(), ProbeOptions{
				Executable: os.Args[0], ArgumentPrefix: []string{"-test.run=^TestGeminiProbeHelper$", "--"}, Directory: filepath.Clean(t.TempDir()),
				Environment: append(os.Environ(), "TEAMUP_GEMINI_PROBE_HELPER=1", "TEAMUP_GEMINI_PROBE_MODE="+mode), Timeout: 3 * time.Second,
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestProbeAllowsNewGeminiVersion(t *testing.T) {
	observation, err := Probe(context.Background(), ProbeOptions{
		Executable: os.Args[0], ArgumentPrefix: []string{"-test.run=^TestGeminiProbeHelper$", "--"}, Directory: filepath.Clean(t.TempDir()),
		Environment: append(os.Environ(), "TEAMUP_GEMINI_PROBE_HELPER=1", "TEAMUP_GEMINI_PROBE_MODE=wrong-version"), Timeout: 3 * time.Second,
	})
	if err != nil || observation.Version == PinnedVersion {
		t.Fatalf("observation=%+v err=%v", observation, err)
	}
}

func TestGeminiProbeHelper(t *testing.T) {
	if os.Getenv("TEAMUP_GEMINI_PROBE_HELPER") != "1" {
		return
	}
	mode := os.Getenv("TEAMUP_GEMINI_PROBE_MODE")
	last := os.Args[len(os.Args)-1]
	if last == "--version" {
		if mode == "wrong-version" {
			_, _ = os.Stdout.WriteString("0.59.0\n")
		} else {
			_, _ = os.Stdout.WriteString(PinnedVersion + "\n")
		}
		os.Exit(0)
	}
	if last != "--acp" {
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
	authMethods := []any{
		map[string]string{"id": "oauth-personal"}, map[string]string{"id": "gemini-api-key"},
		map[string]string{"id": "vertex-ai"}, map[string]string{"id": "gateway"},
	}
	if mode == "wrong-auth" {
		authMethods[3] = map[string]string{"id": "new-auth"}
	}
	agentName := "gemini-cli"
	if mode == "wrong-agent" {
		agentName = "gemini"
	}
	result := map[string]any{
		"protocolVersion": 1, "agentInfo": map[string]string{"name": agentName, "version": PinnedVersion}, "authMethods": authMethods,
		"agentCapabilities": map[string]any{
			"loadSession": true, "mcpCapabilities": map[string]bool{"http": true, "sse": true},
			"promptCapabilities": map[string]bool{"image": true, "audio": mode != "missing-audio", "embeddedContext": true},
		},
	}
	_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"jsonrpc": "2.0", "id": request.ID, "result": result})
	for reader.Scan() {
	}
	os.Exit(0)
}
