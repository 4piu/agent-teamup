//go:build linux

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

const antigravityShortModel = "gemini-4-hydrogen-low"

type antigravityShortApp struct {
	binary string
	model  string
	env    []string
}

func openAntigravityShortApp(t *testing.T, gate string) antigravityShortApp {
	t.Helper()
	if os.Getenv(gate) != "1" {
		t.Skipf("set %s=1 to run the authenticated Antigravity smoke", gate)
	}
	if os.Getenv("DBUS_SESSION_BUS_ADDRESS") == "" {
		t.Fatal("agy is not signed in")
	}
	binary, err := exec.LookPath("agy")
	if err != nil {
		t.Fatal(err)
	}
	model := os.Getenv("TEAMUP_ANTIGRAVITY_LIVE_MODEL")
	if model == "" {
		model = antigravityShortModel
	}
	app := antigravityShortApp{binary: binary, model: model, env: os.Environ()}
	err = app.checkModel()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("Antigravity model: %s", model)
	return app
}

func (app antigravityShortApp) checkModel() error {
	out, err := app.run("", 25*time.Second, "models")
	output := strings.ToLower(string(out))
	if strings.Contains(output, "not signed in") || strings.Contains(output, "not logged in") || strings.Contains(output, "not authenticated") || strings.Contains(output, "please sign in") {
		return errors.New("agy is not signed in")
	}
	if err != nil {
		return fmt.Errorf("agy models failed: %w", err)
	}
	for _, line := range strings.Split(string(out), "\n") {
		if fields := strings.Fields(line); len(fields) > 0 && fields[0] == app.model {
			return nil
		}
	}
	return fmt.Errorf("agy models did not list %q", app.model)
}

func (app antigravityShortApp) run(dir string, timeout time.Duration, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	command := exec.CommandContext(ctx, app.binary, args...)
	command.Dir = dir
	command.Env = app.env
	command.WaitDelay = 3 * time.Second
	return command.CombinedOutput()
}

func (app antigravityShortApp) checkConversationGone(t *testing.T, project, id string) bool {
	t.Helper()
	out, err := app.run(project, 20*time.Second, "conversations", "clean", "--dry-run", id)
	var exit *exec.ExitError
	want := fmt.Sprintf("Error: conversation %q not found", id)
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || strings.TrimSpace(string(out)) != want {
		t.Errorf("could not verify native conversation %s was removed: %v", id, err)
		return false
	}
	t.Logf("native conversation absent: %s", id)
	return true
}

type antigravityShortRun struct {
	ID     string `json:"conversation_id"`
	Status string `json:"status"`
	Turns  int    `json:"num_turns"`
}

func (app antigravityShortApp) prompt(t *testing.T, project, prompt string, resume bool, owned map[string]bool) string {
	t.Helper()
	args := []string{"--no-server", "--dangerously-skip-permissions", "--model", app.model, "--output-format", "json", "--print-timeout", "90s"}
	if resume {
		args = append(args, "-c")
	}
	out, err := app.run(project, 105*time.Second, append(args, "-p", prompt)...)
	var result antigravityShortRun
	decodeErr := json.Unmarshal(out, &result)
	if _, idErr := uuid.Parse(result.ID); idErr == nil {
		owned[result.ID] = true
	}
	t.Logf("agy print resume=%t conversation=%q status=%q reported_turns=%d", resume, result.ID, result.Status, result.Turns)
	if err != nil || decodeErr != nil || !owned[result.ID] || result.Status != "SUCCESS" {
		t.Fatalf("agy print did not complete successfully: process=%v json=%v", err, decodeErr)
	}
	return result.ID
}

type antigravityObservation struct {
	Conversation string `json:"conversation"`
	Root         string `json:"root"`
	Send         bool   `json:"send"`
	Refused      bool   `json:"not_joined"`
}

func antigravityObservations(path string) ([]antigravityObservation, error) {
	data, readErr := os.ReadFile(path)
	var events []antigravityObservation
	observationErr := readErr
	if readErr == nil && len(data) == 0 {
		observationErr = errors.New("empty connector observations")
	}
	if len(data) > 0 && data[len(data)-1] != '\n' {
		observationErr = errors.Join(observationErr, errors.New("unterminated connector observation"))
	}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var event antigravityObservation
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			observationErr = errors.Join(observationErr, fmt.Errorf("invalid connector observation: %w", err))
			continue
		}
		events = append(events, event)
	}
	return events, observationErr
}

