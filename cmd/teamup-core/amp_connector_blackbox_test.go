//go:build linux

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/project"
)

func TestAmpBootstrapAndPresenceBlackBox(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Amp connector process fixture in short mode")
	}
	harness := newRuntimeHarness(t)
	projectPath := harness.newProject(t, "amp-connector")
	harness.deferDown(t, projectPath)
	pluginPath := filepath.Join(projectPath, ".amp", "plugins", "teamup.ts")
	sibling := filepath.Join(projectPath, ".amp", "plugins", "keep.ts")
	if err := os.MkdirAll(filepath.Dir(sibling), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sibling, []byte("// keep\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	dryRun := harness.mustRun(t, projectPath, "connector", "amp", "install", "--dry-run")
	if !strings.Contains(dryRun, "Dry run only") {
		t.Fatalf("dry run=%q", dryRun)
	}
	if _, err := os.Stat(pluginPath); !os.IsNotExist(err) {
		t.Fatalf("dry run created plugin: %v", err)
	}
	installed := harness.mustRun(t, projectPath, "connector", "amp", "install")
	if !strings.Contains(installed, "Amp connector installed") || !strings.Contains(installed, "auto-discovers") {
		t.Fatalf("install=%q", installed)
	}
	plugin, err := os.ReadFile(pluginPath)
	if err != nil || !bytes.Contains(plugin, []byte(`const teamupExecutable = "teamup"`)) || !bytes.Contains(plugin, []byte(`const expectedTeamupRoomID = "prj_`)) || !bytes.Contains(plugin, []byte("appendUserMessage")) {
		t.Fatalf("plugin=%s err=%v", plugin, err)
	}
	if repeated := harness.mustRun(t, projectPath, "connector", "amp", "install"); !strings.Contains(repeated, "0 project file changes") {
		t.Fatalf("repeat install=%q", repeated)
	}

	harness.mustRun(t, projectPath, "server", "up", "-d")
	const threadID = "T-f9941a55-3765-421e-972f-05dc1138c3a3"
	selected, err := project.Discover(context.Background(), projectPath)
	if err != nil {
		t.Fatal(err)
	}
	command := harness.command(projectPath, nil, "connector", "amp", "hold", "--thread-id", threadID, "--expected-room-id", selected.Binding.ProjectID)
	stdin, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = command.Start(); err != nil {
		t.Fatal(err)
	}
	hello, _ := json.Marshal(map[string]any{"kind": "hello", "native_subject": threadID, "child_generation": 1})
	if _, err := stdin.Write(append(hello, '\n')); err != nil {
		t.Fatal(err)
	}
	stopped := false
	t.Cleanup(func() {
		if !stopped {
			_ = stdin.Close()
			_ = command.Process.Kill()
			_ = command.Wait()
		}
	})
	ready := make(chan map[string]any)
	readDone := make(chan struct{})
	defer close(readDone)
	go func() {
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			var frame map[string]any
			_ = json.Unmarshal(scanner.Bytes(), &frame)
			select {
			case ready <- frame:
			case <-readDone:
				return
			}
		}
	}()
	select {
	case frame := <-ready:
		// Ready before any member: the thread has not joined yet.
		if frame["kind"] != "ready" || frame["native_subject"] != threadID || frame["member_id"] != nil {
			t.Fatalf("ready=%+v", frame)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Amp connector did not become ready")
	}
	var memberships []json.RawMessage
	awaitResponse := func(id int) map[string]any {
		t.Helper()
		deadline := time.NewTimer(5 * time.Second)
		defer deadline.Stop()
		for {
			select {
			case frame := <-ready:
				if frame["kind"] == "membership" {
					payload, err := json.Marshal(frame)
					if err != nil {
						t.Fatal(err)
					}
					if err := checkBlackBoxMembership(payload, false); err != nil {
						t.Fatal(err)
					}
					memberships = append(memberships, payload)
					continue
				}
				if frame["kind"] != "tool_response" || frame["id"] != float64(id) {
					t.Fatalf("response=%+v, want id %d", frame, id)
				}
				return frame
			case <-deadline.C:
				t.Fatalf("no response for id %d", id)
				return nil
			}
		}
	}
	// Amp and Pi use the same persistent tool execution stream. A retired
	// method returns an error without killing the stream; an unjoined thread is
	// told to join, and only an explicit join attaches it.
	steps := []struct{ method, input string }{
		{"reply", `{}`}, {"status", `{}`}, {"join", `{"idempotency_key":"amp-join-1"}`}, {"status", `{}`},
	}
	for index, step := range steps {
		method := step.method
		if err := json.NewEncoder(stdin).Encode(map[string]any{"kind": "tool_request", "id": index + 1, "method": method, "input": json.RawMessage(step.input)}); err != nil {
			t.Fatal(err)
		}
		frame := awaitResponse(index + 1)
		message, _ := frame["error"].(string)
		if method == "reply" {
			if !strings.Contains(message, "unsupported") || !strings.Contains(message, "reinstall") {
				t.Fatalf("retired method=%+v", frame)
			}
		} else if index == 1 {
			if !strings.Contains(message, "has not joined") {
				t.Fatalf("unjoined status=%+v", frame)
			}
		} else if frame["error"] != nil || frame["result"] == nil {
			t.Fatalf("stream did not survive retired method: %+v", frame)
		} else if method == "join" {
			text, ok := frame["result"].(string)
			if !ok {
				t.Fatalf("join is not rendered text: %+v", frame)
			}
			result, _ := parseBlackboxToolText(t, text)
			if result["outcome"] != "joined_ready" || result["access"] != "push" || result["room_instructions"] == nil {
				t.Fatalf("join=%+v", result)
			}
		}
	}
	if len(memberships) == 0 {
		t.Fatal("explicit join emitted no membership event")
	}
	// Use the current snapshot to retain explicit recipients and channel.
	var snapshot struct {
		Members []struct {
			ID          string `json:"id"`
			DisplayName string `json:"display_name"`
		} `json:"members"`
		Channels []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"channels"`
	}
	if err := json.Unmarshal([]byte(harness.mustRun(t, projectPath, "chat", "snapshot", "--json")), &snapshot); err != nil {
		t.Fatal(err)
	}
	ownerID, channelID := "", ""
	for _, member := range snapshot.Members {
		if member.DisplayName == "Owner" {
			ownerID = member.ID
		}
	}
	for _, channel := range snapshot.Channels {
		if channel.Name == "global" {
			channelID = channel.ID
		}
	}
	if ownerID == "" || channelID == "" {
		t.Fatalf("missing room routing: %+v", snapshot)
	}
	parentID := ""
	for index := 0; index < 2; index++ {
		input := map[string]any{"idempotency_key": fmt.Sprintf("amp-send-%d", index), "channel_id": channelID, "recipient_member_ids": []string{ownerID}, "text": "Amp stream send"}
		if parentID != "" {
			input["reply_to_message_id"] = parentID
		}
		if err := json.NewEncoder(stdin).Encode(map[string]any{"kind": "tool_request", "id": index + 5, "method": "send", "input": input}); err != nil {
			t.Fatal(err)
		}
		frame := awaitResponse(index + 5)
		if frame["kind"] != "tool_response" || frame["error"] != nil {
			t.Fatalf("send response=%+v", frame)
		}
		resultText, _ := frame["result"].(string)
		result, _ := parseBlackboxToolText(t, resultText)
		message, _ := result["message"].(map[string]any)
		if message["id"] == nil {
			t.Fatalf("send response=%+v", frame)
		}
		if parentID != "" && message["reply_to_message_id"] != parentID {
			t.Fatalf("reply target lost in stream: %+v", frame)
		}
		parentID, _ = message["id"].(string)
	}
	_ = stdin.Close()
	_ = command.Process.Signal(os.Interrupt)
	_ = command.Wait()
	stopped = true

	harness.mustRun(t, projectPath, "server", "down", "--force")
	uninstalled := harness.mustRun(t, projectPath, "connector", "amp", "uninstall")
	if !strings.Contains(uninstalled, "Amp connector uninstalled") {
		t.Fatalf("uninstall=%q", uninstalled)
	}
	if _, err = os.Stat(pluginPath); !os.IsNotExist(err) {
		t.Fatalf("plugin remains: %v", err)
	}
	if kept, readErr := os.ReadFile(sibling); readErr != nil || string(kept) != "// keep\n" {
		t.Fatalf("sibling=%q err=%v", kept, readErr)
	}
}
