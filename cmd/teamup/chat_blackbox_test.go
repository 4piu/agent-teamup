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

	membersOutput := harness.mustRun(t, project, "chat", "members", "--json")
	var members struct {
		Members []struct {
			ID string `json:"id"`
		} `json:"members"`
	}
	if err := json.Unmarshal([]byte(membersOutput), &members); err != nil || len(members.Members) != 1 {
		t.Fatalf("members output=%q err=%v", membersOutput, err)
	}
	assertCLIOutputRedacted(t, membersOutput)

	channelsOutput := harness.mustRun(t, project, "chat", "channels", "--json")
	var channels struct {
		Channels []struct {
			ID string `json:"id"`
		} `json:"channels"`
	}
	if err := json.Unmarshal([]byte(channelsOutput), &channels); err != nil || len(channels.Channels) != 1 {
		t.Fatalf("channels output=%q err=%v", channelsOutput, err)
	}

	sendOutput := harness.mustRun(t, project, "chat", "send", "--channel", channels.Channels[0].ID,
		"--to", members.Members[0].ID, "--text", "first CLI message", "--json")
	var sent struct {
		IdempotencyKey string `json:"idempotency_key"`
		Message        struct {
			ID               string `json:"id"`
			AcceptedSequence int64  `json:"accepted_sequence"`
		} `json:"message"`
	}
	if err := json.Unmarshal([]byte(sendOutput), &sent); err != nil || sent.IdempotencyKey == "" || sent.Message.ID == "" {
		t.Fatalf("send output=%q err=%v", sendOutput, err)
	}
	assertCLIOutputRedacted(t, sendOutput)

	for _, command := range [][]string{
		{"chat", "snapshot", "--json"},
		{"chat", "history", "--limit", "1", "--json"},
		{"chat", "history", "--at-or-before", fmt.Sprint(sent.Message.AcceptedSequence), "--json"},
		{"chat", "inbox", "--limit", "1", "--json"},
		{"chat", "show", sent.Message.ID, "--json"},
		{"chat", "acknowledge", sent.Message.ID, "--json"},
	} {
		output := harness.mustRun(t, project, command...)
		if !json.Valid([]byte(output)) {
			t.Fatalf("%v did not emit one JSON object: %q", command, output)
		}
		assertCLIOutputRedacted(t, output)
	}

	stdinCommand := harness.command(project, nil, "chat", "send", "--channel", channels.Channels[0].ID,
		"--to", members.Members[0].ID, "--text-file", "-", "--idempotency-key", "stdin-fixed-key", "--json")
	stdinCommand.Stdin = strings.NewReader("message from stdin")
	stdinOutput, err := stdinCommand.CombinedOutput()
	if err != nil || !bytes.Contains(stdinOutput, []byte(`"idempotency_key":"stdin-fixed-key"`)) {
		t.Fatalf("stdin send err=%v output=%s", err, stdinOutput)
	}

	ensureOutput := harness.mustRun(t, project, "server", "ensure", "--json")
	var runtimeStatus externalRuntimeStatus
	if err := json.Unmarshal([]byte(ensureOutput), &runtimeStatus); err != nil || runtimeStatus.SocketPath == "" {
		t.Fatalf("delivery CLI runtime discovery=%q err=%v", ensureOutput, err)
	}
	client := newExternalAPIClient(runtimeStatus.SocketPath)
	agentRequest := `{"adapter_id":"fixture.local","adapter_version":"1","subject_namespace":"fixture","subject_value":"chat-cli-delivery","display_name":"CLI delivery agent"}`
	code, agentBody := client.request(t, http.MethodPost, "/v1/sessions/agent", agentRequest, "", nil)
	var agent struct {
		SessionHandle string `json:"session_handle"`
		Member        struct {
			ID string `json:"id"`
		} `json:"member"`
	}
	if code != http.StatusCreated || json.Unmarshal(agentBody, &agent) != nil || agent.Member.ID == "" {
		t.Fatalf("delivery CLI agent status=%d body=%s", code, agentBody)
	}
	statusBody := fmt.Sprintf(`{"methods":[{"method_id":"fixture/queue","contract_version":1,"display_label":"Fixture queue","arguments_schema":{"type":"object","required":["value"],"properties":{"value":{"type":"integer"}},"additionalProperties":false},"maximum_arguments_bytes":1024,"success_boundary":"The fixture proves its boundary."}],"availability":{"state":"available","evidence_at":%q},"work_state":"idle"}`,
		time.Now().UTC().Format(time.RFC3339Nano))
	code, published := client.request(t, http.MethodPut, "/v1/session/agent-status", statusBody, agent.SessionHandle, nil)
	if code != http.StatusOK {
		t.Fatalf("delivery CLI status publication=%d body=%s", code, published)
	}
	deliverySend := harness.mustRun(t, project, "chat", "send", "--channel", channels.Channels[0].ID,
		"--to", agent.Member.ID, "--text", "delivery from CLI", "--delivery-method", "fixture/queue",
		"--contract-version", "1", "--delivery-arguments", `{"value":9223372036854775807}`, "--json")
	var deliveryAdmission struct {
		Message struct {
			ID string `json:"id"`
		} `json:"message"`
		InitialDeliveries []struct {
			ID string `json:"id"`
		} `json:"initial_deliveries"`
	}
	if err := json.Unmarshal([]byte(deliverySend), &deliveryAdmission); err != nil ||
		len(deliveryAdmission.InitialDeliveries) != 1 || deliveryAdmission.InitialDeliveries[0].ID == "" {
		t.Fatalf("delivery CLI send=%q err=%v", deliverySend, err)
	}
	assertCLIOutputRedacted(t, deliverySend)
	deliveryID := deliveryAdmission.InitialDeliveries[0].ID
	listedDeliveries := harness.mustRun(t, project, "chat", "deliveries", "--message", deliveryAdmission.Message.ID,
		"--recipient", agent.Member.ID, "--state", "pending", "--after-creation", "0", "--limit", "1", "--json")
	if !bytes.Contains([]byte(listedDeliveries), []byte(deliveryID)) {
		t.Fatalf("delivery CLI list=%s", listedDeliveries)
	}
	shownDelivery := harness.mustRun(t, project, "chat", "delivery", deliveryID, "--json")
	if !bytes.Contains([]byte(shownDelivery), []byte(`"state":"pending"`)) {
		t.Fatalf("delivery CLI show=%s", shownDelivery)
	}
	code, startedDelivery := client.request(t, http.MethodPost, "/v1/deliveries/"+deliveryID+":start",
		`{"expected_revision":1}`, agent.SessionHandle, nil)
	if code != http.StatusOK || !bytes.Contains(startedDelivery, []byte(`"disposition":"execute"`)) {
		t.Fatalf("delivery CLI predecessor start=%d body=%s", code, startedDelivery)
	}
	code, failedDelivery := client.request(t, http.MethodPost, "/v1/deliveries/"+deliveryID+":finish",
		`{"expected_revision":2,"outcome":"failed","code":"no_effect","summary":"The fixture proved no effect."}`,
		agent.SessionHandle, nil)
	if code != http.StatusOK || !bytes.Contains(failedDelivery, []byte(`"state":"failed"`)) {
		t.Fatalf("delivery CLI predecessor finish=%d body=%s", code, failedDelivery)
	}
	redelivered := harness.mustRun(t, project, "chat", "redeliver", deliveryAdmission.Message.ID,
		"--recipient", agent.Member.ID, "--predecessor", deliveryID, "--delivery-method", "fixture/queue",
		"--contract-version", "1", "--delivery-arguments", `{"value":2}`, "--json")
	if !bytes.Contains([]byte(redelivered), []byte(`"state":"pending"`)) ||
		!bytes.Contains([]byte(redelivered), []byte(`"idempotency_key":"cli-`)) {
		t.Fatalf("delivery CLI redeliver=%s", redelivered)
	}
	assertCLIOutputRedacted(t, redelivered)
	code, _ = client.request(t, http.MethodDelete, "/v1/session", "", agent.SessionHandle, nil)
	if code != http.StatusNoContent {
		t.Fatalf("close delivery CLI agent=%d", code)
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
	secondSnapshot := waitForWatchEvent(t, lines, "live.snapshot", "")
	assertCLIOutputRedacted(t, secondSnapshot)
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