func shellLiteral(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

func antigravityPersonLauncher(t *testing.T, harness *runtimeHarness, trace string) string {
	t.Helper()
	observer, err := filepath.Abs("testdata/antigravity-live-observer.py")
	if err != nil {
		t.Fatal(err)
	}
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal(err)
	}
	manager := testTeamupManager(t)
	path := filepath.Join(harness.root, "manager-observer")
	script := "#!/bin/sh\nexec " + shellLiteral(python) + " " + shellLiteral(observer) + " " + shellLiteral(trace) + " " + shellLiteral(manager) + " \"$@\"\n"
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLiveAntigravityPersonRunSmoke(t *testing.T) {
	app := openAntigravityShortApp(t, "TEAMUP_RUN_ANTIGRAVITY_BYOC_LIVE")
	harness := newRuntimeHarness(t)
	project := harness.newProject(t, "person")
	trace := filepath.Join(harness.root, "connector.jsonl")
	owned := map[string]bool{}
	var root string
	var promptAttempted bool
	t.Cleanup(func() {
		events, err := antigravityObservations(trace)
		if promptAttempted && err != nil {
			t.Errorf("person-run native cleanup could not be fully verified: %v", err)
		}
		for _, event := range events {
			if _, err := uuid.Parse(event.Conversation); err == nil && (event.Root == root || event.Conversation == root || root == "") {
				owned[event.Conversation] = true
			}
		}
		for id := range owned {
			_, err := app.run(project, 20*time.Second, "conversations", "clean", "--yes", id)
			if err != nil {
				t.Logf("native cleanup returned %v for %s; checking absence", err, id)
			}
			app.checkConversationGone(t, project, id)
		}
	})
	harness.deferDown(t, project)
	launcher := antigravityPersonLauncher(t, harness, trace)
	if out, err := harness.run(project, []string{"TEAMUP_MANAGER_EXECUTABLE=" + launcher}, "connector", "antigravity", "install"); err != nil {
		t.Fatalf("install scratch connector: %v\n%s", err, out)
	}
	harness.mustRun(t, project, "server", "ensure")
	initial := antigravityShortRoster(t, harness, project)

	promptAttempted = true
	root = app.prompt(t, project, "Call the Teamup join tool now with a new idempotency_key agy-smoke-join. Do not send a message or start a subagent. Stop after joining.", false, owned)
	attached := liveRosterAfterAttach(t, harness, project, initial)
	members := harness.mustRun(t, project, "members", "--json")
	var roster struct {
		Members []struct {
			ID   string `json:"id"`
			Name string `json:"display_name"`
		} `json:"members"`
	}
	if err := json.Unmarshal([]byte(members), &roster); err != nil {
		t.Fatal(err)
	}
	named := false
	for _, member := range roster.Members {
		named = named || (member.ID == attached.agentID && member.Name == "Antigravity "+root[:8])
	}
	if !named {
		t.Fatalf("member %s was not named for Antigravity conversation %s", attached.agentID, root)
	}

	const request = "ANTIGRAVITY_PERSON_RUN_REQUEST"
	const reply = "ANTIGRAVITY_PERSON_RUN_REPLY"
	inbound := antigravityShortSend(t, harness, project, attached, request)
	if len(inbound.ReadState) != 1 || inbound.ReadState[0].MemberID != attached.agentID || string(inbound.ReadState[0].SeenAt) != "null" {
		t.Fatalf("request %s was not admitted unread for %s: %+v", inbound.ID, attached.agentID, inbound.ReadState)
	}
	prompt := fmt.Sprintf("Call Teamup inbox to read %s. Start exactly one subagent. Instruct it to use the Teamup send tool itself, without calling join, with these exact argument names and values: channel_id %q, recipient_member_ids [%q], reply_to_message_id %q, idempotency_key agy-person-smoke-reply, and text %q. The subagent must report the exact tool error if refused. Never send from this main session and do not attempt a fallback.", request, attached.globalID, attached.humanID, inbound.ID, reply)
	if resumed := app.prompt(t, project, prompt, true, owned); resumed != root {
		t.Fatalf("resume changed the native conversation: %s -> %s", root, resumed)
	}
	events, err := antigravityObservations(trace)
	if err != nil {
		t.Logf("connector observations incomplete: %v", err)
	}
	for _, event := range events {
		if event.Send && event.Refused && event.Conversation != "" && event.Conversation != root && event.Root == root {
			t.Logf("subagent %s reply refused: this Antigravity conversation has not joined the Teamup room", event.Conversation)
		}
	}
	resumed := liveRosterAfterAttach(t, harness, project, initial)
	if resumed != attached {
		t.Fatalf("resume changed room identity: before=%+v after=%+v", attached, resumed)
	}
	history := []byte(harness.mustRun(t, project, "history", "--limit", "20", "--json"))
	read, err := findLiveMessage(history, request, attached.humanID, attached.globalID, []string{attached.agentID}, nil)
	if err != nil || read.ID != inbound.ID || len(read.ReadState) != 1 || read.ReadState[0].MemberID != attached.agentID {
		t.Fatalf("history lacks the admitted request and its read state: %v", err)
	}
	var seen string
	if err := json.Unmarshal(read.ReadState[0].SeenAt, &seen); err != nil || seen == "" {
		t.Fatalf("resumed member did not read request %s: seen_at=%s, err=%v", inbound.ID, read.ReadState[0].SeenAt, err)
	}
	if _, err := findLiveMessage(history, reply, attached.agentID, attached.globalID, []string{attached.humanID}, &inbound.ID); err != nil {
		t.Fatalf("subagent reply: %v", err)
	}
	t.Logf("conversation %s kept member %s and read %s at %s", root, attached.agentID, inbound.ID, seen)
}

func antigravityShortRoster(t *testing.T, harness *runtimeHarness, project string) liveRoster {
	t.Helper()
	roster, err := decodeLiveRoster(
		[]byte(harness.mustRun(t, project, "members", "--json")),
		[]byte(harness.mustRun(t, project, "channels", "--json")), false)
	if err != nil {
		t.Fatal(err)
	}
	return roster
}

func antigravityShortSend(t *testing.T, harness *runtimeHarness, project string, roster liveRoster, message string) liveMessage {
	t.Helper()
	out := harness.mustRun(t, project, "send", "--channel", roster.globalID, "--to", roster.agentID,
		"--text", message, "--priority", "normal", "--idempotency-key", "agy-smoke-request", "--json")
	var result struct {
		Message liveMessage `json:"message"`
	}
	if err := json.Unmarshal([]byte(out), &result); err != nil || result.Message.ID == "" ||
		result.Message.SenderMemberID != roster.humanID || result.Message.ChannelID != roster.globalID {
		t.Fatalf("request admission did not identify the intended sender and channel: %v", err)
	}
	return result.Message
}

func TestAntigravityPersonObservationsRetainChildFromIncompleteTrace(t *testing.T) {
	path := filepath.Join(t.TempDir(), "connector.jsonl")
	if _, err := antigravityObservations(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing trace error = %v, want not exist", err)
	}
	const root = "81a4d875-76bb-4a05-a978-1a02ba6b162c"
	const child = "bcb4b80e-c61e-4ab5-9031-d3c5f91a8257"
	receipt := `{"conversation":"` + child + `","root":"` + root + `"}`
	for _, tail := range []string{"", "\n{", "\n{\n"} {
		if err := os.WriteFile(path, []byte(receipt+tail), 0600); err != nil {
			t.Fatal(err)
		}
		events, err := antigravityObservations(path)
		if err == nil || len(events) != 1 || events[0].Conversation != child || events[0].Root != root {
			t.Errorf("trace with tail %q = %v, %v, want child and a read error", tail, events, err)
		}
	}
	if err := os.WriteFile(path, []byte(receipt+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if events, err := antigravityObservations(path); err != nil || len(events) != 1 {
		t.Errorf("complete trace = %v, %v, want one event and no error", events, err)
	}
}
