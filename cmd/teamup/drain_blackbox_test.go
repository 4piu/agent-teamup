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
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/project"
)

type externalExecutingDelivery struct {
	project, operator, agentHandle, deliveryID string
	status                                     externalRuntimeStatus
	client                                     *externalAPIClient
}

func newExternalExecutingDelivery(t *testing.T, harness *runtimeHarness, name string, environment []string) externalExecutingDelivery {
	t.Helper()
	projectPath := harness.newProject(t, name)
	output, err := harness.run(projectPath, environment, "server", "up", "-d")
	if err != nil {
		t.Fatalf("start drain fixture: %v\n%s", err, output)
	}
	t.Cleanup(func() { _, _ = harness.run(projectPath, nil, "server", "down", "--force") })
	status := externalStatus(t, harness, projectPath)
	client := newExternalAPIClient(status.SocketPath)
	operator, _ := externalOperator(t, client, true)
	code, channelsBody := client.request(t, http.MethodGet, "/v1/channels", "", operator, nil)
	var channels struct {
		Channels []struct {
			ID string `json:"id"`
		} `json:"channels"`
	}
	if code != http.StatusOK || json.Unmarshal(channelsBody, &channels) != nil || len(channels.Channels) != 1 {
		t.Fatalf("drain channels status=%d body=%s", code, channelsBody)
	}
	agentRequest := fmt.Sprintf(`{"adapter_id":"fixture.local","adapter_version":"1","subject_namespace":"fixture","subject_value":%q,"display_name":"Drain worker"}`, name)
	code, agentBody := client.request(t, http.MethodPost, "/v1/sessions/agent", agentRequest, "", nil)
	var agent struct {
		SessionHandle string `json:"session_handle"`
		Member        struct {
			ID string `json:"id"`
		} `json:"member"`
	}
	if code != http.StatusCreated || json.Unmarshal(agentBody, &agent) != nil || agent.Member.ID == "" {
		t.Fatalf("drain agent status=%d body=%s", code, agentBody)
	}
	statusBody := fmt.Sprintf(`{"methods":[{"method_id":"fixture/queue","contract_version":1,"display_label":"Fixture queue","arguments_schema":{"type":"object","additionalProperties":false},"maximum_arguments_bytes":1024,"success_boundary":"The fixture proves the boundary."}],"availability":{"state":"available","evidence_at":%q},"work_state":"idle"}`,
		time.Now().UTC().Format(time.RFC3339Nano))
	code, body := client.request(t, http.MethodPut, "/v1/session/agent-status", statusBody, agent.SessionHandle, nil)
	if code != http.StatusOK {
		t.Fatalf("drain status publication=%d body=%s", code, body)
	}
	messageBody := fmt.Sprintf(`{"channel_id":%q,"recipient_member_ids":[%q],"importance":"normal","content":{"format":"text/plain","text":"drain effect"},"agent_delivery":{"method_id":"fixture/queue","contract_version":1,"arguments":{}}}`,
		channels.Channels[0].ID, agent.Member.ID)
	code, admissionBody := client.request(t, http.MethodPost, "/v1/messages", messageBody, operator,
		map[string]string{"Idempotency-Key": "drain-" + name})
	var admission struct {
		Initial []struct {
			ID string `json:"id"`
		} `json:"initial_deliveries"`
	}
	if code != http.StatusCreated || json.Unmarshal(admissionBody, &admission) != nil || len(admission.Initial) != 1 {
		t.Fatalf("drain admission status=%d body=%s", code, admissionBody)
	}
	deliveryID := admission.Initial[0].ID
	code, body = client.request(t, http.MethodPost, "/v1/deliveries/"+deliveryID+":start",
		`{"expected_revision":1}`, agent.SessionHandle, nil)
	if code != http.StatusOK || !bytes.Contains(body, []byte(`"disposition":"execute"`)) {
		t.Fatalf("drain start status=%d body=%s", code, body)
	}
	return externalExecutingDelivery{project: projectPath, operator: operator,
		agentHandle: agent.SessionHandle, deliveryID: deliveryID, status: status, client: client}
}

func waitForExternalDrainGate(t *testing.T, fixture externalExecutingDelivery) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		code, body := fixture.client.request(t, http.MethodPost, "/v1/session:heartbeat", "", fixture.agentHandle, nil)
		if code == http.StatusServiceUnavailable && bytes.Contains(body, []byte(`"server_stopping"`)) {
			return
		}
		if code != http.StatusOK {
			t.Fatalf("wait drain heartbeat status=%d body=%s", code, body)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("repository drain gate did not become externally visible")
}

func waitCommandExit(t *testing.T, command *exec.Cmd, maximum time.Duration) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- command.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("command exit: %v", err)
		}
	case <-time.After(maximum):
		_ = command.Process.Kill()
		t.Fatalf("command exceeded %s", maximum)
	}
}

