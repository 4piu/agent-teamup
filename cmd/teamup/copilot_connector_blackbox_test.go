//go:build linux

package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCopilotConnectorBootstrapBlackBox(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping connector process fixture in short mode")
	}
	harness := newRuntimeHarness(t)
	projectPath := harness.newProject(t, "copilot-connector")
	extensionPath := filepath.Join(projectPath, ".github", "extensions", "teamup", "extension.mjs")
	siblingPath := filepath.Join(projectPath, ".github", "extensions", "other", "extension.mjs")
	if err := os.MkdirAll(filepath.Dir(siblingPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(siblingPath, []byte("// keep\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	dryRun := harness.mustRun(t, projectPath, "connector", "copilot", "install", "--dry-run")
	if !strings.Contains(dryRun, "Dry run only") || !strings.Contains(dryRun, "teamup.copilot/1") {
		t.Fatalf("dry-run output = %s", dryRun)
	}
	if _, err := os.Stat(extensionPath); !os.IsNotExist(err) {
		t.Fatalf("dry run created extension: %v", err)
	}

	installedOutput := harness.mustRun(t, projectPath, "connector", "copilot", "install")
	if !strings.Contains(installedOutput, "Copilot connector installed") ||
		!strings.Contains(installedOutput, "--experimental") ||
		!strings.Contains(installedOutput, "project extensions must be enabled and trusted") {
		t.Fatalf("install output = %s", installedOutput)
	}
	installed, err := os.ReadFile(extensionPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(installed, []byte(harness.bin)) ||
		!bytes.Contains(installed, []byte(`["connector", "copilot", "bridge"]`)) ||
		!bytes.Contains(installed, []byte(`@github/copilot-sdk/extension`)) {
		t.Fatalf("installed extension is incomplete:\n%s", installed)
	}
	second := harness.mustRun(t, projectPath, "connector", "copilot", "install")
	if !strings.Contains(second, "0 project file changes") {
		t.Fatalf("second install output = %s", second)
	}

	uninstalled := harness.mustRun(t, projectPath, "connector", "copilot", "uninstall")
	if !strings.Contains(uninstalled, "Copilot connector uninstalled") {
		t.Fatalf("uninstall output = %s", uninstalled)
	}
	if _, err := os.Stat(extensionPath); !os.IsNotExist(err) {
		t.Fatalf("uninstall left extension: %v", err)
	}
	if sibling, err := os.ReadFile(siblingPath); err != nil || string(sibling) != "// keep\n" {
		t.Fatalf("uninstall changed sibling: %q, %v", sibling, err)
	}
	if info, err := os.Stat(filepath.Dir(extensionPath)); err != nil || !info.IsDir() {
		t.Fatalf("uninstall removed parent directory: %v", err)
	}
}

func TestCopilotConnectorBootstrapCollisionBlackBox(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping connector process fixture in short mode")
	}
	harness := newRuntimeHarness(t)
	projectPath := harness.newProject(t, "copilot-collision")
	extensionPath := filepath.Join(projectPath, ".github", "extensions", "teamup", "extension.mjs")
	if err := os.MkdirAll(filepath.Dir(extensionPath), 0o755); err != nil {
		t.Fatal(err)
	}
	foreign := []byte("// foreign extension\n")
	if err := os.WriteFile(extensionPath, foreign, 0o644); err != nil {
		t.Fatal(err)
	}
	output, err := harness.run(projectPath, nil, "connector", "copilot", "install")
	if err == nil || !strings.Contains(output, "refusing to replace a non-Teamup Copilot extension") {
		t.Fatalf("collision install: err=%v output=%q", err, output)
	}
	if after, readErr := os.ReadFile(extensionPath); readErr != nil || !bytes.Equal(after, foreign) {
		t.Fatalf("collision changed: %q, %v", after, readErr)
	}
	output, err = harness.run(projectPath, nil, "connector", "copilot", "uninstall")
	if err == nil || !strings.Contains(output, "refusing to remove a non-Teamup Copilot extension") {
		t.Fatalf("collision uninstall: err=%v output=%q", err, output)
	}
}

func TestCopilotBridgeTwoSubjectsAndResumeBlackBox(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping connector process fixture in short mode")
	}
	harness := newRuntimeHarness(t)
	projectPath := harness.newProject(t, "copilot-identities")
	harness.deferDown(t, projectPath)
	harness.mustRun(t, projectPath, "connector", "copilot", "install")
	harness.mustRun(t, projectPath, "server", "up", "-d")

	firstSubject := "11111111-1111-4111-8111-111111111111"
	secondSubject := "22222222-2222-4222-8222-222222222222"
	first := startCopilotBridgePeer(t, harness.bin, projectPath, firstSubject)
	firstMember := first.onboard(t)
	assertCopilotBridgeRejected(t, harness.bin, projectPath, firstSubject, "member_already_online")
	second := startCopilotBridgePeer(t, harness.bin, projectPath, secondSubject)
	secondMember := second.onboard(t)
	if firstMember == secondMember {
		t.Fatalf("two Copilot subjects merged into member %s", firstMember)
	}
	first.close(t)
	second.close(t)

	resumed := startCopilotBridgePeer(t, harness.bin, projectPath, firstSubject)
	defer resumed.close(t)
	if resumedMember := resumed.onboard(t); resumedMember != firstMember {
		t.Fatalf("resume member = %s, want %s", resumedMember, firstMember)
	}

	for _, method := range []string{"chat.instructions", "chat.snapshot", "chat.history", "chat.inbox"} {
		response := resumed.request(t, method, map[string]any{})
		if response.Error != nil {
			t.Fatalf("%s failed after onboarding: %+v", method, response.Error)
		}
		if bytes.Contains(response.Payload, []byte(firstSubject)) {
			t.Fatalf("%s leaked native subject: %s", method, response.Payload)
		}
	}

	var members struct {
		Members []struct {
			ID          string `json:"id"`
			DisplayName string `json:"display_name"`
		} `json:"members"`
	}
	if err := json.Unmarshal([]byte(harness.mustRun(t, projectPath, "chat", "members", "--json")), &members); err != nil {
		t.Fatal(err)
	}
	ownerID := ""
	for _, member := range members.Members {
		if strings.Contains(member.DisplayName, firstSubject[:8]) || strings.Contains(member.DisplayName, secondSubject[:8]) {
			t.Fatalf("member display name leaked native subject prefix: %+v", member)
		}
		if member.DisplayName == "Owner" {
			ownerID = member.ID
		}
	}
	var channels struct {
		Channels []struct{ ID, Name string } `json:"channels"`
	}
	if err := json.Unmarshal([]byte(harness.mustRun(t, projectPath, "chat", "channels", "--json")), &channels); err != nil {
		t.Fatal(err)
	}
	channelID := ""
	for _, channel := range channels.Channels {
		if channel.Name == "global" {
			channelID = channel.ID
		}
	}
	if ownerID == "" || channelID == "" {
		t.Fatalf("missing owner/channel: members=%+v channels=%+v", members, channels)
	}

	sent := resumed.request(t, "chat.send", map[string]any{
		"idempotency_key": "copilot-process-send", "channel_id": channelID,
		"recipient_member_ids": []string{ownerID}, "text": "from Copilot",
	})
	if sent.Error != nil {
		t.Fatalf("send failed: %+v", sent.Error)
	}
	var sentResult struct {
		Message struct {
			ID string `json:"id"`
		} `json:"message"`
	}
	if err := json.Unmarshal(sent.Payload, &sentResult); err != nil || sentResult.Message.ID == "" {
		t.Fatalf("send payload=%s err=%v", sent.Payload, err)
	}
	replied := resumed.request(t, "chat.reply", map[string]any{
		"idempotency_key": "copilot-process-reply", "channel_id": channelID,
		"recipient_member_ids": []string{ownerID}, "text": "Copilot reply", "reply_to_message_id": sentResult.Message.ID,
	})
	if replied.Error != nil {
		t.Fatalf("reply failed: %+v", replied.Error)
	}

	status := externalStatus(t, harness, projectPath)
	api := newExternalAPIClient(status.SocketPath)
	operator, _ := externalOperator(t, api, true)
	resumed.close(t)
	messageBody := fmt.Sprintf(`{"channel_id":%q,"recipient_member_ids":[%q],"importance":"normal","offline_agent_behavior":"inbox_only","content":{"format":"text/plain","text":"for Copilot inbox"}}`, channelID, firstMember)
	code, body := api.request(t, http.MethodPost, "/v1/messages", messageBody, operator, map[string]string{"Idempotency-Key": "copilot-process-inbox"})
	if code != http.StatusCreated {
		t.Fatalf("operator message status=%d body=%s", code, body)
	}
	var operatorMessage struct {
		Message struct {
			AcceptedSequence int64 `json:"accepted_sequence"`
		} `json:"message"`
	}
	if err := json.Unmarshal(body, &operatorMessage); err != nil || operatorMessage.Message.AcceptedSequence == 0 {
		t.Fatalf("operator message=%s err=%v", body, err)
	}
	resumed = startCopilotBridgePeer(t, harness.bin, projectPath, firstSubject)
	defer resumed.close(t)
	if resumedMember := resumed.onboard(t); resumedMember != firstMember {
		t.Fatalf("second resume member=%s want=%s", resumedMember, firstMember)
	}
	inbox := resumed.request(t, "chat.inbox", map[string]any{"after_sequence": 0, "limit": 100})
	if inbox.Error != nil || !bytes.Contains(inbox.Payload, []byte("for Copilot inbox")) {
		t.Fatalf("inbox=%s error=%+v", inbox.Payload, inbox.Error)
	}
	ack := resumed.request(t, "chat.acknowledge", map[string]any{"through_sequence": operatorMessage.Message.AcceptedSequence})
	if ack.Error != nil {
		t.Fatalf("acknowledge failed: %+v", ack.Error)
	}

	code, currentBody := api.request(t, http.MethodGet, "/v1/channels/"+channelID+"/instructions", "", operator, nil)
	var current struct {
		Revision int64 `json:"revision"`
	}
	if code == http.StatusOK {
		_ = json.Unmarshal(currentBody, &current)
	} else if code != http.StatusNotFound {
		t.Fatalf("instruction read status=%d body=%s", code, currentBody)
	}
	update := fmt.Sprintf(`{"expected_revision":%d,"text":"Copilot revised guidance."}`, current.Revision)
	code, body = api.request(t, http.MethodPut, "/v1/channels/"+channelID+"/instructions", update, operator, nil)
	if code != http.StatusOK {
		t.Fatalf("instruction update status=%d body=%s", code, body)
	}
	code, _ = api.request(t, http.MethodDelete, "/v1/session", "", operator, nil)
	if code != http.StatusNoContent {
		t.Fatalf("operator close status=%d", code)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		changed := resumed.request(t, "chat.instruction_updates", map[string]any{})
		if changed.Error == nil && bytes.Contains(changed.Payload, []byte(`"changed":true`)) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("instruction update not observed: payload=%s error=%+v", changed.Payload, changed.Error)
		}
		time.Sleep(25 * time.Millisecond)
	}
	currentInstructions := resumed.request(t, "chat.instructions", map[string]any{})
	if currentInstructions.Error != nil || !bytes.Contains(currentInstructions.Payload, []byte("Copilot revised guidance.")) {
		t.Fatalf("current instructions=%s error=%+v", currentInstructions.Payload, currentInstructions.Error)
	}
}

func TestCopilotBridgeExitsWhenOutputReaderClosesBlackBox(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping connector process fixture in short mode")
	}
	harness := newRuntimeHarness(t)
	projectPath := harness.newProject(t, "copilot-output-close")
	harness.deferDown(t, projectPath)
	harness.mustRun(t, projectPath, "connector", "copilot", "install")
	harness.mustRun(t, projectPath, "server", "up", "-d")

	peer := startCopilotBridgePeer(t, harness.bin, projectPath, "33333333-3333-4333-8333-333333333333")
	if err := peer.stdout.Close(); err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(peer.stdin, `{"version":1,"kind":"request","id":"ping-output-close","method":"bridge.ping"}`+"\n")
	_ = peer.stdin.Close()
	done := make(chan error, 1)
	go func() { done <- peer.command.Wait() }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("bridge treated a closed output reader as a clean shutdown")
		}
	case <-time.After(5 * time.Second):
		_ = peer.command.Process.Kill()
		t.Fatal("bridge survived a closed output reader")
	}
	peer.command = nil
}

