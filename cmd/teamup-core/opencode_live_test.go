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
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLiveOpenCodePersistentNormalPriorityDelivery(t *testing.T) {
	if os.Getenv("TEAMUP_RUN_OPENCODE_NATIVE_LIVE") != "1" {
		t.Skip("set TEAMUP_RUN_OPENCODE_NATIVE_LIVE=1 to run the OpenCode native-delivery gate (free model)")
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
	installOpenCodeConnector(t, harness, projectPath)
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
	// Server logs go to the captured file, so a failed gate shows what OpenCode
	// did with each native input (execution, model routing, inbox delivery).
	command := exec.Command("opencode", "serve", "--hostname", "127.0.0.1", "--port", fmt.Sprint(port), "--print-logs", "--log-level", "info")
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
			select {
			case <-waited:
			case <-time.After(10 * time.Second):
				retainScratchOnCleanupFailure(t, harness, "opencode serve (pid %d) was not reaped after kill", command.Process.Pid)
			}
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

	ownSession := func(id string) {
		t.Cleanup(func() {
			// The body may already have deleted it; anything else is a failed
			// owned cleanup, and the scratch area is kept.
			if err := ownedDeleteError("OpenCode session "+id, api(http.MethodDelete, "/api/session/"+id, nil, nil)); err != nil {
				retainScratchOnCleanupFailure(t, harness, "%v", err)
			}
		})
	}
	// A delivered input resumes the session, so every session pins the free
	// test model; OpenCode's own default is not under test control. Cleanup
	// ownership is taken before the model check, so a failed check never
	// leaks the session.
	model := openCodeModelRef(t)
	createNativeSession := func(title string) string {
		t.Helper()
		id, err := createOwnedSession(func() (string, error) {
			status, body, err := openCodeRequest(client, http.MethodPost, baseURL+"/api/session", password, map[string]any{
				"title": title, "location": map[string]string{"directory": projectPath}, "model": model,
			})
			var created struct {
				Data struct {
					ID string `json:"id"`
				} `json:"data"`
			}
			_ = json.Unmarshal(body, &created)
			if err == nil && status >= 400 && status < 500 {
				// The server rejected the request; no session was created.
				return created.Data.ID, fmt.Errorf("%w: status=%d body=%.2000s", errCreateRejected, status, body)
			}
			if err != nil || status != http.StatusOK || created.Data.ID == "" {
				return created.Data.ID, fmt.Errorf("create OpenCode session: status=%d err=%v body=%.2000s", status, err, body)
			}
			return created.Data.ID, nil
		}, ownSession, func(err error) {
			retainScratchOnCleanupFailure(t, harness, "OpenCode session ownership unknown after an ambiguous create: %v", err)
		}, func(id string) error {
			status, body, err := openCodeRequest(client, http.MethodGet, baseURL+"/api/session/"+id, password, nil)
			if err != nil {
				return err
			}
			return checkOpenCodeSessionModel(status, body, id, model["providerID"], model["id"])
		})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	sessionID := createNativeSession("Teamup native delivery gate")
	// Joining is deliberate: enroll this exact session before its plugin
	// bridge starts, so the bridge's one startup reattach attaches it.
	joinOpenCodeSession(t, harness, projectPath, sessionID, "opencode-native-first")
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
	// The bridge reports ready before it attaches; its one startup reattach
	// then attaches the joined session, so allow for that asynchronous step.
	deadline = time.Now().Add(15 * time.Second)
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
				serveLog, _ := os.ReadFile(logFile.Name())
				t.Fatalf("persistent OpenCode member did not become online\nmembers=%s\nenrolled=%+v\nopencode serve log tail=%s",
					harness.mustRun(t, projectPath, "chat", "members", "--json"), readJoinedMembers(t, projectPath, "opencode"), tailBytes(serveLog, 8<<10))
			}
			time.Sleep(25 * time.Millisecond)
		}
	}
	secondSessionID := createNativeSession("Teamup second root isolation gate")
	joinOpenCodeSession(t, harness, projectPath, secondSessionID, "opencode-native-second")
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
	// Three separate proofs: a validated queue receipt proves admission; for
	// the priority input, the retained input receipt must show an applied
	// native steer (the bridge records it only after OpenCode's
	// inbox.delivered for the exact message), since a bare succeeded delivery
	// does not reveal the route; an attributed reply proves the model
	// consumed it.
	const noTools = " Do not call any tool; reply in one short sentence."
	for _, deliveryTest := range []struct{ priority, marker string }{
		{"normal", "OpenCode normal native queue gate." + noTools},
		{"priority", "OpenCode best-effort priority native gate. Call the Teamup send tool once to reply to this exact message (reply_to_message_id set to its ID) to its sender in the same channel, with text exactly OPENCODE_PRIORITY_CONSUMED and idempotency_key opencode-priority-consumed."},
		{"normal", "OpenCode second normal native queue gate." + noTools},
	} {
		admissionJSON := harness.mustRun(t, projectPath, "chat", "send", "--channel", channelID,
			"--to", memberID, "--text", deliveryTest.marker, "--priority", deliveryTest.priority, "--json")
		var admission struct {
			Message struct {
				ID             string `json:"id"`
				SenderMemberID string `json:"sender_member_id"`
			} `json:"message"`
			RecipientResults []struct {
				DeliveryID     *string                           `json:"delivery_id"`
				Disposition    string                            `json:"disposition"`
				QueueLocation  *string                           `json:"queue_location"`
				PriorityResult *struct{ Action, Outcome string } `json:"priority_result"`
				Reason         *struct{ Code string }            `json:"reason"`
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
				// A busy member (its model is working on an earlier input)
				// holds a normal input in Teamup's queue; it must still reach
				// succeeded below once the member is idle again.
				heldWhileBusy := receipt.QueueLocation != nil && *receipt.QueueLocation == "teamup" &&
					receipt.Reason != nil && receipt.Reason.Code == "recipient_busy" && deliveryTest.priority == "normal"
				if !heldWhileBusy && (receipt.QueueLocation == nil || *receipt.QueueLocation != "native") {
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
		// A queued input succeeds on its receipt; a steer waits for the
		// running turn's next step boundary, which a free model reaches slowly.
		deadline = time.Now().Add(3 * time.Minute)
		for {
			shown := harness.mustRun(t, projectPath, "chat", "delivery", *receipt.DeliveryID, "--json")
			if strings.Contains(shown, `"state":"succeeded"`) {
				break
			}
			if strings.Contains(shown, `"state":"failed"`) || strings.Contains(shown, `"state":"outcome_unknown"`) || time.Now().After(deadline) {
				serveLog, _ := os.ReadFile(logFile.Name())
				// OpenCode's own view of the session: what its inbox holds,
				// which messages it recorded, and whether it is executing.
				native := ""
				for _, path := range []string{"/api/session/" + sessionID + "/inbox", "/api/session/" + sessionID + "/message", "/api/session/active"} {
					native += fmt.Sprintf("\nGET %s -> %s", path, rawOpenCodeGet(client, baseURL+path, password))
				}
				t.Fatalf("OpenCode %s native input did not succeed: %s\nmembers=%s%s\nopencode serve log tail=%s", deliveryTest.priority, shown,
					harness.mustRun(t, projectPath, "chat", "members", "--json"), native, tailBytes(serveLog, 24<<10))
			}
			time.Sleep(25 * time.Millisecond)
		}
		if deliveryTest.priority != "priority" {
			continue
		}
		if err := checkAppliedSteerReceipt(readInputReceiptForDelivery(t, projectPath, *receipt.DeliveryID)); err != nil {
			t.Fatalf("the priority input's native steer application is not established: %v", err)
		}
		deadline = time.Now().Add(4 * time.Minute)
		for {
			history := []byte(harness.mustRun(t, projectPath, "chat", "history", "--limit", "100", "--json"))
			if _, err := findLiveMessage(history, "OPENCODE_PRIORITY_CONSUMED", memberID, channelID, []string{admission.Message.SenderMemberID}, &admission.Message.ID); err == nil {
				break
			} else if time.Now().After(deadline) {
				t.Fatalf("no attributed reply to the priority input %s: %v\nGET message -> %s", admission.Message.ID, err,
					rawOpenCodeGet(client, baseURL+"/api/session/"+sessionID+"/message", password))
			}
			time.Sleep(500 * time.Millisecond)
		}
	}
	// Every model turn in the session ran on the pinned model.
	if status, body, err := openCodeRequest(client, http.MethodGet, baseURL+"/api/session/"+sessionID+"/message", password, nil); err != nil {
		t.Fatal(err)
	} else if err := checkOpenCodeTurnsModel(status, body, model["providerID"], model["id"]); err != nil {
		t.Fatal(err)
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
	installOpenCodeConnector(t, harness, projectPath)
	harness.mustRun(t, projectPath, "server", "up", "-d")
	// Owned cleanup, registered before any session exists: every session this
	// test created is deleted on every exit path, and a failed delete fails.
	created := map[string]bool{}
	cleanupUnknown := "" // set when a run's sessions could not all be identified
	t.Cleanup(func() {
		var steps []func() error
		for sessionID := range created {
			sessionID := sessionID
			steps = append(steps, func() error {
				output, err := runBounded(30*time.Second, projectPath, replaceEnvironment(harness.env, []string{"PWD=" + projectPath}, "PWD"),
					"opencode", "session", "delete", "--standalone", sessionID)
				if err != nil {
					return fmt.Errorf("delete OpenCode session %s: %v\n%s", sessionID, err, tailBytes(output, 4<<10))
				}
				return nil
			})
		}
		errs := runCleanupSteps(steps...)
		if cleanupUnknown != "" {
			errs = append(errs, fmt.Errorf("OpenCode session ownership unknown: %s", cleanupUnknown))
		}
		if len(errs) > 0 {
			retainScratchOnCleanupFailure(t, harness, "incomplete OpenCode cleanup: %v", errs)
		}
	})
	run := func(arguments ...string) openCodeTrace {
		t.Helper()
		output, runErr := runOpenCodeCommandResult(harness, projectPath, append([]string{"run", "--standalone", "--format", "json", "--model", openCodeLiveModel()}, arguments...)...)
		// Record every session any decodable line names, for cleanup, before
		// judging the run; the strict parser below is the only evidence.
		for _, id := range openCodeSessionsForCleanup([]byte(output)) {
			created[id] = true
		}
		trace, parseErr := parseOpenCodeTrace([]byte(output))
		if parseErr != nil {
			cleanupUnknown = parseErr.Error()
		}
		if runErr != nil {
			t.Fatalf("opencode run: %v\nevents:\n%s\noutput tail:\n%s", runErr, summarizeOpenCodeEvents([]byte(output)), tailBytes([]byte(output), 4<<10))
		}
		if parseErr != nil {
			t.Fatalf("INCONCLUSIVE: %v", parseErr)
		}
		if len(trace.Sessions) != 1 {
			t.Fatalf("one OpenCode run reported sessions %v, want exactly one", trace.Sessions)
		}
		return trace
	}
	roster, err := decodeLiveRoster([]byte(harness.mustRun(t, projectPath, "chat", "members", "--json")),
		[]byte(harness.mustRun(t, projectPath, "chat", "channels", "--json")), false)
	if err != nil {
		t.Fatalf("disposable room before join: %v", err)
	}

	// The model joins deliberately with the teamup join tool, then sends.
	first := run("First call teamup.join with idempotency_key open-code-live-join. Then use teamup.status and teamup.room_snapshot. Find the human member and the global channel, then call teamup.send once with idempotency_key first-open-code-message and text exactly OPENCODE_LIVE_FIRST. Do not modify project files.")
	firstSession := first.Sessions[0]
	if first.teamupCalls("join") != 1 {
		t.Fatalf("INCONCLUSIVE: the join turn's trace shows %d teamup join calls (tools %v); the trace cannot calibrate a no-rejoin check", first.teamupCalls("join"), first.Tools)
	}
	joined := readJoinedMembers(t, projectPath, "opencode")
	if len(joined) != 1 || joined[0].Subject != firstSession || joined[0].Intents != 1 {
		t.Fatalf("after the model's join, enrolled OpenCode members = %+v, want one for %s with one join", joined, firstSession)
	}
	member := joined[0]
	history := []byte(harness.mustRun(t, projectPath, "chat", "history", "--limit", "100", "--json"))
	if _, err := findLiveMessage(history, "OPENCODE_LIVE_FIRST", member.MemberID, roster.globalID, []string{roster.humanID}, nil); err != nil {
		t.Fatalf("first OpenCode send: %v", err)
	}

	// A resumed session reattaches as the same member and does not join again.
	resumed := run("--session", firstSession, "Do not call teamup.join. Use teamup.status and teamup.room_snapshot, then send the human member text exactly OPENCODE_LIVE_RESUME in the global channel with idempotency_key resume-open-code-message. Do not modify project files.")
	if id := resumed.Sessions[0]; id != firstSession {
		t.Fatalf("resume ran in session %s, want %s", id, firstSession)
	}
	if calls := resumed.teamupCalls("join"); calls != 0 {
		t.Fatalf("the resumed turn called teamup join %d times: %v", calls, resumed.Tools)
	}
	if after := readJoinedMembers(t, projectPath, "opencode"); len(after) != 1 || after[0] != member {
		t.Fatalf("resume changed the enrolled member or its joins: before=%+v after=%+v", member, after)
	}
	history = []byte(harness.mustRun(t, projectPath, "chat", "history", "--limit", "100", "--json"))
	if _, err := findLiveMessage(history, "OPENCODE_LIVE_RESUME", member.MemberID, roster.globalID, []string{roster.humanID}, nil); err != nil {
		t.Fatalf("resumed OpenCode send: %v", err)
	}

	// A second session that never joins stays outside the room; its refused
	// status call is attributed through the trace.
	other := run("Call teamup.status once. Do not call teamup.join or any other Teamup tool. Do not modify project files.")
	if id := other.Sessions[0]; id == firstSession {
		t.Fatalf("the isolation turn reused the joined session %s", id)
	}
	if other.teamupCalls("status") == 0 || other.teamupCalls("join") != 0 {
		t.Fatalf("the unjoined turn's trace shows tools %v, want a status call and no join", other.Tools)
	}
	if after := readJoinedMembers(t, projectPath, "opencode"); len(after) != 1 || after[0] != member {
		t.Fatalf("an unjoined OpenCode session changed enrollment: %+v", after)
	}
}

// joinOpenCodeSession records an explicit join for an exact OpenCode session
// through the core API, without a model turn.
func joinOpenCodeSession(t *testing.T, harness *runtimeHarness, projectPath, sessionID, key string) {
	t.Helper()
	client := newExternalAPIClient(externalStatus(t, harness, projectPath).SocketPath)
	body, _ := json.Marshal(map[string]any{"adapter_id": "teamup.opencode", "adapter_version": "1", "subject_namespace": "opencode",
		"subject_value": sessionID, "display_name": "OpenCode " + sessionID[:8],
		// The same description the bridge's profile carries: join sets it.
		"description": "OpenCode persistent project-plugin conversation", "idempotency_key": key})
	if code, data := client.request(t, http.MethodPost, "/v1/sessions/agent:join", string(body), "", nil); code != http.StatusOK {
		t.Fatalf("join OpenCode session %s: status=%d body=%s", sessionID, code, data)
	}
}

// installOpenCodeConnector installs through the test-owned manager, as a real
// install does, so the plugin spawns that absolute manager rather than a bare
// "teamup" the isolated PATH cannot resolve.
func installOpenCodeConnector(t *testing.T, harness *runtimeHarness, projectPath string) {
	t.Helper()
	manager := testTeamupManager(t)
	if output, err := harness.run(projectPath, []string{"TEAMUP_MANAGER_EXECUTABLE=" + manager}, "connector", "opencode", "install"); err != nil {
		t.Fatalf("install OpenCode connector: %v\n%s", err, output)
	}
	plugin, err := os.ReadFile(filepath.Join(projectPath, ".opencode", "plugins", "teamup.js"))
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(manager)
	if !bytes.Contains(plugin, []byte("const teamupExecutable = "+string(encoded)+";")) {
		t.Fatalf("installed OpenCode plugin does not spawn the test manager %s", manager)
	}
}

// openCodeRequest performs one bounded OpenCode API request and returns its
// status and (bounded) body without failing the test.
func openCodeRequest(client *http.Client, method, url, password string, input any) (int, []byte, error) {
	var body io.Reader
	if input != nil {
		encoded, err := json.Marshal(input)
		if err != nil {
			return 0, nil, err
		}
		body = bytes.NewReader(encoded)
	}
	request, err := http.NewRequest(method, url, body)
	if err != nil {
		return 0, nil, err
	}
	request.SetBasicAuth("opencode", password)
	if input != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := client.Do(request)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	return response.StatusCode, data, err
}

// rawOpenCodeGet returns one bounded OpenCode API response for a failure
// diagnostic; it never fails the test itself.
func rawOpenCodeGet(client *http.Client, url, password string) string {
	status, body, err := openCodeRequest(client, http.MethodGet, url, password, nil)
	if err != nil {
		return err.Error()
	}
	return fmt.Sprintf("%d %.16384s", status, body)
}

// openCodeModelRef is the live model as OpenCode's session model reference.
func openCodeModelRef(t *testing.T) map[string]string {
	t.Helper()
	provider, model, ok := strings.Cut(openCodeLiveModel(), "/")
	if !ok || provider == "" || model == "" {
		t.Fatalf("OpenCode live model %q is not provider/model", openCodeLiveModel())
	}
	return map[string]string{"providerID": provider, "id": model}
}

func openCodeLiveModel() string {
	if model := os.Getenv("TEAMUP_OPENCODE_LIVE_MODEL"); model != "" {
		return model
	}
	// A free Zen model that answered a probe on 2026-10-08 (ling-3.1-flash-free
	// had no provider route that day); free models rotate, so an override
	// names an exact replacement.
	return "opencode/big-pickle"
}

// runOpenCodeCommandResult runs one bounded OpenCode command and returns its
// stdout even on failure, so a caller can record what it created first.
func runOpenCodeCommandResult(harness *runtimeHarness, projectPath string, arguments ...string) (string, error) {
	// Free models are slow and retry upstream errors; a run is still bounded.
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	command := exec.CommandContext(ctx, "opencode", arguments...)
	command.Dir = projectPath
	// OpenCode 2.0.10 resolves the project from PWD rather than solely from the
	// process working directory. Keep both values aligned so tests and future
	// launchers cannot silently attach a native session to the wrong project.
	command.Env = replaceEnvironment(harness.env, []string{"PWD=" + projectPath}, "PWD")
	command.WaitDelay = 5 * time.Second
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := command.Run(); err != nil {
		return stdout.String(), fmt.Errorf("opencode %v: %w; stderr=%s", arguments, err, tailBytes(stderr.Bytes(), 4<<10))
	}
	return stdout.String(), nil
}