func assertRuntimeFilesGone(t *testing.T, fixture externalExecutingDelivery) {
	t.Helper()
	selected, err := project.Discover(t.Context(), fixture.project)
	if err != nil {
		t.Fatal(err)
	}
	paths, err := localruntime.ResolvePaths(selected.Root, selected.Binding.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	waitForAbsent(t, paths.SocketPath)
	waitForAbsent(t, paths.DescriptorPath)
}

func restartedDelivery(t *testing.T, harness *runtimeHarness, fixture externalExecutingDelivery) map[string]any {
	t.Helper()
	harness.mustRun(t, fixture.project, "server", "up", "-d")
	status := externalStatus(t, harness, fixture.project)
	client := newExternalAPIClient(status.SocketPath)
	operator, _ := externalOperator(t, client, true)
	code, body := client.request(t, http.MethodGet, "/v1/deliveries/"+fixture.deliveryID, "", operator, nil)
	if code != http.StatusOK {
		t.Fatalf("read restarted delivery status=%d body=%s", code, body)
	}
	var value map[string]any
	if err := json.Unmarshal(body, &value); err != nil {
		t.Fatal(err)
	}
	return value
}

func TestDeliveryDrainExternalBlackBox(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping process drain fixture in short mode")
	}
	harness := newRuntimeHarness(t)

	t.Run("finish wakes drain and closes SSE", func(t *testing.T) {
		fixture := newExternalExecutingDelivery(t, harness, "drain-finish",
			[]string{"TEAMUP_TEST_EFFECT_DRAIN=2s", "TEAMUP_TEST_SHUTDOWN_BUDGET=3s"})
		code, snapshotBody := fixture.client.request(t, http.MethodGet, "/v1/snapshot", "", fixture.operator, nil)
		var snapshot struct {
			Through int64 `json:"through_sequence"`
		}
		if code != http.StatusOK || json.Unmarshal(snapshotBody, &snapshot) != nil {
			t.Fatalf("drain snapshot status=%d body=%s", code, snapshotBody)
		}
		request, err := http.NewRequest(http.MethodGet,
			fmt.Sprintf("http://teamup.local/v1/events?after_sequence=%d", snapshot.Through), nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "TeamupSession "+fixture.operator)
		request.Header.Set("Accept", "text/event-stream")
		stream, err := fixture.client.http.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		if initial := externalReadSSE(t, bufio.NewReader(stream.Body)); !bytes.Contains([]byte(initial), []byte("event: live.snapshot")) {
			t.Fatalf("initial drain stream=%q", initial)
		}
		streamDone := make(chan error, 1)
		go func() { _, copyErr := io.Copy(io.Discard, stream.Body); streamDone <- copyErr }()

		down := harness.command(fixture.project, nil, "server", "down")
		if err := down.Start(); err != nil {
			t.Fatal(err)
		}
		waitForExternalDrainGate(t, fixture)
		code, body := fixture.client.request(t, http.MethodPost, "/control/shutdown", "", "", nil)
		if code != http.StatusOK || !bytes.Contains(body, []byte(`"state":"stopping"`)) {
			t.Fatalf("idempotent second shutdown source status=%d body=%s", code, body)
		}
		code, _ = fixture.client.request(t, http.MethodPost, "/control/manual-hold", "", "", nil)
		if code != http.StatusServiceUnavailable {
			t.Fatalf("manual hold during drain status=%d", code)
		}
		code, body = fixture.client.request(t, http.MethodPost, "/v1/deliveries/"+fixture.deliveryID+":finish",
			`{"expected_revision":2,"outcome":"succeeded","code":"done","summary":"The external effect completed during drain."}`,
			fixture.agentHandle, nil)
		if code != http.StatusOK || !bytes.Contains(body, []byte(`"state":"succeeded"`)) {
			t.Fatalf("external drain finish status=%d body=%s", code, body)
		}
		waitCommandExit(t, down, 3*time.Second)
		select {
		case <-streamDone:
		case <-time.After(time.Second):
			t.Fatal("SSE stream remained registered after shutdown")
		}
		_ = stream.Body.Close()
		assertRuntimeFilesGone(t, fixture)
		got := restartedDelivery(t, harness, fixture)
		if got["state"] != "succeeded" || got["terminal_code"] != "done" {
			t.Fatalf("post-drain finished delivery=%#v", got)
		}
	})

	t.Run("force begins graceful deadline transition", func(t *testing.T) {
		fixture := newExternalExecutingDelivery(t, harness, "drain-force",
			[]string{"TEAMUP_TEST_EFFECT_DRAIN=120ms", "TEAMUP_TEST_SHUTDOWN_BUDGET=700ms"})
		started := time.Now()
		output, err := harness.run(fixture.project, nil, "server", "down", "--force")
		if err != nil {
			t.Fatalf("force drain: %v\n%s", err, output)
		}
		if elapsed := time.Since(started); elapsed > 2*time.Second {
			t.Fatalf("force drain exceeded child budget envelope: %s", elapsed)
		}
		assertRuntimeFilesGone(t, fixture)
		got := restartedDelivery(t, harness, fixture)
		if got["state"] != "outcome_unknown" || got["terminal_code"] != "server_shutdown" {
			t.Fatalf("force drain delivery=%#v", got)
		}
	})

	t.Run("signal drains and startup reconciles hard crash", func(t *testing.T) {
		signalFixture := newExternalExecutingDelivery(t, harness, "drain-signal",
			[]string{"TEAMUP_TEST_EFFECT_DRAIN=80ms", "TEAMUP_TEST_SHUTDOWN_BUDGET=600ms"})
		process, err := os.FindProcess(signalFixture.status.PID)
		if err != nil || process.Signal(os.Interrupt) != nil {
			t.Fatalf("signal child: %v", err)
		}
		waitForProcessExit(t, signalFixture.status.PID)
		assertRuntimeFilesGone(t, signalFixture)
		got := restartedDelivery(t, harness, signalFixture)
		if got["state"] != "outcome_unknown" || got["terminal_code"] != "server_shutdown" {
			t.Fatalf("signal drain delivery=%#v", got)
		}

		crashFixture := newExternalExecutingDelivery(t, harness, "drain-crash", nil)
		if err := processSignalKill(crashFixture.status.PID); err != nil {
			t.Fatal(err)
		}
		waitForProcessExit(t, crashFixture.status.PID)
		got = restartedDelivery(t, harness, crashFixture)
		if got["state"] != "outcome_unknown" || got["terminal_code"] != "server_restart" {
			t.Fatalf("startup-reconciled delivery=%#v", got)
		}
	})
}

func processSignalKill(pid int) error {
	process, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return process.Kill()
}
