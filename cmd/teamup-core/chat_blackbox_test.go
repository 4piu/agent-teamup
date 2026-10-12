//go:build linux

package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestChatCLIExternalBlackBox(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping executable chat fixture in short mode")
	}
	harness := newRuntimeHarness(t)
	project := harness.newProject(t, "chat-cli")
	harness.deferDown(t, project)

	usage := harness.command(project, nil, "chat", "send", "--json", "--channel", "missing-recipients")
	var usageStdout, usageStderr bytes.Buffer
	usage.Stdout, usage.Stderr = &usageStdout, &usageStderr
	err := usage.Run()
	var usageExit *exec.ExitError
	if !errors.As(err, &usageExit) || usageExit.ExitCode() != 2 || usageStdout.Len() != 0 || !json.Valid(usageStderr.Bytes()) {
		t.Fatalf("usage exit=%v stdout=%q stderr=%q", err, usageStdout.String(), usageStderr.String())
	}

	harness.mustRun(t, project, "server", "up", "-d") // hold the server: reads never start it or extend its 200ms test idle timeout
	membersOutput := harness.mustRun(t, project, "chat", "members", "--json")
	var members struct {
		Members []struct {
			ID          string `json:"id"`
			DisplayName string `json:"display_name"`
		} `json:"members"`
	}
	if err := json.Unmarshal([]byte(membersOutput), &members); err != nil || len(members.Members) != 1 {
		t.Fatalf("members output=%q err=%v", membersOutput, err)
	}
	assertCLIOutputRedacted(t, membersOutput)

	channelsOutput := harness.mustRun(t, project, "chat", "channels", "--json")
	var channels struct {
		Channels []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"channels"`
	}
	if err := json.Unmarshal([]byte(channelsOutput), &channels); err != nil || len(channels.Channels) != 1 {
		t.Fatalf("channels output=%q err=%v", channelsOutput, err)
	}

	human := members.Members[0].ID
	channel := channels.Channels[0].ID
	for _, check := range []struct {
		command string
		id      string
		name    string
		headers []string
	}{
		{"members", human, members.Members[0].DisplayName, []string{"NAME", "KIND", "STATE", "PRESENCE", "ACTIVITY", "MODEL", "CONTEXT", "LIMITS", "BRANCH", "LAST ONLINE"}},
		{"channels", channel, channels.Channels[0].Name, []string{"NAME", "STATE", "GLOBAL"}},
	} {
		output := harness.mustRun(t, project, "chat", check.command)
		lines := strings.Split(strings.TrimSuffix(output, "\n"), "\n")
		if len(lines) != 2 || check.name == "" || !strings.Contains(lines[1], check.name) || strings.Contains(output, check.id) || strings.Contains(lines[0], "ID") {
			t.Fatalf("%s is not a header and one name-only row: %q", check.command, output)
		}
		for _, header := range check.headers {
			if !strings.Contains(lines[0], header) {
				t.Errorf("%s table missing %s: %q", check.command, header, output)
			}
		}
	}
	sendOutput := harness.mustRun(t, project, "chat", "send", "--channel", channel,
		"--to", human, "--text", "first CLI message", "--json")
	sent := decodeCLISend(t, sendOutput)
	if sent.IdempotencyKey == "" || sent.Replayed || sent.Message.ID == "" || sent.Message.AcceptedSequence == 0 ||
		len(sent.Message.ReadState) != 1 || sent.Message.ReadState[0].MemberID != human || sent.Message.ReadState[0].State != "unread" ||
		strings.Contains(sendOutput, "recipient_results") {
		t.Fatalf("send was not an admission with one unread entry: %s", sendOutput)
	}
	assertCLIOutputRedacted(t, sendOutput)

	// Text output reports the admission and read state, never receipts.
	textSend := harness.mustRun(t, project, "chat", "send", "--channel", channel, "--to", human, "--text", "second CLI message")
	if !strings.HasPrefix(textSend, "Sent msg_") || !strings.Contains(textSend, "  "+human+": unread\n") {
		t.Fatalf("text send=%q", textSend)
	}
	for _, forbidden := range []string{"deliver", "queue", "receipt", "disposition"} {
		if strings.Contains(strings.ToLower(textSend), forbidden) {
			t.Fatalf("text send mentions %q: %s", forbidden, textSend)
		}
	}

	for _, command := range [][]string{
		{"chat", "snapshot", "--json"},
		{"chat", "history", "--limit", "1", "--json"},
		{"chat", "history", "--at-or-before", fmt.Sprint(sent.Message.AcceptedSequence), "--json"},
		{"chat", "inbox", "--limit", "1", "--json"},
		{"chat", "inbox", "--summary", "--json"},
		{"chat", "show", sent.Message.ID, "--json"},
	} {
		output := harness.mustRun(t, project, command...)
		if !json.Valid([]byte(output)) {
			t.Fatalf("%v did not emit one JSON object: %q", command, output)
		}
		assertCLIOutputRedacted(t, output)
	}

	// The human's inbox holds both unread sends, oldest first. A one-item
	// page continues forward from its next_after_sequence.
	first := decodeCLIInbox(t, harness.mustRun(t, project, "chat", "inbox", "--limit", "1", "--json"))
	if len(first.Messages) != 1 || first.Messages[0].ID != sent.Message.ID || !first.HasMore || first.UnreadTotal != 2 ||
		first.NextAfterSequence != sent.Message.AcceptedSequence {
		t.Fatalf("first inbox page=%+v", first)
	}
	second := decodeCLIInbox(t, harness.mustRun(t, project, "chat", "inbox", "--after", fmt.Sprint(first.NextAfterSequence), "--json"))
	if len(second.Messages) != 1 || second.Messages[0].ID == sent.Message.ID || second.HasMore {
		t.Fatalf("second inbox page=%+v", second)
	}
	textInbox := harness.mustRun(t, project, "chat", "inbox", "--limit", "1")
	if !strings.Contains(textInbox, sent.Message.ID) || !strings.Contains(textInbox, "first CLI message") ||
		!strings.Contains(textInbox, "Unread: 2") || !strings.Contains(textInbox, fmt.Sprintf("teamup chat inbox --after %d", sent.Message.AcceptedSequence)) {
		t.Fatalf("text inbox=%q", textInbox)
	}
	// Reading never acknowledges.
	if state := cliReadState(t, harness.mustRun(t, project, "chat", "show", sent.Message.ID, "--json"), human); state.State != "unread" {
		t.Fatalf("an inbox read acknowledged: %+v", state)
	}

	acknowledged := harness.mustRun(t, project, "chat", "acknowledge", sent.Message.ID, "--json")
	var ack struct {
		Items []struct {
			ID             string `json:"id"`
			State          string `json:"state"`
			AcknowledgedAt string `json:"acknowledged_at"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(acknowledged), &ack); err != nil || len(ack.Items) != 1 || ack.Items[0].ID != sent.Message.ID ||
		ack.Items[0].State != "acknowledged" || ack.Items[0].AcknowledgedAt == "" {
		t.Fatalf("acknowledge=%s err=%v", acknowledged, err)
	}
	assertCLIOutputRedacted(t, acknowledged)
	shown := cliReadState(t, harness.mustRun(t, project, "chat", "show", sent.Message.ID, "--json"), human)
	if shown.State != "acknowledged" || shown.AcknowledgedAt != ack.Items[0].AcknowledgedAt {
		t.Fatalf("show after acknowledge=%+v", shown)
	}
	textShow := harness.mustRun(t, project, "chat", "show", sent.Message.ID)
	if !strings.Contains(textShow, human+": acknowledged at "+ack.Items[0].AcknowledgedAt) {
		t.Fatalf("text show=%q", textShow)
	}
	// A repeat keeps the first time; an unknown ID is reported, not fatal.
	const unknownMessageID = "msg_k9pztcj956za2r5krxyrda3skw"
	repeat := harness.mustRun(t, project, "chat", "acknowledge", sent.Message.ID, unknownMessageID)
	if !strings.Contains(repeat, sent.Message.ID+": acknowledged at "+ack.Items[0].AcknowledgedAt) || !strings.Contains(repeat, unknownMessageID+": not found") {
		t.Fatalf("repeat acknowledge=%q", repeat)
	}
	remaining := decodeCLIInbox(t, harness.mustRun(t, project, "chat", "inbox", "--json"))
	if remaining.UnreadTotal != 1 || len(remaining.Messages) != 1 || remaining.Messages[0].ID == sent.Message.ID {
		t.Fatalf("inbox after acknowledge=%+v", remaining)
	}

	// An exact replay with the same key and content returns the same message.
	stdinSend := func(text string) (string, error) {
		command := harness.command(project, nil, "chat", "send", "--channel", channel,
			"--to", human, "--text-file", "-", "--idempotency-key", "stdin-fixed-key", "--json")
		command.Stdin = strings.NewReader(text)
		output, err := command.CombinedOutput()
		return string(output), err
	}
	original, err := stdinSend("message from stdin")
	if err != nil {
		t.Fatalf("stdin send err=%v output=%s", err, original)
	}
	replayed, err := stdinSend("message from stdin")
	if err != nil {
		t.Fatalf("replayed send err=%v output=%s", err, replayed)
	}
	firstAdmission, replayAdmission := decodeCLISend(t, original), decodeCLISend(t, replayed)
	if firstAdmission.IdempotencyKey != "stdin-fixed-key" || firstAdmission.Replayed || !replayAdmission.Replayed ||
		replayAdmission.Message.ID != firstAdmission.Message.ID || replayAdmission.IdempotencyKey != "stdin-fixed-key" {
		t.Fatalf("exact replay: first=%s replay=%s", original, replayed)
	}
	if conflict, err := stdinSend("different text"); err == nil || !strings.Contains(conflict, "idempotency_conflict") {
		t.Fatalf("a changed send reused the key: err=%v output=%s", err, conflict)
	}

	// The removed delivery commands and the backward inbox are usage errors.
	for _, command := range [][]string{
		{"chat", "deliveries", "--json"},
		{"chat", "delivery", "del_x", "--json"},
		{"chat", "redeliver", sent.Message.ID, "--recipient", human, "--predecessor", "del_x", "--json"},
		{"chat", "clear-queue", "--recipient", human, "--yes", "--json"},
		{"chat", "inbox", "--at-or-before", "1", "--json"},
		{"chat", "acknowledge", "17", "--json"},
	} {
		rejected := harness.command(project, nil, command...)
		var rejectedStdout, rejectedStderr bytes.Buffer
		rejected.Stdout, rejected.Stderr = &rejectedStdout, &rejectedStderr
		err := rejected.Run()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 2 || rejectedStdout.Len() != 0 || !json.Valid(rejectedStderr.Bytes()) {
			t.Fatalf("%v exit=%v stdout=%q stderr=%q", command, err, rejectedStdout.String(), rejectedStderr.String())
		}
	}

	// A second member's mailbox: the CLI's send lands unread for an agent,
	// whose own inbox lists it; its acknowledgment shows through chat show.
	ensureOutput := harness.mustRun(t, project, "server", "ensure", "--json")
	var runtimeStatus externalRuntimeStatus
	if err := json.Unmarshal([]byte(ensureOutput), &runtimeStatus); err != nil || runtimeStatus.SocketPath == "" {
		t.Fatalf("mailbox CLI runtime discovery=%q err=%v", ensureOutput, err)
	}
	client := newExternalAPIClient(runtimeStatus.SocketPath)
	agentRequest := `{"adapter_id":"fixture.local","adapter_version":"1","subject_namespace":"fixture","subject_value":"chat-cli-mailbox","display_name":"CLI mailbox agent"}`
	code, agentBody := client.joinAndBootstrap(t, agentRequest)
	var agent struct {
		SessionHandle string `json:"session_handle"`
		Member        struct {
			ID string `json:"id"`
		} `json:"member"`
	}
	if code != http.StatusCreated || json.Unmarshal(agentBody, &agent) != nil || agent.Member.ID == "" {
		t.Fatalf("mailbox CLI agent status=%d body=%s", code, agentBody)
	}
	agentSend := harness.mustRun(t, project, "chat", "send", "--channel", channel,
		"--to", agent.Member.ID, "--text", "mail from CLI", "--priority", "priority", "--json")
	toAgent := decodeCLISend(t, agentSend)
	if len(toAgent.Message.ReadState) != 1 || toAgent.Message.ReadState[0].MemberID != agent.Member.ID || toAgent.Message.ReadState[0].State != "unread" {
		t.Fatalf("agent send=%s", agentSend)
	}
	assertCLIOutputRedacted(t, agentSend)
	code, agentInbox := client.request(t, http.MethodGet, "/v1/members/"+agent.Member.ID+"/inbox", "", agent.SessionHandle, nil)
	if code != http.StatusOK || !bytes.Contains(agentInbox, []byte(toAgent.Message.ID)) || !bytes.Contains(agentInbox, []byte(`"unread_priority":1`)) {
		t.Fatalf("agent inbox=%d %s", code, agentInbox)
	}
	if state := cliReadState(t, harness.mustRun(t, project, "chat", "show", toAgent.Message.ID, "--json"), agent.Member.ID); state.State != "unread" {
		t.Fatalf("agent read state before acknowledge=%+v", state)
	}
	code, agentAck := client.request(t, http.MethodPost, "/v1/members/"+agent.Member.ID+"/inbox:acknowledge",
		fmt.Sprintf(`{"ids":[%q]}`, toAgent.Message.ID), agent.SessionHandle, map[string]string{"Teamup-Intent": "passive"})
	if code != http.StatusOK || !bytes.Contains(agentAck, []byte(`"state":"acknowledged"`)) {
		t.Fatalf("agent acknowledge=%d %s", code, agentAck)
	}
	if state := cliReadState(t, harness.mustRun(t, project, "chat", "show", toAgent.Message.ID, "--json"), agent.Member.ID); state.State != "acknowledged" || state.AcknowledgedAt == "" {
		t.Fatalf("agent read state after acknowledge=%+v", state)
	}
	code, _ = client.request(t, http.MethodDelete, "/v1/session", "", agent.SessionHandle, nil)
	if code != http.StatusNoContent {
		t.Fatalf("close mailbox CLI agent=%d", code)
	}

	badWatch := harness.command(project, nil, "chat", "watch", "--after", "9223372036854775807", "--json")
	var badWatchStdout, badWatchStderr bytes.Buffer
	badWatch.Stdout, badWatch.Stderr = &badWatchStdout, &badWatchStderr
	err = badWatch.Run()
	var runtimeExit *exec.ExitError
	if !errors.As(err, &runtimeExit) || runtimeExit.ExitCode() != 1 || badWatchStdout.Len() != 0 || !json.Valid(badWatchStderr.Bytes()) {
		t.Fatalf("bad watch exit=%v stdout=%q stderr=%q", err, badWatchStdout.String(), badWatchStderr.String())
	}
	assertCLIOutputRedacted(t, badWatchStderr.String())

	watch := harness.command(project, nil, "chat", "watch", "--after", fmt.Sprint(sent.Message.AcceptedSequence), "--json")
	stdout, err := watch.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var watchStderr bytes.Buffer
	watch.Stderr = &watchStderr
	if err := watch.Start(); err != nil {
		t.Fatal(err)
	}
	lines := make(chan string, 32)
	readErrors := make(chan error, 1)
	go func() {
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			lines <- scanner.Text()
		}
		readErrors <- scanner.Err()
		close(lines)
	}()
	firstSnapshot := waitForWatchEvent(t, lines, "live.snapshot", "")
	assertCLIOutputRedacted(t, firstSnapshot)

	harness.mustRun(t, project, "server", "down")
	// S1: the watch's reconnect is passive. It waits for a server and never
	// starts one, so the room stays down until the next use.
	time.Sleep(600 * time.Millisecond)
	if state := statusField(harness.mustRun(t, project, "server", "status"), "State"); state != "not_running" {
		t.Fatalf("a passive watch reconnect restarted the server: state=%s", state)
	}
	afterRestart := harness.mustRun(t, project, "chat", "send", "--channel", channels.Channels[0].ID,
		"--to", members.Members[0].ID, "--text", "after restart", "--json")
	var restartedSend struct {
		Message struct {
			ID string `json:"id"`
		} `json:"message"`
	}
	if err := json.Unmarshal([]byte(afterRestart), &restartedSend); err != nil {
		t.Fatal(err)
	}
	// The send started the server; the watch reattaches passively.
	secondSnapshot := waitForWatchEvent(t, lines, "live.snapshot", "")
	assertCLIOutputRedacted(t, secondSnapshot)
	durable := waitForWatchEvent(t, lines, "durable.event", restartedSend.Message.ID)
	assertCLIOutputRedacted(t, durable)

	if err := watch.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	if err := waitCommand(watch, 5*time.Second); err != nil {
		t.Fatalf("watch exit: %v stderr=%s", err, watchStderr.String())
	}
	select {
	case err := <-readErrors:
		if err != nil {
			t.Fatalf("watch stdout: %v", err)
		}
	default:
	}
	waitForState(t, harness, project, "not_running")
}

