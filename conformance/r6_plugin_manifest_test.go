//go:build linux

package conformance

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestR6ExternalManualForegroundService(t *testing.T) {
	harness := newConformanceHarness(t)
	pluginDirectory := filepath.Join(harness.root, "manual-fixture")
	if err := os.Mkdir(pluginDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	buildBinary(t, "fixture-plugin", filepath.Join(pluginDirectory, "teamup-fixture-plugin"), ".")
	manifestData, err := os.ReadFile(filepath.Join("fixture-plugin", "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(pluginDirectory, "manifest.json")
	if err := os.WriteFile(manifestPath, manifestData, 0o600); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(harness.root, "manual-started")
	fenceProbe := filepath.Join(harness.root, "manual-fence-probe")
	configPath := filepath.Join(pluginDirectory, "config.json")
	configData, err := json.Marshal(map[string]any{"started_file": marker, "fence_probe_file": fenceProbe})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, configData, 0o600); err != nil {
		t.Fatal(err)
	}
	project := harness.project(t, "manual-project")
	harness.run(t, project, "plugin", "select", manifestPath, "--json")
	copyPluginActiveConfig(t, project, "fixture.service", configPath, "config.json")
	enabled := decodeObject(t, harness.run(t, project, "plugin", "enable", "fixture.service",
		"--json"))
	plugin, _ := enabled["plugin"].(map[string]any)
	serviceID, _ := plugin["service_id"].(string)
	if serviceID == "" {
		t.Fatalf("manual enablement omitted service ID: %#v", enabled)
	}
	api := harness.api(t, project)
	operator := api.operator()
	waitServiceAvailability(t, api, operator, serviceID, "ready")
	if data, err := os.ReadFile(marker); err != nil || string(data) != "started\n" {
		t.Fatalf("enablement did not start service: data=%q err=%v", data, err)
	}
	harness.run(t, project, "plugin", "stop", "fixture.service", "--json")
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}

	run := exec.Command(harness.executableFor(project), "plugin", "run", "fixture.service", "--json")
	run.Dir, run.Env = project, harness.env
	var runOutput bytes.Buffer
	run.Stdout, run.Stderr = &runOutput, &runOutput
	if err := run.Start(); err != nil {
		t.Fatal(err)
	}
	waited := false
	t.Cleanup(func() {
		if !waited && run.Process != nil {
			_ = run.Process.Kill()
		}
	})
	waitServiceAvailability(t, api, operator, serviceID, "ready")
	if data, err := os.ReadFile(marker); err != nil || string(data) != "started\n" {
		t.Fatalf("manual run did not launch configured fixture: data=%q err=%v", data, err)
	}
	harness.run(t, project, "plugin", "stop", "fixture.service", "--json")
	done := make(chan error, 1)
	go func() { done <- run.Wait() }()
	select {
	case err := <-done:
		waited = true
		if err != nil {
			t.Fatalf("foreground plugin run: %v\n%s", err, runOutput.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("foreground plugin run did not finish after stop: %s", runOutput.String())
	}
	if data, err := os.ReadFile(fenceProbe); err != nil || string(data) != "401\n" {
		t.Fatalf("manual service fence probe: data=%q err=%v", data, err)
	}
	harness.run(t, project, "plugin", "disable", "fixture.service", "--json")
	harness.run(t, project, "plugin", "remove", "fixture.service", "--json")
}

func TestR6ExternalManifestEvolution(t *testing.T) {
	harness := newConformanceHarness(t)
	pluginDirectory := filepath.Join(harness.root, "evolving-fixture")
	if err := os.Mkdir(pluginDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	buildBinary(t, "fixture-plugin", filepath.Join(pluginDirectory, "teamup-fixture-plugin"), ".")
	manifestData, err := os.ReadFile(filepath.Join("fixture-plugin", "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(pluginDirectory, "manifest.json")
	if err := os.WriteFile(manifestPath, manifestData, 0o600); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(harness.root, "evolving-started")
	configPath := filepath.Join(pluginDirectory, "config.json")
	configData, err := json.Marshal(map[string]any{"started_file": marker})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, configData, 0o600); err != nil {
		t.Fatal(err)
	}
	project := harness.project(t, "evolving-project")
	harness.run(t, project, "plugin", "select", manifestPath, "--json")
	copyPluginActiveConfig(t, project, "fixture.service", configPath, "config.json")
	api := harness.api(t, project)
	operator := api.operator()
	status, observed := api.request(http.MethodGet, "/v1/plugins/fixture.service", nil, operator)
	observedPlugin, _ := observed["plugin"].(map[string]any)
	observedPermissions, _ := observedPlugin["requested_permissions"].([]any)
	if status != http.StatusOK || len(observedPermissions) != 2 {
		t.Fatalf("initial plugin observation status=%d response=%#v", status, observed)
	}
	mutateExternalManifest(t, manifestPath, func(document map[string]any) {
		document["requested_permissions"] = []any{"service.commands", "service.publish", "room.read"}
	})
	drifted := decodeObject(t, harness.run(t, project, "plugin", "status", "fixture.service", "--json"))
	if driftedPlugin, _ := drifted["plugin"].(map[string]any); driftedPlugin["state"] != "unavailable" {
		t.Fatalf("changed selected manifest remained available: %#v", drifted)
	}
	status, staleApproval := api.request(http.MethodPut, "/v1/plugins/fixture.service/enablement", map[string]any{
		"expected_revision": 0, "approved_permissions": observedPermissions, "approved_managed_adapters": []any{},
	}, operator)
	staleApprovalError, _ := staleApproval["error"].(map[string]any)
	if status != http.StatusInsufficientStorage || staleApprovalError["code"] != "storage_unavailable" {
		t.Fatalf("stale permission approval status=%d response=%#v", status, staleApproval)
	}
	harness.run(t, project, "plugin", "select", manifestPath, "--json")
	status, staleApproval = api.request(http.MethodPut, "/v1/plugins/fixture.service/enablement", map[string]any{
		"expected_revision": 0, "approved_permissions": observedPermissions, "approved_managed_adapters": []any{},
	}, operator)
	staleApprovalError, _ = staleApproval["error"].(map[string]any)
	if status != http.StatusConflict || staleApprovalError["code"] != "revision_conflict" {
		t.Fatalf("stale selected permission approval status=%d response=%#v", status, staleApproval)
	}
	status, unchanged := api.request(http.MethodGet, "/v1/plugins/fixture.service", nil, operator)
	unchangedPlugin, _ := unchanged["plugin"].(map[string]any)
	if status != http.StatusOK || unchangedPlugin["state"] != "registered" || unchangedPlugin["enabled"] != false {
		t.Fatalf("stale approval changed enablement status=%d response=%#v", status, unchanged)
	}
	mutateExternalManifest(t, manifestPath, func(document map[string]any) {
		document["requested_permissions"] = []any{"service.commands", "service.publish"}
	})
	harness.run(t, project, "plugin", "select", manifestPath, "--json")
	harness.run(t, project, "plugin", "enable", "fixture.service", "--json")

	mutateExternalManifest(t, manifestPath, func(document map[string]any) {
		document["plugin_version"] = "1.1.0"
		document["resource_disclosures"] = map[string]any{
			"network": "Changed informational disclosure only.", "files": "No additional access.",
		}
	})
	changed := decodeObject(t, harness.run(t, project, "plugin", "status", "fixture.service", "--json"))
	if changedPlugin, _ := changed["plugin"].(map[string]any); changedPlugin["state"] != "unavailable" {
		t.Fatalf("changed disclosure bypassed selected fingerprint: %#v", changed)
	}
	harness.run(t, project, "plugin", "disable", "fixture.service", "--json")
	harness.run(t, project, "plugin", "select", manifestPath, "--json")
	compatible := decodeObject(t, harness.run(t, project, "plugin", "enable", "fixture.service", "--json"))
	compatiblePlugin, _ := compatible["plugin"].(map[string]any)
	disclosures, _ := compatiblePlugin["resource_disclosures"].(map[string]any)
	if compatiblePlugin["enabled"] != true || compatiblePlugin["observed_version"] != "1.1.0" ||
		disclosures["network"] != "Changed informational disclosure only." {
		t.Fatalf("compatible manifest status = %#v", compatible)
	}
	harness.run(t, project, "plugin", "stop", "fixture.service", "--json")
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}

	mutateExternalManifest(t, manifestPath, func(document map[string]any) {
		document["requested_permissions"] = []any{"service.commands", "service.publish", "room.read"}
	})
	needsSelection := decodeObject(t, harness.run(t, project, "plugin", "status", "fixture.service", "--json"))
	needsSelectionPlugin, _ := needsSelection["plugin"].(map[string]any)
	if needsSelectionPlugin["state"] != "unavailable" {
		t.Fatalf("permission expansion without selection status = %#v", needsSelection)
	}
	if output, err := runR6ResultWithin(harness, project, time.Second, "plugin", "run", "fixture.service", "--json"); err == nil ||
		!bytes.Contains(output, []byte(`"storage_unavailable"`)) {
		t.Fatalf("changed plugin launch output=%s err=%v", output, err)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("changed plugin launch executed plugin: %v", err)
	}
	harness.run(t, project, "plugin", "disable", "fixture.service", "--json")
	harness.run(t, project, "plugin", "select", manifestPath, "--json")
	approved := decodeObject(t, harness.run(t, project, "plugin", "enable", "fixture.service", "--json"))
	approvedPlugin, _ := approved["plugin"].(map[string]any)
	approvedPermissions, _ := approvedPlugin["approved_permissions"].([]any)
	effectivePermissions, _ := approvedPlugin["effective_permissions"].([]any)
	wantPermissions := []string{"room.read", "service.commands", "service.publish"}
	if approvedPlugin["enabled"] != true || !stringArrayEquals(approvedPermissions, wantPermissions) ||
		!stringArrayEquals(effectivePermissions, wantPermissions) {
		t.Fatalf("expanded permission approval = %#v", approved)
	}
	serviceID, _ := approvedPlugin["service_id"].(string)
	waitServiceAvailability(t, api, operator, serviceID, "ready")
	harness.run(t, project, "plugin", "stop", "fixture.service", "--json")
	if data, err := os.ReadFile(marker); err != nil || string(data) != "started\n" {
		t.Fatalf("approved expansion did not launch: data=%q err=%v", data, err)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}

	mutateExternalManifest(t, manifestPath, func(document map[string]any) {
		document["protocol"] = map[string]any{"min": 1, "max": 1}
	})
	incompatibleBeforeSelection := decodeObject(t, harness.run(t, project, "plugin", "status", "fixture.service", "--json"))
	if plugin, _ := incompatibleBeforeSelection["plugin"].(map[string]any); plugin["state"] != "unavailable" {
		t.Fatalf("changed protocol bypassed selected fingerprint: %#v", incompatibleBeforeSelection)
	}
	harness.run(t, project, "plugin", "disable", "fixture.service", "--json")
	if output, err := harness.runResult(project, "plugin", "select", manifestPath, "--json"); err == nil ||
		!bytes.Contains(output, []byte(`"invalid_manifest"`)) {
		t.Fatalf("unsupported plugin protocol selection output=%s err=%v", output, err)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unsupported selection executed plugin: %v", err)
	}
	mutateExternalManifest(t, manifestPath, func(document map[string]any) {
		document["protocol"] = map[string]any{"min": 2, "max": 2}
	})
	harness.run(t, project, "plugin", "select", manifestPath, "--json")
	harness.run(t, project, "plugin", "remove", "fixture.service", "--json")
}

func TestR6ServerCrashDoesNotReplayServiceEffect(t *testing.T) {
	harness := newConformanceHarness(t)
	pluginDirectory := filepath.Join(harness.root, "crash-fixture")
	if err := os.Mkdir(pluginDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	buildBinary(t, "fixture-plugin", filepath.Join(pluginDirectory, "teamup-fixture-plugin"), ".")
	manifestData, err := os.ReadFile(filepath.Join("fixture-plugin", "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(pluginDirectory, "manifest.json")
	if err := os.WriteFile(manifestPath, manifestData, 0o600); err != nil {
		t.Fatal(err)
	}
	effects := filepath.Join(harness.root, "crash-effects.log")
	configPath := filepath.Join(pluginDirectory, "config.json")
	configData, err := json.Marshal(map[string]any{"effects_file": effects, "claim_interval_ms": 10})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, configData, 0o600); err != nil {
		t.Fatal(err)
	}
	project := harness.project(t, "crash-project")
	harness.run(t, project, "plugin", "select", manifestPath, "--json")
	copyPluginActiveConfig(t, project, "fixture.service", configPath, "config.json")
	enabled := decodeObject(t, harness.run(t, project, "plugin", "enable", "fixture.service",
		"--json"))
	plugin, _ := enabled["plugin"].(map[string]any)
	serviceID, _ := plugin["service_id"].(string)
	api := harness.api(t, project)
	operator := api.operator()
	waitServiceAvailability(t, api, operator, serviceID, "ready")
	request := map[string]any{
		"operation_id": "fixture.echo", "operation_version": 1,
		"arguments": map[string]any{"text": "crash", "behavior": "hang_after_effect"},
	}
	status, admitted := api.requestHeaders(http.MethodPost, "/v1/services/"+serviceID+"/commands",
		request, operator, map[string]string{"Idempotency-Key": "c3-server-crash"})
	if status != http.StatusCreated {
		t.Fatalf("crash command admission status=%d response=%#v", status, admitted)
	}
	command := serviceCommandDocument(t, admitted)
	commandID, _ := command["command_id"].(string)
	waitEffect(t, effects, commandID)
	status, beforeCrash := api.request(http.MethodGet, "/v1/service-commands/"+commandID, nil, operator)
	if status != http.StatusOK || serviceCommandDocument(t, beforeCrash)["state"] != "dispatched" {
		t.Fatalf("command before crash status=%d response=%#v", status, beforeCrash)
	}

	runtimeStatus := decodeObject(t, harness.run(t, project, "server", "status", "--json"))
	pidNumber, ok := runtimeStatus["pid"].(json.Number)
	pid64, parseErr := pidNumber.Int64()
	maxInt := int64(^uint(0) >> 1)
	if !ok || parseErr != nil || pid64 <= 1 || pid64 > maxInt {
		t.Fatalf("runtime status omitted pid: %#v", runtimeStatus)
	}
	process, err := os.FindProcess(int(pid64))
	if err != nil {
		t.Fatal(err)
	}
	defer process.Release()
	if err := process.Kill(); err != nil {
		t.Fatalf("kill project server: %v", err)
	}
	waitProcessExit(t, process)
	harness.run(t, project, "server", "up", "-d")
	restartedAPI := harness.api(t, project)
	restartedOperator := restartedAPI.operator()
	waitServiceAvailability(t, restartedAPI, restartedOperator, serviceID, "ready")
	status, reconciled := restartedAPI.request(http.MethodGet, "/v1/service-commands/"+commandID, nil, restartedOperator)
	if status != http.StatusOK || serviceCommandDocument(t, reconciled)["state"] != "outcome_unknown" ||
		countEffect(t, effects, commandID) != 1 {
		t.Fatalf("reconciled command status=%d response=%#v effects=%q", status, reconciled, readEffects(t, effects))
	}
	status, replayed := restartedAPI.requestHeaders(http.MethodPost, "/v1/services/"+serviceID+"/commands",
		request, restartedOperator, map[string]string{"Idempotency-Key": "c3-server-crash"})
	if status != http.StatusOK || serviceCommandDocument(t, replayed)["command_id"] != commandID ||
		countEffect(t, effects, commandID) != 1 {
		t.Fatalf("post-crash replay status=%d response=%#v effects=%q", status, replayed, readEffects(t, effects))
	}
	harness.run(t, project, "plugin", "stop", "fixture.service", "--json")
	harness.run(t, project, "plugin", "disable", "fixture.service", "--json")
	harness.run(t, project, "plugin", "remove", "fixture.service", "--json")
}

func TestR6OrderlyShutdownDoesNotReplayServiceEffect(t *testing.T) {
	harness := newConformanceHarness(t)
	pluginDirectory := filepath.Join(harness.root, "shutdown-fixture")
	if err := os.Mkdir(pluginDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	buildBinary(t, "fixture-plugin", filepath.Join(pluginDirectory, "teamup-fixture-plugin"), ".")
	manifestData, err := os.ReadFile(filepath.Join("fixture-plugin", "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(pluginDirectory, "manifest.json")
	if err := os.WriteFile(manifestPath, manifestData, 0o600); err != nil {
		t.Fatal(err)
	}
	effects := filepath.Join(harness.root, "shutdown-effects.log")
	configPath := filepath.Join(pluginDirectory, "config.json")
	configData, err := json.Marshal(map[string]any{"effects_file": effects, "claim_interval_ms": 10})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, configData, 0o600); err != nil {
		t.Fatal(err)
	}
	project := harness.project(t, "shutdown-project")
	harness.run(t, project, "plugin", "select", manifestPath, "--json")
	copyPluginActiveConfig(t, project, "fixture.service", configPath, "config.json")
	enabled := decodeObject(t, harness.run(t, project, "plugin", "enable", "fixture.service",
		"--json"))
	plugin, _ := enabled["plugin"].(map[string]any)
	serviceID, _ := plugin["service_id"].(string)
	api := harness.api(t, project)
	operator := api.operator()
	waitServiceAvailability(t, api, operator, serviceID, "ready")
	request := map[string]any{
		"operation_id": "fixture.echo", "operation_version": 1,
		"arguments": map[string]any{"text": "shutdown", "behavior": "hang_after_effect"},
	}
	status, admitted := api.requestHeaders(http.MethodPost, "/v1/services/"+serviceID+"/commands",
		request, operator, map[string]string{"Idempotency-Key": "c3-orderly-shutdown"})
	if status != http.StatusCreated {
		t.Fatalf("shutdown command admission status=%d response=%#v", status, admitted)
	}
	commandID, _ := serviceCommandDocument(t, admitted)["command_id"].(string)
	waitEffect(t, effects, commandID)
	status, beforeShutdown := api.request(http.MethodGet, "/v1/service-commands/"+commandID, nil, operator)
	if status != http.StatusOK || serviceCommandDocument(t, beforeShutdown)["state"] != "dispatched" {
		t.Fatalf("command before shutdown status=%d response=%#v", status, beforeShutdown)
	}

	harness.run(t, project, "server", "down", "--force")
	harness.run(t, project, "server", "up", "-d")
	restartedAPI := harness.api(t, project)
	restartedOperator := restartedAPI.operator()
	waitServiceAvailability(t, restartedAPI, restartedOperator, serviceID, "ready")
	status, reconciled := restartedAPI.request(http.MethodGet, "/v1/service-commands/"+commandID, nil, restartedOperator)
	if status != http.StatusOK || serviceCommandDocument(t, reconciled)["state"] != "outcome_unknown" ||
		countEffect(t, effects, commandID) != 1 {
		t.Fatalf("shutdown reconciliation status=%d response=%#v effects=%q", status, reconciled, readEffects(t, effects))
	}
	status, replayed := restartedAPI.requestHeaders(http.MethodPost, "/v1/services/"+serviceID+"/commands",
		request, restartedOperator, map[string]string{"Idempotency-Key": "c3-orderly-shutdown"})
	if status != http.StatusOK || serviceCommandDocument(t, replayed)["command_id"] != commandID ||
		countEffect(t, effects, commandID) != 1 {
		t.Fatalf("post-shutdown replay status=%d response=%#v effects=%q", status, replayed, readEffects(t, effects))
	}
	harness.run(t, project, "plugin", "stop", "fixture.service", "--json")
	harness.run(t, project, "plugin", "disable", "fixture.service", "--json")
	harness.run(t, project, "plugin", "remove", "fixture.service", "--json")
}

func TestR6EnableDisableEventSnapshotAndLiveFence(t *testing.T) {
	harness := newConformanceHarness(t)
	pluginDirectory := filepath.Join(harness.root, "commit-fixture")
	if err := os.Mkdir(pluginDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	buildBinary(t, "fixture-plugin", filepath.Join(pluginDirectory, "teamup-fixture-plugin"), ".")
	manifestData, err := os.ReadFile(filepath.Join("fixture-plugin", "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(pluginDirectory, "manifest.json")
	if err := os.WriteFile(manifestPath, manifestData, 0o600); err != nil {
		t.Fatal(err)
	}
	fenceProbe := filepath.Join(harness.root, "disable-fence-probe")
	configPath := filepath.Join(pluginDirectory, "config.json")
	configData, err := json.Marshal(map[string]any{"fence_probe_file": fenceProbe})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, configData, 0o600); err != nil {
		t.Fatal(err)
	}
	project := harness.project(t, "commit-project")
	harness.run(t, project, "plugin", "select", manifestPath, "--json")
	copyPluginActiveConfig(t, project, "fixture.service", configPath, "config.json")
	api := harness.api(t, project)
	operator := api.operator()
	status, initial := api.request(http.MethodGet, "/v1/snapshot", nil, operator)
	through, ok := initial["through_sequence"].(json.Number)
	if status != http.StatusOK || !ok || len(snapshotEnabledServices(initial)) != 0 {
		t.Fatalf("initial snapshot status=%d response=%#v", status, initial)
	}
	streamContext, cancelStream := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelStream()
	streamRequest, err := http.NewRequestWithContext(streamContext, http.MethodGet,
		"http://teamup.local/v1/events?after_sequence="+through.String(), nil)
	if err != nil {
		t.Fatal(err)
	}
	streamRequest.Header.Set("Authorization", "TeamupSession "+operator)
	streamRequest.Header.Set("Accept", "text/event-stream")
	streamResponse, err := api.client.Do(streamRequest)
	if err != nil {
		t.Fatal(err)
	}
	defer streamResponse.Body.Close()
	if streamResponse.StatusCode != http.StatusOK {
		t.Fatalf("event stream status=%d", streamResponse.StatusCode)
	}
	stream := bufio.NewReader(streamResponse.Body)
	if event := readR6SSEEvent(t, stream); !strings.Contains(event, "event: live.snapshot") {
		t.Fatalf("first event was not a live snapshot: %q", event)
	}

	enabled := decodeObject(t, harness.run(t, project, "plugin", "enable", "fixture.service",
		"--json"))
	plugin, _ := enabled["plugin"].(map[string]any)
	serviceID, _ := plugin["service_id"].(string)
	if event := readR6DurableEvent(t, stream); !strings.Contains(event, "service.enablement.updated") ||
		!strings.Contains(event, serviceID) {
		t.Fatalf("enable event = %q", event)
	}
	status, enabledSnapshot := api.request(http.MethodGet, "/v1/snapshot", nil, operator)
	services := snapshotEnabledServices(enabledSnapshot)
	if status != http.StatusOK || len(services) != 1 || services[0]["service_id"] != serviceID {
		t.Fatalf("enabled snapshot status=%d response=%#v", status, enabledSnapshot)
	}

	waitServiceAvailability(t, api, operator, serviceID, "ready")
	harness.run(t, project, "plugin", "disable", "fixture.service", "--json")
	if event := readR6DurableEvent(t, stream); !strings.Contains(event, "service.enablement.updated") ||
		!strings.Contains(event, serviceID) {
		t.Fatalf("disable event = %q", event)
	}
	if data, err := os.ReadFile(fenceProbe); err != nil || string(data) != "401\n" {
		t.Fatalf("live disable did not fence service: data=%q err=%v", data, err)
	}
	status, disabledSnapshot := api.request(http.MethodGet, "/v1/snapshot", nil, operator)
	if status != http.StatusOK || len(snapshotEnabledServices(disabledSnapshot)) != 0 {
		t.Fatalf("disabled snapshot status=%d response=%#v", status, disabledSnapshot)
	}
	harness.run(t, project, "plugin", "remove", "fixture.service", "--json")
	for _, path := range []string{manifestPath, filepath.Join(pluginDirectory, "teamup-fixture-plugin"), configPath} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("cleanup removed external file %s: %v", path, err)
		}
	}
}

func TestR6ExternalCredentialBoundary(t *testing.T) {
	harness := newConformanceHarness(t)
	const ambientSecret = "c3-ambient-secret-must-not-cross-host-boundary"
	harness.env = append(harness.env, "TEAMUP_C3_AMBIENT_SECRET="+ambientSecret)
	pluginDirectory := filepath.Join(harness.root, "boundary-fixture")
	if err := os.Mkdir(pluginDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	pluginExecutable := filepath.Join(pluginDirectory, "teamup-fixture-plugin")
	buildBinary(t, "fixture-plugin", pluginExecutable, ".")
	manifestData, err := os.ReadFile(filepath.Join("fixture-plugin", "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(pluginDirectory, "manifest.json")
	if err := os.WriteFile(manifestPath, manifestData, 0o600); err != nil {
		t.Fatal(err)
	}
	boundaryPath := filepath.Join(pluginDirectory, "boundary-report.json")
	configPath := filepath.Join(pluginDirectory, "config.json")
	configData, err := json.Marshal(map[string]any{"boundary_report_file": boundaryPath})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, configData, 0o600); err != nil {
		t.Fatal(err)
	}
	project := harness.project(t, "boundary-project")
	selectOutput := harness.run(t, project, "plugin", "select", manifestPath, "--json")
	activeConfig := copyPluginActiveConfig(t, project, "fixture.service", configPath, "config.json")
	enableOutput := harness.run(t, project, "plugin", "enable", "fixture.service",
		"--json")
	api := harness.api(t, project)
	operator := api.operator()
	var report struct {
		PID           int      `json:"pid"`
		SessionHandle string   `json:"session_handle"`
		Arguments     []string `json:"arguments"`
		Environment   []string `json:"environment"`
		ConfigPath    string   `json:"config_path"`
	}
	waitJSONFile(t, boundaryPath, &report)
	if report.PID <= 1 || report.SessionHandle == "" || report.ConfigPath != activeConfig {
		t.Fatalf("invalid fixture boundary report: pid_valid=%t handle_present=%t config_matches=%t",
			report.PID > 1, report.SessionHandle != "", report.ConfigPath == activeConfig)
	}
	waitServiceAvailability(t, api, operator, serviceIDFromEnablement(t, enableOutput), "ready")
	arguments := strings.Join(report.Arguments, "\x00")
	environment := strings.Join(report.Environment, "\x00")
	handleInArguments := strings.Contains(arguments, report.SessionHandle)
	handleInEnvironment := strings.Contains(environment, report.SessionHandle)
	configInArguments := strings.Contains(arguments, activeConfig)
	configInEnvironment := strings.Contains(environment, activeConfig)
	ambientInEnvironment := strings.Contains(environment, ambientSecret)
	bootstrapDescriptorPresent := strings.Contains(environment, "TEAMUP_BOOTSTRAP_FD=3")
	if handleInArguments || handleInEnvironment || configInArguments || configInEnvironment ||
		ambientInEnvironment || !bootstrapDescriptorPresent {
		t.Fatalf("invalid fixture process boundary: handle_in_args=%t handle_in_env=%t config_in_args=%t config_in_env=%t ambient_in_env=%t bootstrap_descriptor_present=%t",
			handleInArguments, handleInEnvironment, configInArguments, configInEnvironment,
			ambientInEnvironment, bootstrapDescriptorPresent)
	}
	procRoot := filepath.Join("/proc", strconv.Itoa(report.PID))
	procArguments, err := os.ReadFile(filepath.Join(procRoot, "cmdline"))
	if err != nil {
		t.Fatalf("read fixture command line: %v", err)
	}
	procEnvironment, err := os.ReadFile(filepath.Join(procRoot, "environ"))
	if err != nil {
		t.Fatalf("read fixture environment: %v", err)
	}
	if bytes.Contains(procArguments, []byte(report.SessionHandle)) || bytes.Contains(procEnvironment, []byte(report.SessionHandle)) ||
		bytes.Contains(procArguments, []byte(activeConfig)) || bytes.Contains(procEnvironment, []byte(activeConfig)) ||
		bytes.Contains(procEnvironment, []byte(ambientSecret)) {
		t.Fatal("independent /proc scan found authority outside the inherited bootstrap document")
	}
	statusOutput := harness.run(t, project, "plugin", "status", "fixture.service", "--json")
	serverOutput := harness.run(t, project, "server", "status", "--json")
	operationsOutput := harness.run(t, project, "service", "operations", "fixture.service", "--json")
	publicOutput := bytes.Join([][]byte{selectOutput, enableOutput, statusOutput, serverOutput, operationsOutput}, nil)
	if bytes.Contains(publicOutput, []byte(report.SessionHandle)) {
		t.Fatal("public CLI/status output exposed the service session handle")
	}
	// The fixture-owned report intentionally captures its received credential
	// for comparison. Teamup-owned trees must never contain that raw value.
	assertSecretAbsentFromTrees(t, report.SessionHandle,
		filepath.Join(harness.root, "config"), filepath.Join(harness.root, "data"),
		filepath.Join(harness.root, "state"), project, harnessEnvironment(harness.env, "XDG_RUNTIME_DIR"))
	harness.run(t, project, "plugin", "stop", "fixture.service", "--json")
	harness.run(t, project, "plugin", "disable", "fixture.service", "--json")
	harness.run(t, project, "plugin", "remove", "fixture.service", "--json")
}

func serviceIDFromEnablement(t *testing.T, output []byte) string {
	t.Helper()
	document := decodeObject(t, output)
	plugin, _ := document["plugin"].(map[string]any)
	serviceID, _ := plugin["service_id"].(string)
	if serviceID == "" {
		t.Fatalf("enablement omitted service ID: %#v", document)
	}
	return serviceID
}

func copyPluginActiveConfig(t *testing.T, project, pluginID, source, filename string) string {
	t.Helper()
	active := filepath.Join(project, ".teamup", "plugin-config", pluginID, "active")
	if err := os.MkdirAll(active, 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(active, filename), data, 0o600); err != nil {
		t.Fatal(err)
	}
	return active
}

func waitJSONFile(t *testing.T, path string, target any) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(path)
		if err == nil {
			if err := json.Unmarshal(data, target); err != nil {
				t.Fatalf("decode %s: %v", path, err)
			}
			return
		}
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("read %s: %v", path, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("file did not appear: %s", path)
}

func harnessEnvironment(environment []string, name string) string {
	prefix := name + "="
	for index := len(environment) - 1; index >= 0; index-- {
		if strings.HasPrefix(environment[index], prefix) {
			return strings.TrimPrefix(environment[index], prefix)
		}
	}
	return ""
}

func assertSecretAbsentFromTrees(t *testing.T, secret string, roots ...string) {
	t.Helper()
	for _, root := range roots {
		if root == "" {
			continue
		}
		err := filepath.Walk(root, func(path string, info os.FileInfo, walkErr error) error {
			if errors.Is(walkErr, os.ErrNotExist) {
				return nil
			}
			if walkErr != nil {
				return walkErr
			}
			if !info.Mode().IsRegular() {
				return nil
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if bytes.Contains(data, []byte(secret)) {
				return errors.New("service session handle found in " + path)
			}
			return nil
		})
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}
}

func snapshotEnabledServices(snapshot map[string]any) []map[string]any {
	items, _ := snapshot["enabled_services"].([]any)
	services := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if service, ok := item.(map[string]any); ok {
			services = append(services, service)
		}
	}
	return services
}

func readR6DurableEvent(t *testing.T, reader *bufio.Reader) string {
	t.Helper()
	for attempts := 0; attempts < 8; attempts++ {
		event := readR6SSEEvent(t, reader)
		if strings.Contains(event, "event: durable.event") {
			return event
		}
	}
	t.Fatal("durable event did not arrive within the bounded event window")
	return ""
}

func readR6SSEEvent(t *testing.T, reader *bufio.Reader) string {
	t.Helper()
	var event strings.Builder
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("read event stream: %v; partial=%q", err, event.String())
		}
		event.WriteString(line)
		if line == "\n" {
			return event.String()
		}
	}
}

func waitEffect(t *testing.T, path, commandID string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if countEffect(t, path, commandID) == 1 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("effect for command %s was not observed: %q", commandID, readEffects(t, path))
}

func waitProcessExit(t *testing.T, process *os.Process) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if err := process.Signal(syscall.Signal(0)); err != nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("project server did not exit after SIGKILL")
}

func runR6ResultWithin(harness *conformanceHarness, directory string, timeout time.Duration, arguments ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	command := exec.CommandContext(ctx, harness.executableFor(directory), arguments...)
	command.Dir, command.Env = directory, harness.env
	return command.CombinedOutput()
}

func stringArrayEquals(values []any, want []string) bool {
	if len(values) != len(want) {
		return false
	}
	for index, value := range values {
		if value != want[index] {
			return false
		}
	}
	return true
}

func mutateExternalManifest(t *testing.T, path string, mutate func(map[string]any)) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	mutate(document)
	data, err = json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestR6ExternalPluginSelectionCheckpoint(t *testing.T) {
	root := t.TempDir()
	teamup := filepath.Join(root, "teamup")
	pluginDirectory := filepath.Join(root, "fixture-plugin")
	if err := os.Mkdir(pluginDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	buildBinary(t, "..", teamup, "./cmd/teamup-core")
	buildBinary(t, "fixture-plugin", filepath.Join(pluginDirectory, "teamup-fixture-plugin"), ".")
	manifestData, err := os.ReadFile(filepath.Join("fixture-plugin", "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(pluginDirectory, "manifest.json")
	if err := os.WriteFile(manifestPath, manifestData, 0o600); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(root, "started")
	environment := append(os.Environ(),
		"HOME="+filepath.Join(root, "home"),
		"XDG_CONFIG_HOME="+filepath.Join(root, "config"),
		"TEAMUP_FIXTURE_EXECUTION_SENTINEL="+marker,
	)
	project := filepath.Join(root, "project")
	if err := os.Mkdir(project, 0o700); err != nil {
		t.Fatal(err)
	}
	init := exec.Command(teamup, "init", project)
	init.Dir, init.Env = root, environment
	if output, err := init.CombinedOutput(); err != nil {
		t.Fatalf("initialize selection project: %v\n%s", err, output)
	}
	install := exec.Command("sh", filepath.Join("..", "scripts", "install.sh"),
		"local", "--project", project, "--binary", teamup)
	install.Dir, install.Env = ".", environment
	if output, err := install.CombinedOutput(); err != nil {
		t.Fatalf("install selection project executable: %v\n%s", err, output)
	}
	selected := filepath.Join(project, ".teamup", "bin", "teamup-core")

	selectPlugin := exec.Command(selected, "plugin", "select", manifestPath, "--json")
	selectPlugin.Dir, selectPlugin.Env = project, environment
	output, err := selectPlugin.CombinedOutput()
	if err != nil {
		t.Fatalf("select external fixture: %v\n%s", err, output)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("selection executed external fixture: %v", err)
	}
	var envelope struct {
		Operation string `json:"operation"`
		Outcome   string `json:"outcome"`
		Plugin    struct {
			PluginID     string `json:"plugin_id"`
			ManifestPath string `json:"manifest_path"`
		} `json:"plugin"`
	}
	if err := json.Unmarshal(output, &envelope); err != nil {
		t.Fatalf("select JSON: %v\n%s", err, output)
	}
	if envelope.Operation != "plugin.select" || envelope.Outcome != "succeeded" ||
		envelope.Plugin.PluginID != "fixture.service" || envelope.Plugin.ManifestPath != manifestPath {
		t.Fatalf("select envelope = %#v", envelope)
	}

	removePlugin := exec.Command(selected, "plugin", "remove", "fixture.service", "--json")
	removePlugin.Dir, removePlugin.Env = project, environment
	if output, err := removePlugin.CombinedOutput(); err != nil {
		t.Fatalf("remove external fixture: %v\n%s", err, output)
	}
	for _, path := range []string{manifestPath, filepath.Join(pluginDirectory, "teamup-fixture-plugin")} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("remove deleted external file %s: %v", path, err)
		}
	}
}

func TestR6ProjectPluginEnablementCheckpoint(t *testing.T) {
	harness := newConformanceHarness(t)
	pluginDirectory := filepath.Join(harness.root, "fixture-plugin")
	if err := os.Mkdir(pluginDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	buildBinary(t, "fixture-plugin", filepath.Join(pluginDirectory, "teamup-fixture-plugin"), ".")
	manifestData, err := os.ReadFile(filepath.Join("fixture-plugin", "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(pluginDirectory, "manifest.json")
	if err := os.WriteFile(manifestPath, manifestData, 0o600); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(harness.root, "started")
	effects := filepath.Join(harness.root, "effects.log")
	claimGate := filepath.Join(harness.root, "claims-enabled")
	fenceProbe := filepath.Join(harness.root, "fence-probe")
	if err := os.WriteFile(claimGate, []byte("enabled\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(pluginDirectory, "config.json")
	configData, err := json.Marshal(map[string]any{
		"started_file": marker, "effects_file": effects,
		"claim_enable_file": claimGate, "claim_interval_ms": 20, "fence_probe_file": fenceProbe,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, configData, 0o600); err != nil {
		t.Fatal(err)
	}

	project := harness.project(t, "project")
	harness.run(t, project, "plugin", "select", manifestPath, "--json")
	copyPluginActiveConfig(t, project, "fixture.service", configPath, "config.json")
	enabled := decodeObject(t, harness.run(t, project,
		"plugin", "enable", "fixture.service", "--json"))
	plugin, _ := enabled["plugin"].(map[string]any)
	if enabled["outcome"] != "succeeded" || plugin["enabled"] != true || plugin["service_id"] == "" {
		t.Fatalf("enable result = %#v", enabled)
	}
	// Enablement starts the service immediately on the already-running server.
	api := harness.api(t, project)
	operator := api.operator()
	status, snapshot := api.request("GET", "/v1/snapshot", nil, operator)
	if status != 200 {
		t.Fatalf("snapshot status=%d document=%#v", status, snapshot)
	}
	services, _ := snapshot["enabled_services"].([]any)
	if len(services) != 1 {
		t.Fatalf("enabled services = %#v", snapshot["enabled_services"])
	}
	service, _ := services[0].(map[string]any)
	if service["plugin_id"] != "fixture.service" || service["service_id"] != plugin["service_id"] || service["startup_mode"] != "with_project" {
		t.Fatalf("enabled service projection = %#v", service)
	}
	serviceID, _ := plugin["service_id"].(string)
	deadline := time.Now().Add(5 * time.Second)
	var liveService map[string]any
	for time.Now().Before(deadline) {
		status, response := api.request(http.MethodGet, "/v1/services/"+serviceID, nil, operator)
		liveService, _ = response["service"].(map[string]any)
		if status == http.StatusOK && liveService["availability"] == "ready" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	operations, _ := liveService["operations"].([]any)
	if liveService["availability"] != "ready" || len(operations) != 1 {
		t.Fatalf("automatically started external fixture did not publish a ready catalog: %#v", liveService)
	}
	if data, err := os.ReadFile(marker); err != nil || string(data) != "started\n" {
		t.Fatalf("fixture did not receive its explicit config path: data=%q err=%v", data, err)
	}
	runtimeStatus := decodeObject(t, harness.run(t, project, "server", "status", "--json"))
	if runtimeStatus["presence_demand"] != false {
		t.Fatalf("service process created room presence demand: %#v", runtimeStatus)
	}

	operationsResult := decodeObject(t, harness.run(t, project, "service", "operations", "fixture.service", "--json"))
	serviceDocument, _ := operationsResult["service"].(map[string]any)
	operationList, _ := serviceDocument["operations"].([]any)
	if operationsResult["outcome"] != "succeeded" || serviceDocument["service_id"] != serviceID || len(operationList) != 1 {
		t.Fatalf("service operations result = %#v", operationsResult)
	}
	invoked := decodeObject(t, harness.run(t, project, "service", "invoke", "fixture.service", "fixture.echo",
		"--input", `{"text":"hello from C3"}`, "--idempotency-key", "c3-cli-success", "--json"))
	invokedCommand := serviceCommandDocument(t, invoked)
	result, _ := invokedCommand["result"].(map[string]any)
	if invoked["outcome"] != "succeeded" || invokedCommand["state"] != "succeeded" || result["text"] != "hello from C3" {
		t.Fatalf("service invoke result = %#v", invoked)
	}

	// Replaying one public admission key returns one command and produces one
	// out-of-process effect even if the first response could have been lost.
	request := map[string]any{
		"operation_id": "fixture.echo", "operation_version": 1,
		"arguments": map[string]any{"text": "idempotent"},
	}
	status, firstAdmission := api.requestHeaders(http.MethodPost, "/v1/services/"+serviceID+"/commands",
		request, operator, map[string]string{"Idempotency-Key": "c3-idempotent"})
	if status != http.StatusCreated {
		t.Fatalf("first command admission status=%d response=%#v", status, firstAdmission)
	}
	status, replayedAdmission := api.requestHeaders(http.MethodPost, "/v1/services/"+serviceID+"/commands",
		request, operator, map[string]string{"Idempotency-Key": "c3-idempotent"})
	firstCommand := serviceCommandDocument(t, firstAdmission)
	replayedCommand := serviceCommandDocument(t, replayedAdmission)
	if status != http.StatusOK || replayedAdmission["idempotency_replayed"] != true ||
		firstCommand["command_id"] != replayedCommand["command_id"] {
		t.Fatalf("idempotent replay status=%d first=%#v replay=%#v", status, firstAdmission, replayedAdmission)
	}
	idempotentID, _ := firstCommand["command_id"].(string)
	waitServiceCommandState(t, api, operator, idempotentID, "succeeded")
	if countEffect(t, effects, idempotentID) != 1 {
		t.Fatalf("idempotent command effect count != 1: %q", readEffects(t, effects))
	}

	// With claiming gated off, cancellation is deterministically pre-dispatch
	// and never reaches the fixture effect ledger.
	if err := os.Remove(claimGate); err != nil {
		t.Fatal(err)
	}
	time.Sleep(60 * time.Millisecond)
	status, cancellable := api.requestHeaders(http.MethodPost, "/v1/services/"+serviceID+"/commands",
		map[string]any{"operation_id": "fixture.echo", "operation_version": 1, "arguments": map[string]any{"text": "cancel"}},
		operator, map[string]string{"Idempotency-Key": "c3-cancel"})
	if status != http.StatusCreated {
		t.Fatalf("cancellable admission status=%d response=%#v", status, cancellable)
	}
	cancellableCommand := serviceCommandDocument(t, cancellable)
	cancellableID, _ := cancellableCommand["command_id"].(string)
	status, cancelled := api.request(http.MethodPost, "/v1/service-commands/"+cancellableID+":cancel", nil, operator)
	if status != http.StatusOK || serviceCommandDocument(t, cancelled)["state"] != "cancelled" || countEffect(t, effects, cancellableID) != 0 {
		t.Fatalf("cancel result status=%d response=%#v effects=%q", status, cancelled, readEffects(t, effects))
	}
	if err := os.WriteFile(claimGate, []byte("enabled\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	failedOutput, failedErr := harness.runResult(project, "service", "invoke", serviceID, "fixture.echo",
		"--input", `{"text":"fail","behavior":"fail"}`, "--idempotency-key", "c3-fail", "--json")
	if failedErr == nil || exitCode(failedErr) != 6 {
		t.Fatalf("definite failure exit=%v output=%s", failedErr, failedOutput)
	}
	failed := decodeObject(t, failedOutput)
	if failed["outcome"] != "failed" || serviceCommandDocument(t, failed)["state"] != "failed" {
		t.Fatalf("definite failure output=%#v", failed)
	}

	// The fixture records an effect and exits before reporting. Teamup exposes
	// uncertainty, never replays it on explicit restart, and an identical-key
	// retry returns the same record without a second effect.
	unknownOutput, unknownErr := harness.runResult(project, "service", "invoke", "fixture.service", "fixture.echo",
		"--input", `{"text":"uncertain","behavior":"exit_after_effect"}`, "--idempotency-key", "c3-unknown", "--json")
	if unknownErr == nil || exitCode(unknownErr) != 7 {
		t.Fatalf("unknown outcome exit=%v output=%s", unknownErr, unknownOutput)
	}
	unknown := decodeObject(t, unknownOutput)
	unknownCommand := serviceCommandDocument(t, unknown)
	unknownID, _ := unknownCommand["command_id"].(string)
	if unknown["outcome"] != "outcome_unknown" || countEffect(t, effects, unknownID) != 1 {
		t.Fatalf("unknown outcome=%#v effects=%q", unknown, readEffects(t, effects))
	}
	waitServiceAvailability(t, api, operator, serviceID, "offline")
	harness.run(t, project, "plugin", "restart", "fixture.service", "--json")
	waitServiceAvailability(t, api, operator, serviceID, "ready")
	replayOutput, replayErr := harness.runResult(project, "service", "invoke", serviceID, "fixture.echo",
		"--input", `{"text":"uncertain","behavior":"exit_after_effect"}`, "--idempotency-key", "c3-unknown", "--json")
	if replayErr == nil || exitCode(replayErr) != 7 {
		t.Fatalf("unknown replay exit=%v output=%s", replayErr, replayOutput)
	}
	unknownReplay := decodeObject(t, replayOutput)
	if serviceCommandDocument(t, unknownReplay)["command_id"] != unknownID || countEffect(t, effects, unknownID) != 1 {
		t.Fatalf("unknown replay=%#v effects=%q", unknownReplay, readEffects(t, effects))
	}

	harness.run(t, project, "plugin", "stop", "fixture.service", "--json")
	if data, err := os.ReadFile(fenceProbe); err != nil || string(data) != "401\n" {
		t.Fatalf("fenced service credential probe: data=%q err=%v", data, err)
	}
	status, response := api.request(http.MethodGet, "/v1/services/"+serviceID, nil, operator)
	stoppedService, _ := response["service"].(map[string]any)
	if status != http.StatusOK || stoppedService["availability"] != "offline" {
		t.Fatalf("stopped service projection = %#v (status %d)", stoppedService, status)
	}

	if output, err := harness.runResult(project, "plugin", "remove", "fixture.service", "--json"); err == nil {
		t.Fatalf("remove accepted enabled plugin: %s", output)
	}
	disabled := decodeObject(t, harness.run(t, project, "plugin", "disable", "fixture.service", "--json"))
	disabledPlugin, _ := disabled["plugin"].(map[string]any)
	if disabledPlugin["enabled"] != false || disabledPlugin["service_id"] != plugin["service_id"] {
		t.Fatalf("disable result = %#v", disabled)
	}
	harness.run(t, project, "plugin", "remove", "fixture.service", "--json")
	for _, path := range []string{manifestPath, filepath.Join(pluginDirectory, "teamup-fixture-plugin"), configPath, effects, fenceProbe} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("remove deleted external file %s: %v", path, err)
		}
	}
}

func serviceCommandDocument(t *testing.T, envelope map[string]any) map[string]any {
	t.Helper()
	command, ok := envelope["command"].(map[string]any)
	if !ok {
		t.Fatalf("response omitted service command: %#v", envelope)
	}
	return command
}

func waitServiceCommandState(t *testing.T, api *externalAPI, operator, commandID, want string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		status, response := api.request(http.MethodGet, "/v1/service-commands/"+commandID, nil, operator)
		if status == http.StatusOK {
			command := serviceCommandDocument(t, response)
			if command["state"] == want {
				return command
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("service command %s did not reach %s", commandID, want)
	return nil
}

func waitServiceAvailability(t *testing.T, api *externalAPI, operator, serviceID, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var observed map[string]any
	for time.Now().Before(deadline) {
		status, response := api.request(http.MethodGet, "/v1/services/"+serviceID, nil, operator)
		observed = response
		service, _ := response["service"].(map[string]any)
		if status == http.StatusOK && service["availability"] == want {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("service %s did not become %s; last response=%#v", serviceID, want, observed)
}

func readEffects(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func countEffect(t *testing.T, path, commandID string) int {
	t.Helper()
	count := 0
	for _, line := range strings.Split(strings.TrimSpace(readEffects(t, path)), "\n") {
		if line == commandID {
			count++
		}
	}
	return count
}

func exitCode(err error) int {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}
	return -1
}
