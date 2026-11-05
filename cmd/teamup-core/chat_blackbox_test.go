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
		len(sent.Message.ReadState) != 1 || sent.Message.ReadState[0].MemberID != human || sent.Message.ReadState[0].SeenAt != nil ||
		strings.Contains(sendOutput, "recipient_results") {
		t.Fatalf("send was not an admission with one unread entry: %s", sendOutput)
	}
	assertCLIOutputRedacted(t, sendOutput)

	// Text output reports the admission and read state, never receipts.
	textSend := harness.mustRun(t, project, "chat", "send", "--channel", channel, "--to", human, "--text", "second CLI message")
	if !strings.HasPrefix(textSend, "Sent msg_") || !strings.Contains(textSend, "  "+human+": not seen\n") {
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
	if len(first.Messages) != 1 || first.Messages[0].ID != sent.Message.ID || !first.HasMore || first.UnseenTotal != 2 ||
		first.NextAfterSequence != sent.Message.AcceptedSequence {
		t.Fatalf("first inbox page=%+v", first)
	}
	second := decodeCLIInbox(t, harness.mustRun(t, project, "chat", "inbox", "--after", fmt.Sprint(first.NextAfterSequence), "--json"))
	if len(second.Messages) != 1 || second.Messages[0].ID == sent.Message.ID || second.HasMore {
		t.Fatalf("second inbox page=%+v", second)
	}
	textInbox := harness.mustRun(t, project, "chat", "inbox", "--limit", "1")
	if !strings.Contains(textInbox, sent.Message.ID) || !strings.Contains(textInbox, "first CLI message") ||
		!strings.Contains(textInbox, "Unseen: 2 (0 urgent)") || !strings.Contains(textInbox, fmt.Sprintf("More unseen messages follow: teamup chat inbox --after %d", sent.Message.AcceptedSequence)) {
		t.Fatalf("text inbox=%q", textInbox)
	}
	// Reading never marks a message seen.
	if state := cliReadState(t, harness.mustRun(t, project, "chat", "show", sent.Message.ID, "--json"), human); state.SeenAt != nil {
		t.Fatalf("an inbox read marked the message seen: %+v", state)
	}

	seenOutput := harness.mustRun(t, project, "chat", "seen", sent.Message.ID, "--json")
	var seen struct {
		Items []struct {
			ID     string `json:"id"`
			State  string `json:"state"`
			SeenAt string `json:"seen_at"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(seenOutput), &seen); err != nil || len(seen.Items) != 1 || seen.Items[0].ID != sent.Message.ID ||
		seen.Items[0].State != "seen" || seen.Items[0].SeenAt == "" {
		t.Fatalf("seen=%s err=%v", seenOutput, err)
	}
	assertCLIOutputRedacted(t, seenOutput)
	shown := cliReadState(t, harness.mustRun(t, project, "chat", "show", sent.Message.ID, "--json"), human)
	if shown.SeenAt == nil || *shown.SeenAt != seen.Items[0].SeenAt {
		t.Fatalf("show after seen=%+v", shown)
	}
	textShow := harness.mustRun(t, project, "chat", "show", sent.Message.ID)
	if !strings.Contains(textShow, "  "+human+": seen at "+seen.Items[0].SeenAt) {
		t.Fatalf("text show=%q", textShow)
	}
	// A repeat keeps the first time; an unknown ID is reported, not fatal.
	const unknownMessageID = "msg_k9pztcj956za2r5krxyrda3skw"
	repeat := harness.mustRun(t, project, "chat", "seen", sent.Message.ID, unknownMessageID)
	if !strings.Contains(repeat, sent.Message.ID+": seen at "+seen.Items[0].SeenAt) || !strings.Contains(repeat, unknownMessageID+": not found in your mailbox") {
		t.Fatalf("repeat seen=%q", repeat)
	}
	remaining := decodeCLIInbox(t, harness.mustRun(t, project, "chat", "inbox", "--json"))
	if remaining.UnseenTotal != 1 || len(remaining.Messages) != 1 || remaining.Messages[0].ID == sent.Message.ID {
		t.Fatalf("inbox after seen=%+v", remaining)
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
		{"chat", "inbox", "--summary", "--json"},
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

	// A second member's mailbox: the CLI's send lands unseen for an agent,
	// whose own inbox lists it; its Seen mark shows through chat show.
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
		"--to", agent.Member.ID, "--text", "mail from CLI", "--priority", "urgent", "--json")
	toAgent := decodeCLISend(t, agentSend)
	if len(toAgent.Message.ReadState) != 1 || toAgent.Message.ReadState[0].MemberID != agent.Member.ID || toAgent.Message.ReadState[0].SeenAt != nil {
		t.Fatalf("agent send=%s", agentSend)
	}
	assertCLIOutputRedacted(t, agentSend)
	code, agentInbox := client.request(t, http.MethodGet, "/v1/members/"+agent.Member.ID+"/inbox", "", agent.SessionHandle, nil)
	if code != http.StatusOK || !bytes.Contains(agentInbox, []byte(toAgent.Message.ID)) || !bytes.Contains(agentInbox, []byte(`"unseen_urgent":1`)) {
		t.Fatalf("agent inbox=%d %s", code, agentInbox)
	}
	if state := cliReadState(t, harness.mustRun(t, project, "chat", "show", toAgent.Message.ID, "--json"), agent.Member.ID); state.SeenAt != nil {
		t.Fatalf("agent read state before seen=%+v", state)
	}
	code, agentSeen := client.request(t, http.MethodPost, "/v1/members/"+agent.Member.ID+"/inbox:seen",
		fmt.Sprintf(`{"ids":[%q]}`, toAgent.Message.ID), agent.SessionHandle, map[string]string{"Teamup-Intent": "passive"})
	if code != http.StatusOK || !bytes.Contains(agentSeen, []byte(`"state":"seen"`)) {
		t.Fatalf("agent seen=%d %s", code, agentSeen)
	}
	if state := cliReadState(t, harness.mustRun(t, project, "chat", "show", toAgent.Message.ID, "--json"), agent.Member.ID); state.SeenAt == nil {
		t.Fatalf("agent read state after seen=%+v", state)
	}
	code, _ = client.request(t, http.MethodDelete, "/v1/session", "", agent.SessionHandle, nil)
	if code != http.StatusNoContent {
		t.Fatalf("close mailbox CLI agent=%d", code)
	}

	// P3 resets a future cursor to the current watermark. Observe one frame
	// and stop this owned scratch watch; a reset is not a CLI usage failure.
	var watermark struct {
		Through int64 `json:"through_sequence"`
	}
	if err := json.Unmarshal([]byte(harness.mustRun(t, project, "chat", "snapshot", "--json")), &watermark); err != nil {
		t.Fatal(err)
	}
	resetWatch := harness.command(project, nil, "chat", "watch", "--after", "9223372036854775807", "--json")
	resetOut, err := resetWatch.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var resetErr bytes.Buffer
	resetWatch.Stderr = &resetErr
	if err := resetWatch.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resetWatch.Process.Kill() }()
	resetLine := make(chan string, 1)
	go func() {
		scanner := bufio.NewScanner(resetOut)
		if scanner.Scan() {
			resetLine <- scanner.Text()
		} else {
			resetLine <- ""
		}
	}()
	var firstReset string
	select {
	case firstReset = <-resetLine:
	case <-time.After(8 * time.Second):
		t.Fatal("future-cursor reset timed out")
	}
	var reset struct {
		Event string `json:"event"`
		Data  struct {
			Reset  bool  `json:"cursor_reset"`
			Cursor int64 `json:"cursor"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(firstReset), &reset); err != nil || reset.Event != "live.snapshot" || !reset.Data.Reset || reset.Data.Cursor != watermark.Through {
		t.Fatalf("future cursor reset=%q watermark=%d err=%v", firstReset, watermark.Through, err)
	}
	assertCLIOutputRedacted(t, firstReset)
	if err := resetWatch.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	if err := waitCommand(resetWatch, 5*time.Second); err != nil {
		t.Fatalf("reset watch exit: %v stderr=%s", err, resetErr.String())
	}

	// The known interval contains two newly admitted messages, with no other
	// writes. Replay must preserve both published sequences before going live.
	replayFirst := decodeCLISend(t, harness.mustRun(t, project, "chat", "send", "--channel", channel, "--to", human, "--text", "cursor replay first", "--json"))
	replayLast := decodeCLISend(t, harness.mustRun(t, project, "chat", "send", "--channel", channel, "--to", human, "--text", "cursor replay last", "--json"))
	watch := harness.command(project, nil, "chat", "watch", "--after", fmt.Sprint(watermark.Through), "--json")
	stdout, err := watch.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var watchStderr bytes.Buffer
	watch.Stderr = &watchStderr
	if err := watch.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if watch.ProcessState == nil {
			_ = watch.Process.Kill()
			_ = watch.Wait()
		}
	})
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
	lastSequence := watermark.Through
	snapshots, streams, sawDurable := 0, 1, false
	expectDurables := func(want ...cliSendResult) {
		t.Helper()
		for _, expected := range want {
			deadline := time.NewTimer(8 * time.Second)
			matched := false
			for !matched {
				select {
				case line, ok := <-lines:
					if !ok {
						t.Fatal("watch closed before durable catch-up")
					}
					assertCLIOutputRedacted(t, line)
					var frame struct {
						Event string `json:"event"`
						ID    string `json:"id"`
						Data  struct {
							Sequence int64  `json:"sequence"`
							Type     string `json:"event_type"`
							Resource string `json:"resource_id"`
						} `json:"data"`
					}
					if err := json.Unmarshal([]byte(line), &frame); err != nil {
						t.Fatal(err)
					}
					if frame.Event == "live.snapshot" {
						// LIVEFIRST L-2: a stream starts with one live.snapshot; for a valid
						// cursor it is not a reset and carries no cursor.
						var snapshot struct {
							Data map[string]json.RawMessage `json:"data"`
						}
						if err := json.Unmarshal([]byte(line), &snapshot); err != nil {
							t.Fatal(err)
						}
						_, hasCursor := snapshot.Data["cursor"]
						snapshots++
						if snapshots != streams || sawDurable || string(snapshot.Data["cursor_reset"]) != "false" || hasCursor {
							t.Fatalf("valid cursor unexpectedly reset (want exactly one non-reset live.snapshot before the replay): %s", line)
						}
						continue
					}
					if frame.Event != "durable.event" {
						continue
					}
					sawDurable = true
					if frame.Data.Sequence <= lastSequence || frame.Data.Sequence != expected.Message.AcceptedSequence || frame.ID != fmt.Sprint(frame.Data.Sequence) || frame.Data.Type != "message.accepted" || frame.Data.Resource != expected.Message.ID {
						t.Fatalf("replay gap, duplicate or order violation: previous=%d want=%+v frame=%s", lastSequence, expected.Message, line)
					}
					lastSequence, matched = frame.Data.Sequence, true
				case <-deadline.C:
					t.Fatal("durable replay/live catch-up timed out")
				}
			}
			deadline.Stop()
		}
	}
	expectDurables(replayFirst, replayLast)
	if snapshots != 1 {
		t.Fatalf("a valid-cursor stream must start with exactly one live.snapshot (LIVEFIRST L-2), got %d", snapshots)
	}
	live := decodeCLISend(t, harness.mustRun(t, project, "chat", "send", "--channel", channel, "--to", human, "--text", "cursor live boundary", "--json"))
	expectDurables(live)

	harness.mustRun(t, project, "server", "down")
	// S1: the watch's reconnect is passive. It waits for a server and never
	// starts one, so the room stays down until the next use.
	time.Sleep(600 * time.Millisecond)
	if state := statusField(harness.mustRun(t, project, "server", "status"), "State"); state != "not_running" {
		t.Fatalf("a passive watch reconnect restarted the server: state=%s", state)
	}
	afterRestart := decodeCLISend(t, harness.mustRun(t, project, "chat", "send", "--channel", channel,
		"--to", human, "--text", "after restart first", "--json"))
	lastRestart := decodeCLISend(t, harness.mustRun(t, project, "chat", "send", "--channel", channel,
		"--to", human, "--text", "after restart last", "--json"))
	// The send started the server; the watch resumes after its last published
	// sequence, with no reset or duplicate. A further send checks live again.
	// The resumed stream starts with its own non-reset live.snapshot (L-2).
	streams, sawDurable = 2, false
	expectDurables(afterRestart, lastRestart)
	if snapshots != 2 {
		t.Fatalf("the resumed stream must start with exactly one live.snapshot (LIVEFIRST L-2), %d in all", snapshots)
	}
	resumedLive := decodeCLISend(t, harness.mustRun(t, project, "chat", "send", "--channel", channel,
		"--to", human, "--text", "live after reconnect", "--json"))
	expectDurables(resumedLive)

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
	MemberID   string  `json:"member_id"`
	SeenAt     *string `json:"seen_at"`
	ReplyState *string `json:"reply_state"`
	RepliedAt  *string `json:"replied_at"`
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
	HasMore           bool  `json:"has_more"`
	NextAfterSequence int64 `json:"next_after_sequence"`
	UnseenTotal       int64 `json:"unseen_total"`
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