func TestCopilotBridgeBackgroundRecoveryLeavesIntentionalShutdownStoppedBlackBox(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping connector process fixture in short mode")
	}
	harness := newRuntimeHarness(t)
	projectPath := harness.newProject(t, "copilot-stays-down")
	harness.deferDown(t, projectPath)
	harness.mustRun(t, projectPath, "connector", "copilot", "install")
	harness.mustRun(t, projectPath, "server", "up", "-d")

	peer := startCopilotBridgePeer(t, harness.bin, projectPath, "44444444-4444-4444-8444-444444444444")
	defer peer.close(t)
	peer.onboard(t)
	harness.mustRun(t, projectPath, "server", "down", "--force")

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		status := harness.mustRun(t, projectPath, "server", "status")
		if statusField(status, "State") != "not_running" {
			t.Fatalf("background connector restarted an intentionally stopped server:\n%s", status)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

type copilotBridgePeer struct {
	command *exec.Cmd
	stdin   io.WriteCloser
	stdout  io.ReadCloser
	reader  *bufio.Reader
	stderr  bytes.Buffer
	nextID  int
}

type copilotBridgeFrame struct {
	Version int             `json:"version"`
	Kind    string          `json:"kind"`
	ID      string          `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Payload json.RawMessage `json:"payload,omitempty"`
	Error   *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

func assertCopilotBridgeRejected(t *testing.T, binary, projectPath, subject, want string) {
	t.Helper()
	command := exec.Command(binary, "connector", "copilot", "bridge")
	command.Dir = projectPath
	stdin, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	command.Stdout, command.Stderr = &output, &output
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	hello := fmt.Sprintf(`{"version":1,"kind":"hello","payload":{"session_id":%q,"project_root":%q,"extension_pid":%d}}`+"\n", subject, projectPath, os.Getpid())
	if _, err := io.WriteString(stdin, hello); err != nil {
		t.Fatal(err)
	}
	_ = stdin.Close()
	if err := command.Wait(); err == nil || !strings.Contains(output.String(), want) {
		t.Fatalf("conflicting Copilot bridge: err=%v output=%q", err, output.String())
	}
}

func startCopilotBridgePeer(t *testing.T, binary, projectPath, subject string) *copilotBridgePeer {
	t.Helper()
	command := exec.Command(binary, "connector", "copilot", "bridge")
	command.Dir = projectPath
	stdin, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	peer := &copilotBridgePeer{command: command, stdin: stdin, stdout: stdout, reader: bufio.NewReader(stdout)}
	command.Stderr = &peer.stderr
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	hello := fmt.Sprintf(`{"version":1,"kind":"hello","payload":{"session_id":%q,"project_root":%q,"extension_pid":%d}}`+"\n", subject, projectPath, os.Getpid())
	if _, err := io.WriteString(stdin, hello); err != nil {
		t.Fatal(err)
	}
	ready := peer.read(t)
	if ready.Kind != "event" || ready.Method != "bridge.ready" || !bytes.Contains(ready.Payload, []byte(`"chat_enabled":true`)) {
		t.Fatalf("bridge ready = %+v stderr=%s", ready, peer.stderr.String())
	}
	return peer
}

func (peer *copilotBridgePeer) read(t *testing.T) copilotBridgeFrame {
	t.Helper()
	type result struct {
		line []byte
		err  error
	}
	resultChannel := make(chan result, 1)
	go func() { line, err := peer.reader.ReadBytes('\n'); resultChannel <- result{line, err} }()
	select {
	case result := <-resultChannel:
		if result.err != nil {
			t.Fatalf("read bridge frame: %v stderr=%s", result.err, peer.stderr.String())
		}
		var frame copilotBridgeFrame
		if err := json.Unmarshal(result.line, &frame); err != nil {
			t.Fatalf("decode bridge frame %q: %v", result.line, err)
		}
		return frame
	case <-time.After(15 * time.Second):
		t.Fatalf("timed out reading bridge frame; stderr=%s", peer.stderr.String())
		return copilotBridgeFrame{}
	}
}

func (peer *copilotBridgePeer) request(t *testing.T, method string, payload any) copilotBridgeFrame {
	t.Helper()
	peer.nextID++
	id := fmt.Sprintf("test-%d", peer.nextID)
	encodedPayload, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	line := fmt.Sprintf(`{"version":1,"kind":"request","id":%q,"method":%q,"payload":%s}`+"\n", id, method, encodedPayload)
	if _, err := io.WriteString(peer.stdin, line); err != nil {
		t.Fatal(err)
	}
	frame := peer.read(t)
	if frame.Kind != "response" || frame.ID != id {
		t.Fatalf("response = %+v, want id %s", frame, id)
	}
	return frame
}

func (peer *copilotBridgePeer) onboard(t *testing.T) string {
	t.Helper()
	frame := peer.request(t, "chat.onboard", map[string]any{})
	if frame.Error != nil {
		t.Fatalf("onboard failed: %+v", frame.Error)
	}
	var result struct {
		MemberID      string `json:"member_id"`
		NativeSubject string `json:"native_subject"`
	}
	if err := json.Unmarshal(frame.Payload, &result); err != nil {
		t.Fatal(err)
	}
	if result.MemberID == "" || result.NativeSubject != "" {
		t.Fatalf("onboard payload = %s", frame.Payload)
	}
	return result.MemberID
}

func (peer *copilotBridgePeer) close(t *testing.T) {
	t.Helper()
	if peer.command == nil {
		return
	}
	_, _ = io.WriteString(peer.stdin, `{"version":1,"kind":"goodbye"}`+"\n")
	_ = peer.stdin.Close()
	done := make(chan error, 1)
	go func() { done <- peer.command.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("bridge close: %v stderr=%s", err, peer.stderr.String())
		}
	case <-time.After(5 * time.Second):
		_ = peer.command.Process.Kill()
		t.Fatal("bridge did not close")
	}
	peer.command = nil
}