type cliReadStateEntry struct {
	MemberID       string `json:"member_id"`
	State          string `json:"state"`
	AcknowledgedAt string `json:"acknowledged_at"`
}

type cliSendResult struct {
	IdempotencyKey string `json:"idempotency_key"`
	Replayed       bool   `json:"idempotency_replayed"`
	Message        struct {
		ID               string              `json:"id"`
		AcceptedSequence int64               `json:"accepted_sequence"`
		ReadState        []cliReadStateEntry `json:"read_state"`
	} `json:"message"`
}

func decodeCLISend(t *testing.T, output string) cliSendResult {
	t.Helper()
	var result cliSendResult
	if err := json.Unmarshal([]byte(output), &result); err != nil {
		t.Fatalf("send output=%q err=%v", output, err)
	}
	return result
}

type cliInboxPage struct {
	Messages []struct {
		ID string `json:"id"`
	} `json:"messages"`
	Notices           []json.RawMessage `json:"notices"`
	HasMore           bool              `json:"has_more"`
	NextAfterSequence int64             `json:"next_after_sequence"`
	UnreadTotal       int64             `json:"unread_total"`
}

func decodeCLIInbox(t *testing.T, output string) cliInboxPage {
	t.Helper()
	var page cliInboxPage
	if err := json.Unmarshal([]byte(output), &page); err != nil {
		t.Fatalf("inbox output=%q err=%v", output, err)
	}
	return page
}

