//go:build linux

package main

import (
	"bufio"
	"bytes"
	"context"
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

	"github.com/4piu/agent-teamup/internal/project"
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
	if !strings.Contains(dryRun, "Dry run only") {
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
	if !bytes.Contains(installed, []byte(`const teamupExecutable = "teamup";`)) ||
		!bytes.Contains(installed, []byte(`const expectedTeamupRoomID = "prj_`)) ||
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

func TestCopilotBridgeReadyBeforeEnrollmentAndLookupOnlyResumeBlackBox(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping connector process fixture in short mode")
	}
	harness := newRuntimeHarness(t)
	projectPath := harness.newProject(t, "copilot-ready-unenrolled")
	harness.deferDown(t, projectPath)
	harness.mustRun(t, projectPath, "connector", "copilot", "install")
	harness.mustRun(t, projectPath, "server", "up", "-d")
	const subject = "99999999-9999-4999-8999-999999999999"
	peer := startCopilotBridgePeer(t, harness.projectBinary(projectPath), projectPath, subject)
	defer peer.close(t)
	refused := peer.request(t, "chat.status", map[string]any{})
	if refused.Error == nil || !strings.Contains(refused.Error.Message, "teamup_join") {
		t.Fatalf("unjoined result: %s %+v", refused.Payload, refused.Error)
	}
	for i := 0; i < 3; i++ {
		for _, method := range []string{"bridge.ping", "chat.onboard", "chat.instruction_updates", "delivery.claim"} {
			frame := peer.request(t, method, map[string]any{})
			if frame.Error != nil {
				t.Fatalf("quiet %s: %+v", method, frame.Error)
			}
			if method == "delivery.claim" && !bytes.Contains(frame.Payload, []byte(`"input":null`)) {
				t.Fatal("unattached poll claimed native input")
			}
		}
		frame := peer.request(t, "session.signal", map[string]any{"kind": "idle"})
		if frame.Error != nil || !bytes.Contains(frame.Payload, []byte(`"recorded":false`)) {
			t.Fatalf("unattached signal=%s %+v", frame.Payload, frame.Error)
		}
	}
	var members struct {
		Members []struct {
			ID     string `json:"id"`
			Kind   string `json:"kind"`
			Status string `json:"status"`
		} `json:"members"`
	}
	if err := json.Unmarshal([]byte(harness.mustRun(t, projectPath, "chat", "members", "--json")), &members); err != nil {
		t.Fatal(err)
	}
	for _, m := range members.Members {
		if m.Kind == "agent" {
			t.Fatalf("readiness/private calls enrolled a member: %+v", m)
		}
	}
	var state struct {
		PresenceDemand *bool `json:"presence_demand"`
	}
	if err := json.Unmarshal([]byte(harness.mustRun(t, projectPath, "server", "status", "--json")), &state); err != nil || state.PresenceDemand == nil || *state.PresenceDemand {
		t.Fatalf("unattached demand: %+v %v", state, err)
	}
	harness.mustRun(t, projectPath, "server", "down", "--force")
	for i := 0; i < 3; i++ {
		peer.request(t, "delivery.claim", map[string]any{})
		peer.request(t, "chat.instruction_updates", map[string]any{})
		if status := harness.mustRun(t, projectPath, "server", "status"); statusField(status, "State") != "not_running" {
			t.Fatalf("unattached poll restarted core: %s", status)
		}
	}
	member := peer.onboard(t)
	peer.close(t)
	resumed := startCopilotBridgePeer(t, harness.projectBinary(projectPath), projectPath, subject)
	defer resumed.close(t)
	// No join or ordinary tool on resume: only operator reads observe startup.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		members.Members = nil
		if err := json.Unmarshal([]byte(harness.mustRun(t, projectPath, "chat", "members", "--json")), &members); err != nil {
			t.Fatal(err)
		}
		for _, m := range members.Members {
			if m.ID == member && m.Status != "offline" && m.Status != "" {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("enrolled startup did not reattach automatically")
}

func TestCopilotBridgeTwoSubjectsAndResumeBlackBox(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping connector process fixture in short mode")
	}
	harness := newRuntimeHarness(t)
	projectPath := harness.newProject(t, "copilot-identities")
	externalSetSendWait(t, projectPath, 120)
	harness.deferDown(t, projectPath)
	harness.mustRun(t, projectPath, "connector", "copilot", "install")
	harness.mustRun(t, projectPath, "server", "up", "-d")

	firstSubject := "11111111-1111-4111-8111-111111111111"
	secondSubject := "22222222-2222-4222-8222-222222222222"
	first := startCopilotBridgePeer(t, harness.projectBinary(projectPath), projectPath, firstSubject)
	firstMember := first.onboard(t)
	conflicting := startCopilotBridgePeer(t, harness.projectBinary(projectPath), projectPath, firstSubject)
	conflict := conflicting.request(t, "chat.status", map[string]any{})
	if conflict.Error == nil || !strings.Contains(conflict.Error.Message, "member_already_online") {
		t.Fatalf("duplicate bridge should remain ready but refuse attachment: %s %+v", conflict.Payload, conflict.Error)
	}
	conflicting.close(t)
	second := startCopilotBridgePeer(t, harness.projectBinary(projectPath), projectPath, secondSubject)
	secondMember := second.onboard(t)
	if firstMember == secondMember {
		t.Fatalf("two Copilot subjects merged into member %s", firstMember)
	}
	first.close(t)
	second.close(t)

	resumed := startCopilotBridgePeer(t, harness.projectBinary(projectPath), projectPath, firstSubject)
	defer resumed.close(t)
	if resumedMember := resumed.onboard(t); resumedMember != firstMember {
		t.Fatalf("resume member = %s, want %s", resumedMember, firstMember)
	}

	for _, method := range []string{"chat.instructions", "chat.snapshot", "chat.history", "chat.inbox"} {
		response := resumed.request(t, method, map[string]any{})
		if response.Error != nil {
			t.Fatalf("%s failed after onboarding: %+v", method, response.Error)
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
	replied := resumed.request(t, "chat.send", map[string]any{
		"idempotency_key": "copilot-process-reply", "channel_id": channelID,
		"recipient_member_ids": []string{ownerID}, "text": "Copilot reply", "reply_to_message_id": sentResult.Message.ID,
	})
	if replied.Error != nil {
		t.Fatalf("reply failed: %+v", replied.Error)
	}
	if !bytes.Contains(replied.Payload, []byte(`"reply_to_message_id":"`+sentResult.Message.ID+`"`)) {
		t.Fatalf("reply linkage omitted: %s", replied.Payload)
	}
	retired := resumed.request(t, "chat.reply", map[string]any{})
	if retired.Error == nil || retired.Error.Code != "unsupported_method" || !strings.Contains(retired.Error.Message, "reinstall") {
		t.Fatalf("retired tool lacks repair hint: %+v", retired)
	}

	status := externalStatus(t, harness, projectPath)
	api := newExternalAPIClient(status.SocketPath)
	operator, _ := externalOperator(t, api, true)
	resumed.close(t)
	messageBody := fmt.Sprintf(`{"channel_id":%q,"recipient_member_ids":[%q],"priority":"normal","content":{"format":"text/plain","text":"for Copilot inbox"}}`, channelID, firstMember)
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
	resumed = startCopilotBridgePeer(t, harness.projectBinary(projectPath), projectPath, firstSubject)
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

func TestCopilotBridgeNativeEnqueueDeliveryBlackBox(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping connector process fixture in short mode")
	}
	harness := newRuntimeHarness(t)
	projectPath := harness.newProject(t, "copilot-native-delivery")
	externalSetSendWait(t, projectPath, 120)
	harness.deferDown(t, projectPath)
	harness.mustRun(t, projectPath, "connector", "copilot", "install")
	harness.mustRun(t, projectPath, "server", "up", "-d")
	peer := startCopilotBridgePeer(t, harness.projectBinary(projectPath), projectPath, "55555555-5555-4555-8555-555555555555")
	defer peer.close(t)
	memberID := peer.onboard(t)
	api := newExternalAPIClient(externalStatus(t, harness, projectPath).SocketPath)
	operator, _ := externalOperator(t, api, true)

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
	admissionJSON := harness.mustRun(t, projectPath, "chat", "send", "--channel", channelID,
		"--to", memberID, "--text", "Run the Copilot native queue fixture.",
		"--priority", "normal", "--json")
	var admission struct {
		InitialDeliveries []struct {
			ID string `json:"delivery_id"`
		} `json:"recipient_results"`
	}
	if err := json.Unmarshal([]byte(admissionJSON), &admission); err != nil || len(admission.InitialDeliveries) != 1 {
		t.Fatalf("delivery admission=%s err=%v", admissionJSON, err)
	}
	deliveryID := admission.InitialDeliveries[0].ID
	claimed := peer.request(t, "delivery.claim", map[string]any{})
	if claimed.Error != nil {
		t.Fatalf("delivery claim failed: %+v", claimed.Error)
	}
	var claim struct {
		Delivery struct {
			Generation string `json:"generation"`
			DeliveryID string `json:"input_id"`
			Prompt     string `json:"prompt"`
		} `json:"input"`
	}
	if err := json.Unmarshal(claimed.Payload, &claim); err != nil || claim.Delivery.DeliveryID == "" ||
		claim.Delivery.Generation == "" || !strings.Contains(claim.Delivery.Prompt, "Run the Copilot native queue fixture.") {
		t.Fatalf("delivery claim=%s err=%v", claimed.Payload, err)
	}
	externalAssertDeliveryPrompt(t, api, operator, deliveryID, claim.Delivery.Prompt)
	begun := peer.request(t, "delivery.effect_started", map[string]any{
		"generation": claim.Delivery.Generation, "input_id": claim.Delivery.DeliveryID,
	})
	if begun.Error != nil || !bytes.Contains(begun.Payload, []byte(`"accepted":true`)) {
		t.Fatalf("effect start=%s error=%+v", begun.Payload, begun.Error)
	}
	finished := peer.request(t, "delivery.finish", map[string]any{
		"generation": claim.Delivery.Generation, "input_id": claim.Delivery.DeliveryID,
		"outcome": "succeeded", "native_message_id": "native-blackbox-1",
	})
	if finished.Error != nil || !bytes.Contains(finished.Payload, []byte(`"recorded":true`)) {
		t.Fatalf("delivery finish=%s error=%+v", finished.Payload, finished.Error)
	}
	shown := harness.mustRun(t, projectPath, "chat", "delivery", deliveryID, "--json")
	if !strings.Contains(shown, `"state":"succeeded"`) {
		t.Fatalf("finished delivery=%s", shown)
	}
	replayed := peer.request(t, "delivery.finish", map[string]any{
		"generation": claim.Delivery.Generation, "input_id": claim.Delivery.DeliveryID,
		"outcome": "succeeded", "native_message_id": "native-blackbox-1",
	})
	if replayed.Error != nil || !bytes.Contains(replayed.Payload, []byte(`"recorded":true`)) {
		t.Fatalf("exact native receipt replay=%s error=%+v", replayed.Payload, replayed.Error)
	}
	second := peer.request(t, "delivery.claim", map[string]any{})
	if second.Error != nil || !bytes.Contains(second.Payload, []byte(`"input":null`)) {
		t.Fatalf("second claim=%s error=%+v", second.Payload, second.Error)
	}

	shutdownAdmissionJSON := harness.mustRun(t, projectPath, "chat", "send", "--channel", channelID,
		"--to", memberID, "--text", "Exercise the server shutdown boundary.",
		"--priority", "normal", "--json")
	if err := json.Unmarshal([]byte(shutdownAdmissionJSON), &admission); err != nil || len(admission.InitialDeliveries) != 1 {
		t.Fatalf("shutdown delivery admission=%s err=%v", shutdownAdmissionJSON, err)
	}
	shutdownDeliveryID := admission.InitialDeliveries[0].ID
	shutdownClaim := peer.request(t, "delivery.claim", map[string]any{})
	if err := json.Unmarshal(shutdownClaim.Payload, &claim); err != nil || claim.Delivery.DeliveryID == "" {
		t.Fatalf("shutdown claim=%s error=%+v err=%v", shutdownClaim.Payload, shutdownClaim.Error, err)
	}
	externalAssertDeliveryPrompt(t, api, operator, shutdownDeliveryID, claim.Delivery.Prompt)
	if response := peer.request(t, "delivery.effect_started", map[string]any{
		"generation": claim.Delivery.Generation, "input_id": claim.Delivery.DeliveryID,
	}); response.Error != nil {
		t.Fatalf("shutdown effect start failed: %+v", response.Error)
	}
	harness.mustRun(t, projectPath, "server", "down", "--force")
	harness.mustRun(t, projectPath, "server", "up", "-d")
	shutdownShown := harness.mustRun(t, projectPath, "chat", "delivery", shutdownDeliveryID, "--json")
	if !strings.Contains(shutdownShown, `"state":"outcome_unknown"`) || !strings.Contains(shutdownShown, `"code":"server_shutdown"`) {
		t.Fatalf("shutdown delivery=%s", shutdownShown)
	}
}

func TestCopilotBridgeDeliveryLifecycleReconciliationBlackBox(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping connector process fixture in short mode")
	}
	harness := newRuntimeHarness(t)
	projectPath := harness.newProject(t, "copilot-delivery-reconciliation")
	externalSetSendWait(t, projectPath, 120)
	harness.deferDown(t, projectPath)
	harness.mustRun(t, projectPath, "connector", "copilot", "install")
	harness.mustRun(t, projectPath, "server", "up", "-d")
	status := externalStatus(t, harness, projectPath)
	api := newExternalAPIClient(status.SocketPath)
	operator, _ := externalOperator(t, api, true)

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
	sendDelivery := func(memberID, text string) string {
		t.Helper()
		output := harness.mustRun(t, projectPath, "chat", "send", "--channel", channelID,
			"--to", memberID, "--text", text, "--priority", "normal", "--json")
		var admission struct {
			InitialDeliveries []struct {
				ID string `json:"delivery_id"`
			} `json:"recipient_results"`
		}
		if err := json.Unmarshal([]byte(output), &admission); err != nil || len(admission.InitialDeliveries) != 1 {
			t.Fatalf("delivery admission=%s err=%v", output, err)
		}
		return admission.InitialDeliveries[0].ID
	}
	claimedInputIDs := map[string]string{}
	claimAndBegin := func(peer *copilotBridgePeer, deliveryID string) string {
		t.Helper()
		claimed := peer.request(t, "delivery.claim", map[string]any{})
		var result struct {
			Delivery struct {
				Generation string `json:"generation"`
				DeliveryID string `json:"input_id"`
				Prompt     string `json:"prompt"`
			} `json:"input"`
		}
		if claimed.Error != nil || json.Unmarshal(claimed.Payload, &result) != nil || result.Delivery.DeliveryID == "" || result.Delivery.Generation == "" {
			t.Fatalf("delivery claim=%s error=%+v", claimed.Payload, claimed.Error)
		}
		externalAssertDeliveryPrompt(t, api, operator, deliveryID, result.Delivery.Prompt)
		begun := peer.request(t, "delivery.effect_started", map[string]any{
			"generation": result.Delivery.Generation, "input_id": result.Delivery.DeliveryID,
		})
		if begun.Error != nil {
			t.Fatalf("effect start failed: %+v", begun.Error)
		}
		claimedInputIDs[deliveryID] = result.Delivery.DeliveryID
		return result.Delivery.Generation
	}
	memberRevision := func(memberID string) int64 {
		t.Helper()
		code, body := api.request(t, http.MethodGet, "/v1/members/"+memberID, "", operator, nil)
		var member struct {
			Revision int64 `json:"revision"`
		}
		if code != http.StatusOK || json.Unmarshal(body, &member) != nil || member.Revision < 1 {
			t.Fatalf("member status=%d body=%s", code, body)
		}
		return member.Revision
	}
	detach := func(memberID string) {
		t.Helper()
		code, body := api.request(t, http.MethodPost, "/v1/members/"+memberID+":detach-current-session",
			fmt.Sprintf(`{"expected_revision":%d}`, memberRevision(memberID)), operator, nil)
		if code != http.StatusOK {
			t.Fatalf("detach member status=%d body=%s", code, body)
		}
	}

	const firstSubject = "66666666-6666-4666-8666-666666666666"
	first := startCopilotBridgePeer(t, harness.projectBinary(projectPath), projectPath, firstSubject)
	defer first.close(t)
	firstMember := first.onboard(t)
	replacedDelivery := sendDelivery(firstMember, "Replace the logical Teamup session.")
	replacedGeneration := claimAndBegin(first, replacedDelivery)
	detach(firstMember)
	replacedShown := harness.mustRun(t, projectPath, "chat", "delivery", replacedDelivery, "--json")
	if !strings.Contains(replacedShown, `"state":"outcome_unknown"`) || !strings.Contains(replacedShown, `"code":"session_detached"`) {
		t.Fatalf("replaced delivery=%s", replacedShown)
	}
	reattached := first.request(t, "chat.status", map[string]any{})
	if reattached.Error != nil || !bytes.Contains(reattached.Payload, []byte(firstMember)) {
		t.Fatalf("reattach status=%s error=%+v", reattached.Payload, reattached.Error)
	}
	late := first.request(t, "delivery.finish", map[string]any{
		"generation": replacedGeneration, "input_id": claimedInputIDs[replacedDelivery],
		"outcome": "succeeded", "native_message_id": "late-native-receipt",
	})
	if late.Error == nil || !strings.Contains(late.Error.Message, "originating Copilot logical session retired") {
		t.Fatalf("late replacement response=%s error=%+v", late.Payload, late.Error)
	}
	freshDelivery := sendDelivery(firstMember, "Prove the replacement generation accepts new work.")
	freshGeneration := claimAndBegin(first, freshDelivery)
	failed := first.request(t, "delivery.finish", map[string]any{
		"generation": freshGeneration, "input_id": claimedInputIDs[freshDelivery], "outcome": "outcome_unknown",
	})
	if failed.Error != nil {
		t.Fatalf("replacement-generation finish failed: %+v", failed.Error)
	}

	dismissedDelivery := sendDelivery(firstMember, "Exercise actual member dismissal.")
	dismissedGeneration := claimAndBegin(first, dismissedDelivery)
	code, memberBody := api.request(t, http.MethodGet, "/v1/members/"+firstMember, "", operator, nil)
	var current struct {
		Revision int64 `json:"revision"`
	}
	if code != http.StatusOK || json.Unmarshal(memberBody, &current) != nil {
		t.Fatalf("member status=%d body=%s", code, memberBody)
	}
	dismissRequest := fmt.Sprintf(`{"expected_revision":%d,"confirm":true,"options":{"delete_native_session":false},"idempotency_key":"blackbox-dismiss"}`, current.Revision)
	code, dismissalBody := api.request(t, http.MethodPost, "/v1/members/"+firstMember+":dismiss", dismissRequest, operator, nil)
	if code != http.StatusOK || !bytes.Contains(dismissalBody, []byte(`"result":"dismissed"`)) {
		t.Fatalf("dismiss status=%d body=%s", code, dismissalBody)
	}
	dismissedShown := harness.mustRun(t, projectPath, "chat", "delivery", dismissedDelivery, "--json")
	if !strings.Contains(dismissedShown, `"state":"outcome_unknown"`) || !strings.Contains(dismissedShown, `"code":"member_dismissed"`) {
		t.Fatalf("dismissed delivery=%s", dismissedShown)
	}
	dismissedLate := first.request(t, "delivery.finish", map[string]any{
		"generation": dismissedGeneration, "input_id": claimedInputIDs[dismissedDelivery],
		"outcome": "succeeded", "native_message_id": "dismissed-late-receipt",
	})
	if dismissedLate.Error == nil {
		t.Fatal("dismissed member accepted a late native receipt")
	}
	first.close(t)

	const lostSubject = "77777777-7777-4777-8777-777777777777"
	lost := startCopilotBridgePeer(t, harness.projectBinary(projectPath), projectPath, lostSubject)
	defer lost.close(t)
	lostMember := lost.onboard(t)
	lostDelivery := sendDelivery(lostMember, "Kill the bridge after native effect start.")
	_ = claimAndBegin(lost, lostDelivery)
	lost.kill(t)
	executing := harness.mustRun(t, projectPath, "chat", "delivery", lostDelivery, "--json")
	if !strings.Contains(executing, `"state":"executing"`) {
		t.Fatalf("killed bridge unexpectedly reconciled without a lifecycle event: %s", executing)
	}
	detach(lostMember)
	reconciled := harness.mustRun(t, projectPath, "chat", "delivery", lostDelivery, "--json")
	if !strings.Contains(reconciled, `"state":"outcome_unknown"`) || !strings.Contains(reconciled, `"code":"session_detached"`) {
		t.Fatalf("process-loss reconciliation=%s", reconciled)
	}
	resumed := startCopilotBridgePeer(t, harness.projectBinary(projectPath), projectPath, lostSubject)
	defer resumed.close(t)
	if resumedMember := resumed.onboard(t); resumedMember != lostMember {
		t.Fatalf("process-loss resume member=%s want=%s", resumedMember, lostMember)
	}
	lostResponseDelivery := sendDelivery(lostMember, "Commit success while the private response pipe is lost.")
	lostResponseGeneration := claimAndBegin(resumed, lostResponseDelivery)
	resumed.loseResponse(t, "delivery.finish", map[string]any{
		"generation": lostResponseGeneration, "input_id": claimedInputIDs[lostResponseDelivery],
		"outcome": "succeeded", "native_message_id": "native-lost-private-response",
	})
	var lostResponseShown string
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		lostResponseShown = harness.mustRun(t, projectPath, "chat", "delivery", lostResponseDelivery, "--json")
		if strings.Contains(lostResponseShown, `"state":"succeeded"`) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(lostResponseShown, `"state":"succeeded"`) {
		t.Fatalf("lost-response delivery=%s", lostResponseShown)
	}
	// Closing the bridge's stdout can terminate it through SIGPIPE before its
	// deferred session close runs. Reconcile that abrupt process loss explicitly;
	// the already-committed success must remain terminal across the detach.
	detach(lostMember)
	reconnected := startCopilotBridgePeer(t, harness.projectBinary(projectPath), projectPath, lostSubject)
	defer reconnected.close(t)
	if reconnectedMember := reconnected.onboard(t); reconnectedMember != lostMember {
		t.Fatalf("lost-response reconnect member=%s want=%s", reconnectedMember, lostMember)
	}
	claimAfterLoss := reconnected.request(t, "delivery.claim", map[string]any{})
	if claimAfterLoss.Error != nil || !bytes.Contains(claimAfterLoss.Payload, []byte(`"input":null`)) {
		t.Fatalf("terminal delivery was reclaimed after response loss: payload=%s error=%+v", claimAfterLoss.Payload, claimAfterLoss.Error)
	}
}

func TestGeneratedCopilotExtensionRealBridgeNativeEnqueueBlackBox(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping generated extension composition fixture in short mode")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is unavailable")
	}
	harness := newRuntimeHarness(t)
	projectPath := harness.newProject(t, "copilot-generated-composition")
	externalSetSendWait(t, projectPath, 120)
	harness.deferDown(t, projectPath)
	harness.mustRun(t, projectPath, "connector", "copilot", "install")
	harness.mustRun(t, projectPath, "server", "up", "-d")

	moduleDirectory := filepath.Join(projectPath, "node_modules", "@github", "copilot-sdk")
	if err := os.MkdirAll(moduleDirectory, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(moduleDirectory, "package.json"), []byte("{\"type\":\"module\",\"exports\":{\"./extension\":\"./extension.mjs\"}}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	const subject = "88888888-8888-4888-8888-888888888888"
	fakeSDK := strings.Join([]string{
		"import { existsSync, writeFileSync } from 'node:fs';",
		"export async function joinSession(options) {",
		"  const expectedTools = ['teamup_join', 'teamup_status', 'teamup_read_instructions', 'teamup_room_snapshot', 'teamup_history', 'teamup_inbox', 'teamup_send', 'teamup_acknowledge', 'teamup_leave'].sort();",
		"  if (!Array.isArray(options.tools) || JSON.stringify(options.tools.map((tool) => tool.name).sort()) !== JSON.stringify(expectedTools)) throw new Error('missing or unexpected Teamup tools');",
		"  const listeners = new Map();",
		"  const session = {",
		"    sessionId: '" + subject + "',",
		"    log: async (message) => { console.error(message); },",
		"    on: (name, callback) => { listeners.set(name, callback); return () => listeners.delete(name); },",
		"    send: async (input) => {",
		"      writeFileSync(process.env.TEAMUP_COMPOSED_SEND, JSON.stringify(input));",
		"      while (!existsSync(process.env.TEAMUP_COMPOSED_GATE)) await new Promise((resolve) => setTimeout(resolve, 10));",
		"      setTimeout(() => listeners.get('session.shutdown')?.(), 250);",
		"      return 'native-composed-1';",
		"    },",
		"  };",
		"  setTimeout(async () => {",
		"    try {",
		"      const name = 'teamup_join'; const invocation = { sessionId: session.sessionId, toolName: name, toolCallId: 'fixture_join' };",
		"      let permission; const deadline = Date.now() + 5000;",
		"      do { permission = await options.hooks.onPreToolUse({ sessionId: session.sessionId, toolName: name }, invocation); if (permission?.permissionDecision === 'allow') break; await new Promise((resolve) => setTimeout(resolve, 20)); } while (Date.now() < deadline);",
		"      if (permission?.permissionDecision !== 'allow') throw new Error('join root permit unavailable');",
		"      const result = await options.tools.find((tool) => tool.name === name).handler({ idempotency_key: 'composed-join' }, invocation);",
		"      if (JSON.parse(result.textResultForLlm).outcome !== 'joined_ready') throw new Error('fixture join not ready');",
		"    } catch (error) { console.error(error); process.exitCode = 41; listeners.get('session.shutdown')?.(); }",
		"  }, 20);",
		"  return session;",
		"}",
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(moduleDirectory, "extension.mjs"), []byte(fakeSDK), 0o644); err != nil {
		t.Fatal(err)
	}

	resultPath := filepath.Join(projectPath, "composed-send.json")
	gatePath := filepath.Join(projectPath, "composed-send.release")
	managerDirectory := filepath.Join(harness.root, "manager")
	if err := os.Mkdir(managerDirectory, 0o755); err != nil {
		t.Fatal(err)
	}
	buildManager := exec.Command("go", "build", "-o", filepath.Join(managerDirectory, "teamup"), "../teamup")
	buildManager.Dir = "."
	if output, err := buildManager.CombinedOutput(); err != nil {
		t.Fatalf("build test Teamup manager: %v\n%s", err, output)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	extensionPath := filepath.Join(projectPath, ".github", "extensions", "teamup", "extension.mjs")
	command := exec.CommandContext(ctx, node, extensionPath)
	command.Dir = projectPath
	command.Env = append(append([]string{}, harness.env...), "PATH="+managerDirectory+string(os.PathListSeparator)+os.Getenv("PATH"), "TEAMUP_COMPOSED_SEND="+resultPath, "TEAMUP_COMPOSED_GATE="+gatePath)
	stdin, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	var processOutput bytes.Buffer
	command.Stdout, command.Stderr = &processOutput, &processOutput
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = stdin.Close()
		if command.ProcessState == nil {
			_ = command.Process.Kill()
			_ = command.Wait()
		}
	}()

	memberID := ""
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var members struct {
			Members []struct {
				ID          string `json:"id"`
				DisplayName string `json:"display_name"`
			} `json:"members"`
		}
		output, runErr := harness.run(projectPath, nil, "chat", "members", "--json")
		if runErr == nil && json.Unmarshal([]byte(output), &members) == nil {
			for _, member := range members.Members {
				if member.DisplayName == "Copilot worker" {
					memberID = member.ID
				}
			}
		}
		if memberID != "" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if memberID == "" {
		t.Fatalf("generated extension did not attach a member\n%s", processOutput.String())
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
	status := externalStatus(t, harness, projectPath)
	api := newExternalAPIClient(status.SocketPath)
	operator, _ := externalOperator(t, api, true)
	messageBody := fmt.Sprintf(`{"channel_id":%q,"recipient_member_ids":[%q],"priority":"normal","content":{"format":"text/plain","text":"Composed native enqueue."}}`, channelID, memberID)
	var admission struct {
		InitialDeliveries []struct {
			ID string `json:"delivery_id"`
		} `json:"recipient_results"`
	}
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		code, body := api.request(t, http.MethodPost, "/v1/messages", messageBody, operator,
			map[string]string{"Idempotency-Key": "copilot-generated-composed"})
		if code == http.StatusCreated {
			if json.Unmarshal(body, &admission) != nil || len(admission.InitialDeliveries) != 1 {
				t.Fatalf("composed admission=%s", body)
			}
			break
		}
		if code != http.StatusConflict && code != http.StatusUnprocessableEntity {
			t.Fatalf("composed admission status=%d body=%s", code, body)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(admission.InitialDeliveries) != 1 {
		t.Fatalf("generated extension never advertised enqueue support\n%s", processOutput.String())
	}
	deliveryID := admission.InitialDeliveries[0].ID
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(resultPath); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := os.Stat(resultPath); err != nil {
		t.Fatalf("generated extension did not enter session.send: %v\n%s", err, processOutput.String())
	}
	code, executingBody := api.request(t, http.MethodGet, "/v1/deliveries/"+deliveryID, "", operator, nil)
	if code != http.StatusOK || !bytes.Contains(executingBody, []byte(`"state":"executing"`)) || bytes.Contains(executingBody, []byte(`"terminal_at"`)) {
		t.Fatalf("delivery was not committed executing before SDK release: status=%d body=%s", code, executingBody)
	}
	if err := os.WriteFile(gatePath, []byte("release\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(5 * time.Second)
	var deliveryBody []byte
	for time.Now().Before(deadline) {
		code, body := api.request(t, http.MethodGet, "/v1/deliveries/"+deliveryID, "", operator, nil)
		if code == http.StatusOK && bytes.Contains(body, []byte(`"state":"succeeded"`)) {
			deliveryBody = body
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !bytes.Contains(deliveryBody, []byte(`"state":"succeeded"`)) {
		t.Fatalf("composed delivery did not reach native receipt: %s\n%s", deliveryBody, processOutput.String())
	}
	sendData, err := os.ReadFile(resultPath)
	if err != nil {
		t.Fatal(err)
	}
	var send map[string]any
	if json.Unmarshal(sendData, &send) != nil || send["mode"] != "enqueue" || send["source"] != "agent-teamup" || !strings.Contains(fmt.Sprint(send["prompt"]), "Composed native enqueue.") {
		t.Fatalf("composed SDK send=%s", sendData)
	}
	_ = stdin.Close()
	if err := command.Wait(); err != nil {
		t.Fatalf("generated extension shutdown: %v\n%s", err, processOutput.String())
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

	peer := startCopilotBridgePeer(t, harness.projectBinary(projectPath), projectPath, "33333333-3333-4333-8333-333333333333")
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

	peer := startCopilotBridgePeer(t, harness.projectBinary(projectPath), projectPath, "44444444-4444-4444-8444-444444444444")
	defer peer.closeWithCleanupError(t, "delete Teamup session: Teamup API transport failed")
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
	command     *exec.Cmd
	stdin       io.WriteCloser
	stdout      io.ReadCloser
	reader      *bufio.Reader
	stderr      bytes.Buffer
	nextID      int
	memberships []json.RawMessage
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
	selected, err := project.Discover(context.Background(), projectPath)
	if err != nil {
		t.Fatal(err)
	}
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
	hello := fmt.Sprintf(`{"version":1,"kind":"hello","payload":{"session_id":%q,"project_root":%q,"extension_pid":%d,"expected_room_id":%q,"child_generation":1}}`+"\n", subject, projectPath, os.Getpid(), selected.Binding.ProjectID)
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
	selected, err := project.Discover(context.Background(), projectPath)
	if err != nil {
		t.Fatal(err)
	}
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
	hello := fmt.Sprintf(`{"version":1,"kind":"hello","payload":{"session_id":%q,"project_root":%q,"extension_pid":%d,"expected_room_id":%q,"child_generation":1}}`+"\n", subject, projectPath, os.Getpid(), selected.Binding.ProjectID)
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
	return readBlackBoxBridgeResponse(t, func() copilotBridgeFrame { return peer.read(t) }, id, &peer.memberships)
}

func (peer *copilotBridgePeer) onboard(t *testing.T) string {
	t.Helper()
	// Explicit enrollment is setup, not a read of the ordinary context queue.
	frame := peer.request(t, "chat.join", map[string]any{"idempotency_key": fmt.Sprintf("fixture-join-%d", time.Now().UnixNano())})
	if frame.Error != nil {
		t.Fatalf("join failed: %+v", frame.Error)
	}
	var result struct {
		MemberID      string `json:"member_id"`
		NativeSubject string `json:"native_subject"`
		Outcome       string `json:"outcome"`
	}
	if err := json.Unmarshal(frame.Payload, &result); err != nil {
		t.Fatal(err)
	}
	if result.MemberID == "" || result.NativeSubject != "" || result.Outcome != "joined_ready" {
		t.Fatalf("join payload = %s", frame.Payload)
	}
	if len(peer.memberships) == 0 {
		t.Fatal("explicit join emitted no membership event")
	}
	return result.MemberID
}

func (peer *copilotBridgePeer) close(t *testing.T) {
	peer.closeWithCleanupError(t, "")
}

func (peer *copilotBridgePeer) closeWithCleanupError(t *testing.T, want string) {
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
		if want != "" {
			if err == nil || !strings.Contains(peer.stderr.String(), want) {
				t.Fatalf("expected retained cleanup error %q: err=%v stderr=%s", want, err, peer.stderr.String())
			}
		} else if err != nil {
			t.Fatalf("bridge close: %v stderr=%s", err, peer.stderr.String())
		}
	case <-time.After(5 * time.Second):
		_ = peer.command.Process.Kill()
		t.Fatal("bridge did not close")
	}
	peer.command = nil
}

func (peer *copilotBridgePeer) kill(t *testing.T) {
	t.Helper()
	if peer.command == nil {
		return
	}
	if err := peer.command.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = peer.stdin.Close()
	if err := peer.command.Wait(); err == nil {
		t.Fatal("killed bridge exited successfully")
	}
	peer.command = nil
}

func (peer *copilotBridgePeer) loseResponse(t *testing.T, method string, payload any) {
	t.Helper()
	if peer.command == nil {
		t.Fatal("cannot lose a response from a stopped bridge")
	}
	peer.nextID++
	encodedPayload, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if err := peer.stdout.Close(); err != nil {
		t.Fatal(err)
	}
	line := fmt.Sprintf(`{"version":1,"kind":"request","id":"lost-%d","method":%q,"payload":%s}`+"\n", peer.nextID, method, encodedPayload)
	if _, err := io.WriteString(peer.stdin, line); err != nil {
		t.Fatal(err)
	}
	// Keep the request stream open until the committed response is lost.
	// Closing it now races EOF cancellation against the receipt request itself.
	defer peer.stdin.Close()
	done := make(chan error, 1)
	go func() { done <- peer.command.Wait() }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("bridge reported success after its private response pipe was closed")
		}
	case <-time.After(5 * time.Second):
		_ = peer.command.Process.Kill()
		t.Fatal("bridge did not exit after losing its private response pipe")
	}
	peer.command = nil
}
