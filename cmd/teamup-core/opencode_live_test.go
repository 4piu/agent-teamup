//go:build linux

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestLiveOpenCodePersistentNormalPriorityDelivery(t *testing.T) {
	if os.Getenv("TEAMUP_RUN_OPENCODE_NATIVE_LIVE") != "1" {
		t.Skip("set TEAMUP_RUN_OPENCODE_NATIVE_LIVE=1 to run the model-free OpenCode native-delivery gate")
	}
	if testing.Short() {
		t.Skip("skipping live OpenCode gate in short mode")
	}
	if _, err := exec.LookPath("opencode"); err != nil {
		t.Skip("opencode is not installed")
	}
	harness := newRuntimeHarness(t)
	projectPath := harness.newProject(t, "opencode-native-live")
	harness.deferDown(t, projectPath)
	harness.mustRun(t, projectPath, "connector", "opencode", "install")
	harness.mustRun(t, projectPath, "server", "up", "-d")

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	password := "teamup-opencode-native-live"
	logFile, err := os.CreateTemp(harness.root, "opencode-serve-*.log")
	if err != nil {
		t.Fatal(err)
	}
	defer logFile.Close()
	command := exec.Command("opencode", "serve", "--hostname", "127.0.0.1", "--port", fmt.Sprint(port))
	command.Dir = projectPath
	command.Env = replaceEnvironment(harness.env, []string{
		"PWD=" + projectPath, "OPENCODE_SERVER_PASSWORD=" + password,
	}, "PWD", "OPENCODE_SERVER_PASSWORD")
	command.Stdout, command.Stderr = logFile, logFile
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	waited := make(chan error, 1)
	go func() { waited <- command.Wait() }()
	t.Cleanup(func() {
		if command.Process != nil {
			_ = command.Process.Signal(os.Interrupt)
		}
		select {
		case <-waited:
		case <-time.After(3 * time.Second):
			if command.Process != nil {
				_ = command.Process.Kill()
			}
			<-waited
		}
	})
	baseURL := fmt.Sprintf("http://127.0.0.1:%d", port)
	client := &http.Client{Timeout: 5 * time.Second}
	api := func(method, path string, input, output any) int {
		t.Helper()
		var body io.Reader
		if input != nil {
			encoded, encodeErr := json.Marshal(input)
			if encodeErr != nil {
				t.Fatal(encodeErr)
			}
			body = bytes.NewReader(encoded)
		}
		request, requestErr := http.NewRequest(method, baseURL+path, body)
		if requestErr != nil {
			t.Fatal(requestErr)
		}
		request.SetBasicAuth("opencode", password)
		if input != nil {
			request.Header.Set("Content-Type", "application/json")
		}
		response, requestErr := client.Do(request)
		if requestErr != nil {
			return 0
		}
		defer response.Body.Close()
		data, readErr := io.ReadAll(response.Body)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if output != nil && len(data) > 0 {
			if decodeErr := json.Unmarshal(data, output); decodeErr != nil {
				t.Fatalf("decode OpenCode %s %s: %v; body=%s", method, path, decodeErr, data)
			}
		}
		return response.StatusCode
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if api(http.MethodGet, "/api/info", nil, &map[string]any{}) == http.StatusOK {
			break
		}
		select {
		case processErr := <-waited:
			waited <- processErr
			logData, _ := os.ReadFile(logFile.Name())
			t.Fatalf("OpenCode server exited early: %v\n%s", processErr, logData)
		default:
		}
		if time.Now().After(deadline) {
			logData, _ := os.ReadFile(logFile.Name())
			t.Fatalf("OpenCode server did not become ready\n%s", logData)
		}
		time.Sleep(50 * time.Millisecond)
	}

	var created struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if status := api(http.MethodPost, "/api/session", map[string]any{
		"title": "Teamup model-free native gate", "location": map[string]string{"directory": projectPath},
	}, &created); status != http.StatusOK || created.Data.ID == "" {
		t.Fatalf("create OpenCode session status=%d response=%+v", status, created)
	}
	sessionID := created.Data.ID
	t.Cleanup(func() { _ = api(http.MethodDelete, "/api/session/"+sessionID, nil, nil) })
	var admitted map[string]any
	if status := api(http.MethodPost, "/api/session/"+sessionID+"/prompt", map[string]any{
		"id": "msg_teamup_native_gate_attach", "text": "Attach Teamup without model execution.",
		"delivery": "queue", "resume": false,
	}, &admitted); status != http.StatusOK {
		t.Fatalf("attach prompt status=%d response=%+v", status, admitted)
	}

	type memberDocument struct {
		Members []struct {
			ID          string `json:"id"`
			Kind        string `json:"kind"`
			Description string `json:"description"`
			Status      string `json:"status"`
			Membership  string `json:"membership"`
		} `json:"members"`
	}
	memberID := ""
	deadline = time.Now().Add(5 * time.Second)
	for memberID == "" {
		var members memberDocument
		if err := json.Unmarshal([]byte(harness.mustRun(t, projectPath, "chat", "members", "--json")), &members); err != nil {
			t.Fatal(err)
		}
		for _, member := range members.Members {
			if member.Kind == "agent" && member.Description == "OpenCode persistent project-plugin conversation" && (member.Membership == "active" && member.Status != "offline") {
				memberID = member.ID
			}
		}
		if memberID == "" {
			if time.Now().After(deadline) {
				t.Fatal("persistent OpenCode member did not become online")
			}
			time.Sleep(25 * time.Millisecond)
		}
	}
	var secondCreated struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if status := api(http.MethodPost, "/api/session", map[string]any{
		"title": "Teamup second root isolation gate", "location": map[string]string{"directory": projectPath},
	}, &secondCreated); status != http.StatusOK || secondCreated.Data.ID == "" {
		t.Fatalf("create second OpenCode session status=%d response=%+v", status, secondCreated)
	}
	secondSessionID := secondCreated.Data.ID
	if status := api(http.MethodPost, "/api/session/"+secondSessionID+"/prompt", map[string]any{
		"id": "msg_teamup_native_gate_second", "text": "Attach a second Teamup root without model execution.",
		"delivery": "queue", "resume": false,
	}, &map[string]any{}); status != http.StatusOK {
		t.Fatalf("attach second root status=%d", status)
	}
	deadline = time.Now().Add(5 * time.Second)
	for {
		var members memberDocument
		if err := json.Unmarshal([]byte(harness.mustRun(t, projectPath, "chat", "members", "--json")), &members); err != nil {
			t.Fatal(err)
		}
		onlineAgents := 0
		for _, member := range members.Members {
			if member.Kind == "agent" && member.Description == "OpenCode persistent project-plugin conversation" && (member.Membership == "active" && member.Status != "offline") {
				onlineAgents++
			}
		}
		if onlineAgents == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("two OpenCode roots did not create two online members: %+v", members)
		}
		time.Sleep(25 * time.Millisecond)
	}
	if status := api(http.MethodDelete, "/api/session/"+secondSessionID, nil, nil); status != http.StatusNoContent {
		t.Fatalf("delete second OpenCode session status=%d", status)
	}
	deadline = time.Now().Add(5 * time.Second)
	for {
		var members memberDocument
		if err := json.Unmarshal([]byte(harness.mustRun(t, projectPath, "chat", "members", "--json")), &members); err != nil {
			t.Fatal(err)
		}
		onlineAgents, firstOnline := 0, false
		for _, member := range members.Members {
			if member.Kind == "agent" && (member.Membership == "active" && member.Status != "offline") {
				onlineAgents++
			}
			if member.ID == memberID {
				firstOnline = (member.Membership == "active" && member.Status != "offline")
			}
		}
		if onlineAgents == 1 && firstOnline {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("deleting second OpenCode root disturbed first root: %+v", members)
		}
		time.Sleep(25 * time.Millisecond)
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
	if channelID == "" {
		t.Fatal("global channel is missing")
	}
	snapshot := harness.mustRun(t, projectPath, "chat", "snapshot", "--json")
	if strings.Contains(snapshot, `"methods"`) || !strings.Contains(snapshot, `"membership":"active"`) {
		t.Fatalf("noncanonical OpenCode roster: %s", snapshot)
	}
	for _, deliveryTest := range []struct{ priority, marker string }{
		{"normal", "OpenCode normal native queue gate."},
		{"priority", "OpenCode best-effort priority native gate."},
		{"normal", "OpenCode second normal native queue gate."},
	} {
		admissionJSON := harness.mustRun(t, projectPath, "chat", "send", "--channel", channelID,
			"--to", memberID, "--text", deliveryTest.marker, "--priority", deliveryTest.priority, "--json")
		var admission struct {
			RecipientResults []struct {
				DeliveryID     *string                           `json:"delivery_id"`
				Disposition    string                            `json:"disposition"`
				QueueLocation  *string                           `json:"queue_location"`
				PriorityResult *struct{ Action, Outcome string } `json:"priority_result"`
			} `json:"recipient_results"`
		}
		if err := json.Unmarshal([]byte(admissionJSON), &admission); err != nil || len(admission.RecipientResults) != 1 || admission.RecipientResults[0].DeliveryID == nil {
			t.Fatalf("delivery admission=%s err=%v", admissionJSON, err)
		}
		receipt := admission.RecipientResults[0]
		// Sender intent cannot force a native method. A retained receipt may
		// prove queue acceptance or an applied priority effect; a bare historical
		// succeeded read does not reconstruct the chosen native route.
		if receipt.Disposition != "awaiting_receipt" {
			if receipt.Disposition == "queued" {
				if receipt.QueueLocation == nil || *receipt.QueueLocation != "native" {
					t.Fatalf("native queue acceptance not proved: %s", admissionJSON)
				}
			} else if receipt.Disposition == "steered" || receipt.Disposition == "interrupted_and_accepted" {
				if deliveryTest.priority != "priority" || receipt.PriorityResult == nil || receipt.PriorityResult.Outcome != "applied" {
					t.Fatalf("priority effect lacks native proof: %s", admissionJSON)
				}
			} else {
				t.Fatalf("native input not accepted: %s", admissionJSON)
			}
		}
		deadline = time.Now().Add(5 * time.Second)
		for {
			shown := harness.mustRun(t, projectPath, "chat", "delivery", *receipt.DeliveryID, "--json")
			if strings.Contains(shown, `"state":"succeeded"`) {
				break
			}
			if strings.Contains(shown, `"state":"failed"`) || strings.Contains(shown, `"state":"outcome_unknown"`) || time.Now().After(deadline) {
				t.Fatalf("OpenCode %s native input did not succeed: %s", deliveryTest.priority, shown)
			}
			time.Sleep(25 * time.Millisecond)
		}
	}

	if status := api(http.MethodDelete, "/api/session/"+sessionID, nil, nil); status != http.StatusNoContent {
		t.Fatalf("delete OpenCode session status=%d", status)
	}
	deadline = time.Now().Add(5 * time.Second)
	for {
		var members memberDocument
		if err := json.Unmarshal([]byte(harness.mustRun(t, projectPath, "chat", "members", "--json")), &members); err != nil {
			t.Fatal(err)
		}
		offline := false
		for _, member := range members.Members {
			if member.ID == memberID {
				offline = !(member.Membership == "active" && member.Status != "offline")
			}
		}
		if offline {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("deleted OpenCode session left its Teamup bridge online")
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func TestLiveOpenCodeProjectPluginRoundTripResumeAndIsolation(t *testing.T) {
	if os.Getenv("TEAMUP_RUN_OPENCODE_LIVE") != "1" {
		t.Skip("set TEAMUP_RUN_OPENCODE_LIVE=1 to run the real zero-cost OpenCode gate")
	}
	if testing.Short() {
		t.Skip("skipping live OpenCode gate in short mode")
	}
	if _, err := exec.LookPath("opencode"); err != nil {
		t.Skip("opencode is not installed")
	}
	harness := newRuntimeHarness(t)
	projectPath := harness.newProject(t, "opencode-live")
	harness.deferDown(t, projectPath)
	harness.mustRun(t, projectPath, "connector", "opencode", "install")
	harness.mustRun(t, projectPath, "server", "up", "-d")

	runOpenCodeLivePrompt(t, harness, projectPath, "OPENCODE_LIVE_FIRST", "first-open-code-message")
	firstSession := newestOpenCodeSession(t, harness, projectPath)
	if countOpenCodeMembers(t, harness, projectPath) != 1 {
		t.Fatal("first OpenCode turn did not create exactly one Teamup agent member")
	}
	runOpenCodeLiveResume(t, harness, projectPath, firstSession, "OPENCODE_LIVE_RESUME", "resume-open-code-message")
	if countOpenCodeMembers(t, harness, projectPath) != 1 {
		t.Fatal("exact OpenCode resume changed Teamup member identity")
	}
	runOpenCodeLivePrompt(t, harness, projectPath, "OPENCODE_LIVE_SECOND", "second-open-code-message")
	if countOpenCodeMembers(t, harness, projectPath) != 2 {
		t.Fatal("two OpenCode native sessions did not remain isolated")
	}
	history := harness.mustRun(t, projectPath, "chat", "history", "--limit", "100", "--json")
	for _, marker := range []string{"OPENCODE_LIVE_FIRST", "OPENCODE_LIVE_RESUME", "OPENCODE_LIVE_SECOND"} {
		if !strings.Contains(history, marker) {
			t.Fatalf("history missing %s: %s", marker, history)
		}
	}

	for _, sessionID := range listOpenCodeSessions(t, harness, projectPath) {
		command := exec.Command("opencode", "session", "delete", "--standalone", sessionID)
		command.Dir = projectPath
		command.Env = replaceEnvironment(harness.env, []string{"PWD=" + projectPath}, "PWD")
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("delete OpenCode session %s: %v\n%s", sessionID, err, output)
		}
	}
}

func runOpenCodeLivePrompt(t *testing.T, harness *runtimeHarness, projectPath, marker, key string) {
	t.Helper()
	prompt := "Use teamup.status and teamup.room_snapshot. Find the human member and the global channel, then call teamup.send once with idempotency_key " + key + " and text exactly " + marker + ". Do not modify project files."
	runOpenCodeCommand(t, harness, projectPath, "run", "--standalone", "--model", openCodeLiveModel(), prompt)
}

func runOpenCodeLiveResume(t *testing.T, harness *runtimeHarness, projectPath, sessionID, marker, key string) {
	t.Helper()
	prompt := "Use teamup.status and teamup.room_snapshot, then send the human member text exactly " + marker + " in the global channel with idempotency_key " + key + ". Do not modify project files."
	runOpenCodeCommand(t, harness, projectPath, "run", "--standalone", "--session", sessionID, "--model", openCodeLiveModel(), prompt)
}

func openCodeLiveModel() string {
	if model := os.Getenv("TEAMUP_OPENCODE_LIVE_MODEL"); model != "" {
		return model
	}
	return "opencode/ling-3.0-flash-fin-free"
}

func runOpenCodeCommand(t *testing.T, harness *runtimeHarness, projectPath string, arguments ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "opencode", arguments...)
	command.Dir = projectPath
	// OpenCode 2.0.10 resolves the project from PWD rather than solely from the
	// process working directory. Keep both values aligned so tests and future
	// launchers cannot silently attach a native session to the wrong project.
	command.Env = replaceEnvironment(harness.env, []string{"PWD=" + projectPath}, "PWD")
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := command.Run(); err != nil {
		t.Fatalf("opencode %v: %v\nstdout=%s\nstderr=%s", arguments, err, stdout.String(), stderr.String())
	}
	return stdout.String()
}

func listOpenCodeSessions(t *testing.T, harness *runtimeHarness, projectPath string) []string {
	t.Helper()
	output := runOpenCodeCommand(t, harness, projectPath, "session", "list", "--standalone", "--format", "json")
	var sessions []struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(output), &sessions); err != nil {
		t.Fatalf("decode OpenCode sessions: %v; output=%s", err, output)
	}
	result := make([]string, 0, len(sessions))
	for _, session := range sessions {
		if strings.HasPrefix(session.ID, "ses_") {
			result = append(result, session.ID)
		}
	}
	return result
}

func newestOpenCodeSession(t *testing.T, harness *runtimeHarness, projectPath string) string {
	t.Helper()
	sessions := listOpenCodeSessions(t, harness, projectPath)
	if len(sessions) == 0 {
		t.Fatal("OpenCode created no native session")
	}
	return sessions[0]
}

func countOpenCodeMembers(t *testing.T, harness *runtimeHarness, projectPath string) int {
	t.Helper()
	output := harness.mustRun(t, projectPath, "chat", "members", "--json")
	var document struct {
		Members []struct {
			Kind        string `json:"kind"`
			Description string `json:"description"`
		} `json:"members"`
	}
	if err := json.Unmarshal([]byte(output), &document); err != nil {
		t.Fatalf("decode Teamup members: %v; output=%s", err, output)
	}
	count := 0
	for _, member := range document.Members {
		if member.Kind == "agent" && member.Description == "OpenCode persistent project-plugin conversation" {
			count++
		}
	}
	return count
}