// cliReadState is one recipient's read state from chat show --json.
func cliReadState(t *testing.T, output, memberID string) cliReadStateEntry {
	t.Helper()
	var message struct {
		ReadState []cliReadStateEntry `json:"read_state"`
	}
	if err := json.Unmarshal([]byte(output), &message); err != nil {
		t.Fatalf("show output=%q err=%v", output, err)
	}
	for _, entry := range message.ReadState {
		if entry.MemberID == memberID {
			return entry
		}
	}
	t.Fatalf("show output has no read state for %s: %s", memberID, output)
	return cliReadStateEntry{}
}

func waitForWatchEvent(t *testing.T, lines <-chan string, event, contains string) string {
	t.Helper()
	timer := time.NewTimer(8 * time.Second)
	defer timer.Stop()
	for {
		select {
		case line, ok := <-lines:
			if !ok {
				t.Fatal("watch stdout closed before expected event")
			}
			var value struct {
				Event string          `json:"event"`
				Data  json.RawMessage `json:"data"`
			}
			if err := json.Unmarshal([]byte(line), &value); err != nil {
				t.Fatalf("invalid watch NDJSON %q: %v", line, err)
			}
			if value.Event == event && (contains == "" || bytes.Contains(value.Data, []byte(contains))) {
				return line
			}
		case <-timer.C:
			t.Fatalf("timed out waiting for watch event %s containing %q", event, contains)
		}
	}
}

func assertCLIOutputRedacted(t *testing.T, output string) {
	t.Helper()
	for _, forbidden := range []string{"session_handle", "TeamupSession", "server.sock", "/tmp/", `"session_id"`, "subject_value"} {
		if strings.Contains(output, forbidden) {
			t.Fatalf("CLI output leaked %q: %s", forbidden, output)
		}
	}
}

func waitCommand(command *exec.Cmd, timeout time.Duration) error {
	done := make(chan error, 1)
	go func() { done <- command.Wait() }()
	select {
	case err := <-done:
		return err
	case <-time.After(timeout):
		_ = command.Process.Kill()
		return errors.New("command did not exit before timeout")
	}
}
