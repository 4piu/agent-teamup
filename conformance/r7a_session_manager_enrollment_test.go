//go:build linux

package conformance

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestR7ASessionManagerEnrollsExactExistingConversation(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping session-manager enrollment process conformance in short mode")
	}
	harness := newConformanceHarness(t)
	pluginDirectory := filepath.Join(harness.root, "session-manager-enrollment-plugin")
	fixtureBin := filepath.Join(harness.root, "enrollment-bin")
	for _, directory := range []string{pluginDirectory, fixtureBin} {
		if err := os.Mkdir(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	managerBinary := filepath.Join(pluginDirectory, "teamup-session-manager")
	fakeCodex := filepath.Join(fixtureBin, "codex")
	buildBinary(t, filepath.Join("..", "plugins", "session-manager"), managerBinary, "./cmd/teamup-session-manager")
	buildBinary(t, "fixture-codex-app-server", fakeCodex, ".")
	manifest, err := os.ReadFile(filepath.Join("..", "plugins", "session-manager", "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(pluginDirectory, "manifest.json")
	if err = os.WriteFile(manifestPath, manifest, 0o600); err != nil {
		t.Fatal(err)
	}

	codexHome := filepath.Join(harness.root, "enrollment-codex-home")
	managerState := filepath.Join(harness.root, "enrollment-manager-state")
	for _, directory := range []string{codexHome, managerState} {
		if err = os.Mkdir(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	harness.env = replaceEnvironment(harness.env,
		"CODEX_HOME="+codexHome,
		"PATH="+fixtureBin+":"+os.Getenv("PATH"),
	)
	project := harness.project(t, "enrolled-codex")
	harness.run(t, project, "plugin", "select", manifestPath, "--json")
	harness.run(t, project, "connector", "codex", "install")

	// Keep a newer decoy in the same workspace. Enrollment must consume the
	// complete catalog and resume the exact hashed selection, not the newest
	// conversation or a replacement.
	targetThread := createExternalCodexConversation(t, fakeCodex, project, harness.env, "fixture-model", "medium", "target")
	decoyThread := createExternalCodexConversation(t, fakeCodex, project, harness.env, "fixture-model", "low", "decoy")
	if targetThread == decoyThread {
		t.Fatal("fixture reused a native conversation identity")
	}

	configPath := filepath.Join(pluginDirectory, "config.json")
	configDocument := map[string]any{
		"format_version": 1,
		"state_path":     filepath.Join(managerState, "state.sqlite3"),
		"profiles": map[string]any{"default": map[string]any{
			"adapter": configAdapterID, "supported_version": configCodexVersion,
			"workspace": project, "codex_binary": fakeCodex, "teamup_binary": harness.executableFor(project),
			"model": "fixture-model", "reasoning_effort": "low",
			"sandbox": "danger-full-access", "approval_policy": "never",
		}},
	}
	encodedConfig, err := json.Marshal(configDocument)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(configPath, encodedConfig, 0o600); err != nil {
		t.Fatal(err)
	}
	enabled := decodeObject(t, harness.run(t, project, "plugin", "enable", "teamup.session-manager",
		"--startup", "with-project", "--config", configPath, "--json"))
	plugin, _ := enabled["plugin"].(map[string]any)
	serviceID, _ := plugin["service_id"].(string)
	if serviceID == "" {
		t.Fatalf("enablement omitted service ID: %#v", enabled)
	}
	harness.run(t, project, "server", "down", "--force")
	harness.run(t, project, "server", "up", "-d")
	api := harness.api(t, project)
	waitServiceAvailability(t, api, api.operator(), serviceID, "ready")

	referenceCommand := exec.Command(managerBinary, "reference", "codex", targetThread)
	referenceCommand.Dir, referenceCommand.Env = project, harness.env
	referenceOutput, err := referenceCommand.CombinedOutput()
	if err != nil {
		t.Fatalf("derive public native reference: %v\n%s", err, referenceOutput)
	}
	reference := strings.TrimSpace(string(referenceOutput))
	if len(reference) != len("sha256:")+64 || !strings.HasPrefix(reference, "sha256:") || strings.Contains(reference, targetThread) {
		t.Fatalf("invalid public native reference %q", reference)
	}
	enrollInput, err := json.Marshal(map[string]any{"profile_id": "default", "native_conversation_ref": reference})
	if err != nil {
		t.Fatal(err)
	}
	enrollOutput, enrollErr := harness.runResult(project, "service", "invoke", serviceID, "worker.enroll",
		"--input", string(enrollInput), "--idempotency-key", "r7a-enroll-existing", "--yes", "--json")
	if enrollErr != nil {
		ledger, _ := os.ReadFile(filepath.Join(codexHome, "ledger.ndjson"))
		t.Fatalf("enroll existing conversation: %v\n%s\nfixture ledger:\n%s", enrollErr, enrollOutput, ledger)
	}
	if bytes.Contains(enrollOutput, []byte(targetThread)) || bytes.Contains(enrollOutput, []byte(decoyThread)) {
		t.Fatalf("worker.enroll public command leaked a raw native locator: %s", enrollOutput)
	}
	enrollEnvelope := decodeObject(t, enrollOutput)
	enrollCommand := serviceCommandDocument(t, enrollEnvelope)
	enrollResult := serviceResultDocument(t, enrollCommand)
	bindingID, _ := enrollResult["binding_id"].(string)
	memberID, _ := enrollResult["member_id"].(string)
	revision, revisionOK := numberAsInt64(enrollResult["revision"])
	requested, _ := enrollResult["requested_settings"].(map[string]any)
	effective, _ := enrollResult["effective_settings"].(map[string]any)
	if enrollCommand["state"] != "succeeded" || bindingID == "" || memberID == "" || !revisionOK ||
		enrollResult["controller_state"] != "ready" || enrollResult["attachment_state"] != "online" ||
		requested["model"] != "fixture-model" || requested["reasoning_effort"] != "medium" ||
		effective["model"] != "fixture-model" || effective["reasoning_effort"] != "medium" {
		t.Fatalf("enrollment did not adopt exact native settings and evidence: %#v", enrollEnvelope)
	}
	if countFixtureEvents(t, codexHome, "thread_started") != 2 ||
		countFixtureThreadEvents(t, codexHome, "thread_resumed", targetThread) != 1 ||
		countFixtureThreadEvents(t, codexHome, "thread_resumed", decoyThread) != 0 {
		t.Fatalf("enrollment was not isolated: target=%d decoy=%d starts=%d",
			countFixtureThreadEvents(t, codexHome, "thread_resumed", targetThread),
			countFixtureThreadEvents(t, codexHome, "thread_resumed", decoyThread),
			countFixtureEvents(t, codexHome, "thread_started"))
	}
	assertMemberOnline(t, harness, project, memberID, true)
	inspected := inspectManagedBinding(t, harness, project, serviceID, bindingID, "r7a-inspect-enrolled")
	inspectedRequested, _ := inspected["requested_settings"].(map[string]any)
	inspectedEffective, _ := inspected["effective_settings"].(map[string]any)
	if inspected["binding_id"] != bindingID || inspected["member_id"] != memberID || inspected["revision"] != enrollResult["revision"] ||
		inspected["controller_state"] != "ready" || inspected["attachment_state"] != "online" ||
		inspectedRequested["reasoning_effort"] != "medium" || inspectedEffective["reasoning_effort"] != "medium" {
		t.Fatalf("enrolled identity/evidence was not stable: result=%#v inspect=%#v", enrollResult, inspected)
	}

	// A live external writer is a definite no-effect refusal. The public
	// failure still carries only the hash, and releasing that writer permits a
	// later explicit enrollment instead of silently taking it over.
	closeDecoyWriter := startExternalCodexWriter(t, fakeCodex, project, harness.env, decoyThread)
	decoyReference := deriveNativeReference(t, managerBinary, project, harness.env, decoyThread)
	busyInput, _ := json.Marshal(map[string]any{"profile_id": "default", "native_conversation_ref": decoyReference})
	resumesBeforeBusy := countFixtureThreadEvents(t, codexHome, "thread_resumed", decoyThread)
	busyOutput, _ := harness.runResult(project, "service", "invoke", serviceID, "worker.enroll",
		"--input", string(busyInput), "--idempotency-key", "r7a-enroll-busy", "--yes", "--json")
	if bytes.Contains(busyOutput, []byte(decoyThread)) {
		t.Fatalf("busy enrollment leaked a raw native locator: %s", busyOutput)
	}
	busyCommand := serviceCommandDocument(t, decodeObject(t, busyOutput))
	if busyCommand["state"] != "failed" || busyCommand["terminal_code"] != "busy" ||
		countFixtureThreadEvents(t, codexHome, "thread_resumed", decoyThread) != resumesBeforeBusy {
		t.Fatalf("active writer was not a definite no-effect enrollment refusal: %#v", busyCommand)
	}
	closeDecoyWriter()
	retryOutput := harness.run(t, project, "service", "invoke", serviceID, "worker.enroll",
		"--input", string(busyInput), "--idempotency-key", "r7a-enroll-after-busy", "--yes", "--json")
	retryCommand := serviceCommandDocument(t, decodeObject(t, retryOutput))
	retryResult := serviceResultDocument(t, retryCommand)
	if retryCommand["state"] != "succeeded" || retryResult["binding_id"] == bindingID || retryResult["member_id"] == memberID ||
		countFixtureEvents(t, codexHome, "thread_started") != 2 ||
		countFixtureThreadEvents(t, codexHome, "thread_resumed", decoyThread) != resumesBeforeBusy+1 {
		t.Fatalf("explicit enrollment retry did not adopt the released exact conversation: %#v", retryCommand)
	}

	releaseInput := fmt.Sprintf(`{"binding_id":%q,"expected_revision":%d}`, bindingID, revision)
	harness.run(t, project, "service", "invoke", serviceID, "controller.release",
		"--input", releaseInput, "--idempotency-key", "r7a-release-enrolled", "--yes", "--json")
	retryRevision, ok := numberAsInt64(retryResult["revision"])
	if !ok {
		t.Fatalf("retry result omitted revision: %#v", retryResult)
	}
	retryRelease := fmt.Sprintf(`{"binding_id":%q,"expected_revision":%d}`, retryResult["binding_id"], retryRevision)
	harness.run(t, project, "service", "invoke", serviceID, "controller.release",
		"--input", retryRelease, "--idempotency-key", "r7a-release-enrolled-retry", "--yes", "--json")
}

func createExternalCodexConversation(t *testing.T, binary, directory string, environment []string, model, effort, label string) string {
	t.Helper()
	command := exec.Command(binary, "app-server")
	command.Dir, command.Env = directory, environment
	stdin, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	command.Stderr = &stderr
	if err = command.Start(); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(stdout)
	request := func(id int, method string, params any) map[string]any {
		line, marshalErr := json.Marshal(map[string]any{"id": id, "method": method, "params": params})
		if marshalErr != nil {
			t.Fatal(marshalErr)
		}
		if _, writeErr := stdin.Write(append(line, '\n')); writeErr != nil {
			t.Fatalf("seed App Server request: %v", writeErr)
		}
		for {
			responseLine, readErr := reader.ReadBytes('\n')
			if readErr != nil {
				t.Fatalf("seed App Server response: %v (%s)", readErr, stderr.String())
			}
			var response map[string]any
			if json.Unmarshal(responseLine, &response) != nil {
				t.Fatalf("invalid seed App Server response: %s", responseLine)
			}
			responseID, hasID := response["id"]
			if !hasID || responseID != float64(id) {
				continue
			}
			if response["error"] != nil {
				t.Fatalf("seed App Server rejected %s: %s", method, responseLine)
			}
			result, ok := response["result"].(map[string]any)
			if !ok {
				t.Fatalf("seed App Server omitted %s result: %s", method, responseLine)
			}
			return result
		}
	}
	request(1, "initialize", map[string]any{"clientInfo": map[string]string{"name": "teamup-enrollment-seed", "version": "1"}})
	started := request(2, "thread/start", map[string]any{
		"cwd": directory, "sessionStartSource": "startup", "model": model,
		"config": map[string]any{"model_reasoning_effort": effort},
	})
	thread, _ := started["thread"].(map[string]any)
	threadID, _ := thread["id"].(string)
	if threadID == "" {
		t.Fatalf("seed App Server omitted thread identity: %#v", started)
	}
	request(3, "turn/start", map[string]any{
		"threadId": threadID, "clientUserMessageId": "preexisting-" + label,
		"input": []any{map[string]any{"type": "text", "text": "durable pre-existing conversation " + label}},
	})
	if err = stdin.Close(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- command.Wait() }()
	select {
	case waitErr := <-done:
		if waitErr != nil {
			t.Fatalf("seed App Server exit: %v (%s)", waitErr, stderr.String())
		}
	case <-time.After(2 * time.Second):
		_ = command.Process.Kill()
		<-done
		t.Fatal("seed App Server did not release its writer")
	}
	return threadID
}

func deriveNativeReference(t *testing.T, binary, directory string, environment []string, threadID string) string {
	t.Helper()
	command := exec.Command(binary, "reference", "codex", threadID)
	command.Dir, command.Env = directory, environment
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("derive public native reference: %v\n%s", err, output)
	}
	return strings.TrimSpace(string(output))
}

func countFixtureThreadEvents(t *testing.T, codexHome, kind, threadID string) int {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(codexHome, "ledger.ndjson"))
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, line := range bytes.Split(bytes.TrimSpace(data), []byte{'\n'}) {
		var event struct {
			Kind     string `json:"kind"`
			ThreadID string `json:"thread_id"`
		}
		if len(line) == 0 || json.Unmarshal(line, &event) != nil {
			t.Fatalf("invalid fixture ledger line: %s", line)
		}
		if event.Kind == kind && event.ThreadID == threadID {
			count++
		}
	}
	return count
}
