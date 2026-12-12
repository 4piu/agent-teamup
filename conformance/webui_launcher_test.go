//go:build linux

package conformance

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const webUIBrowserQuery = "?tab=0123456789abcdef0123456789abcdef&load=11111111111111111111111111111111"

func TestWebUILauncherBoundaryAndLifecycle(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Web UI process conformance in short mode")
	}
	harness := newConformanceHarness(t)
	// Longer than the 10s/3 activity interval: a live lease keeps this private room awake.
	harness.env = replaceEnvironment(harness.env, "TEAMUP_TEST_IDLE_TIMEOUT=30s")
	userPrefix := filepath.Join(environmentValue(harness.env, "HOME"), ".local")
	binDirectory := filepath.Join(userPrefix, "bin")
	pluginDirectory := filepath.Join(userPrefix, "lib", "teamup", "plugins", "webui")
	if err := os.MkdirAll(binDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(pluginDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	stagedBinary := filepath.Join(harness.root, "staged-teamup-webui")
	buildBinary(t, filepath.Join("..", "plugins", "webui"), stagedBinary, "./cmd/teamup-webui")
	webUIBinary := filepath.Join(pluginDirectory, "teamup-webui")
	installRootlessArtifact(t, stagedBinary, webUIBinary, 0o700)

	// The launcher invokes a fixed argv without a shell. This same-name
	// fixture stands in for the desktop opener so no real browser starts; it
	// records the address it was given.
	opener := filepath.Join(binDirectory, "xdg-open")
	openerScript := "#!/bin/sh\nset -eu\numask 077\nprintf '%s' \"$1\" > \"$XDG_RUNTIME_DIR/teamup-webui-url\"\n"
	if err := os.WriteFile(opener, []byte(openerScript), 0o700); err != nil {
		t.Fatal(err)
	}
	harness.env = replaceEnvironment(harness.env, "PATH="+binDirectory+":"+os.Getenv("PATH"))

	manifestPath := filepath.Join(pluginDirectory, "manifest.json")
	installRootlessArtifact(t, filepath.Join("..", "plugins", "webui", "manifest.json"), manifestPath, 0o600)
	installWebUISettingsFiles(t, pluginDirectory)
	project := harness.project(t, "webui-project")
	harness.installBundle(t, project, manifestPath)
	command := exec.Command(harness.executableFor(project), "open")
	command.Dir, command.Env = project, harness.env
	var commandOutput syncedOutput
	command.Stdout, command.Stderr = &commandOutput, &commandOutput
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	commandDone := make(chan error, 1)
	go func() { commandDone <- command.Wait() }()
	waited := false
	t.Cleanup(func() {
		if !waited && command.Process != nil {
			_ = command.Process.Signal(syscall.SIGTERM)
			select {
			case <-commandDone:
				waited = true
			case <-time.After(5 * time.Second):
				_ = command.Process.Kill()
				<-commandDone
				waited = true
			}
		}
	})

	// Redirected output carries the address and pairing code as plain lines.
	address, code := waitWebUIPairingStatus(t, &commandOutput)
	parsed, err := url.Parse(address)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Scheme != "http" || parsed.Hostname() != "127.0.0.1" || parsed.Port() == "" || parsed.Path != "/" || parsed.RawQuery != "" || parsed.Fragment != "" ||
		strings.Contains(commandOutput.String(), "\x1b") {
		t.Fatalf("unexpected Web UI address %q, output %q", address, commandOutput.String())
	}
	if opened := waitWebUILaunchURL(t, filepath.Join(environmentValue(harness.env, "XDG_RUNTIME_DIR"), "teamup-webui-url")); opened != address {
		t.Fatalf("browser opened %q, printed %q", opened, address)
	}
	origin := parsed.Scheme + "://" + parsed.Host
	entryURL := strings.TrimSuffix(address, "/")
	assertNotListeningOnNonLoopback(t, parsed.Port())

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Jar: jar, Timeout: 3 * time.Second}
	indexResponse := webUIRequest(t, client, http.MethodGet, entryURL+"/", "", nil, nil)
	indexBody := readWebUIBody(t, indexResponse)
	if indexResponse.StatusCode != http.StatusOK || bytes.Contains(indexBody, []byte(code)) || bytes.Contains(indexBody, []byte("session_handle")) {
		t.Fatalf("unsafe Web UI index status=%d body=%q", indexResponse.StatusCode, indexBody)
	}

	badHostRequest, err := http.NewRequest(http.MethodGet, entryURL+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	badHostRequest.Host = "localhost:" + parsed.Port()
	badHostResponse, err := client.Do(badHostRequest)
	if err != nil {
		t.Fatal(err)
	}
	badHostBody := readWebUIBody(t, badHostResponse)
	if badHostResponse.StatusCode != http.StatusMisdirectedRequest {
		t.Fatalf("invalid Host status=%d body=%q", badHostResponse.StatusCode, badHostBody)
	}

	jsonHeaders := map[string]string{"Content-Type": "application/json", "Origin": origin}
	plainClient := &http.Client{Timeout: 3 * time.Second}
	// The fragment sign-in entry is gone, with no fallback.
	removedResponse := webUIRequest(t, plainClient, http.MethodPost, entryURL+"/bootstrap", "", []byte(`{"secret":"`+strings.Repeat("A", 43)+`"}`), jsonHeaders)
	removedBody := readWebUIBody(t, removedResponse)
	if removedResponse.StatusCode != http.StatusNotFound {
		t.Fatalf("removed bootstrap entry status=%d body=%q", removedResponse.StatusCode, removedBody)
	}
	entryResponse := webUIRequest(t, plainClient, http.MethodGet, entryURL+"/entry", "", nil, nil)
	entryBody := readWebUIBody(t, entryResponse)
	if entryResponse.StatusCode != http.StatusOK || !bytes.Contains(entryBody, []byte(`"public_prefix":"/"`)) || bytes.Contains(entryBody, []byte("/c/")) {
		t.Fatalf("public entry status=%d body=%q", entryResponse.StatusCode, entryBody)
	}
	wrongResponse := webUIRequest(t, plainClient, http.MethodPost, entryURL+"/pair", "", []byte(`{"name":"Wrong","code":"0000-0000"}`), jsonHeaders)
	wrongBody := readWebUIBody(t, wrongResponse)
	if wrongResponse.StatusCode != http.StatusForbidden || !bytes.Contains(wrongBody, []byte("pairing_code_invalid")) {
		t.Fatalf("wrong pairing code status=%d body=%q", wrongResponse.StatusCode, wrongBody)
	}
	pairPayload := []byte(`{"name":"Conformance browser","code":` + strconv.Quote(strings.ToLower(code)) + `}`)
	pairResponse := webUIRequest(t, client, http.MethodPost, entryURL+"/pair", "", pairPayload, jsonHeaders)
	pairBody := readWebUIBody(t, pairResponse)
	var paired struct {
		ClientID          string `json:"client_id"`
		AuthenticatedPath string `json:"authenticated_path"`
	}
	if pairResponse.StatusCode != http.StatusOK || json.Unmarshal(pairBody, &paired) != nil || !strings.HasPrefix(paired.AuthenticatedPath, "/c/") || paired.ClientID == "" {
		t.Fatalf("pair status=%d body=%q", pairResponse.StatusCode, pairBody)
	}
	// The used code is consumed.
	reusedResponse := webUIRequest(t, plainClient, http.MethodPost, entryURL+"/pair", "", pairPayload, jsonHeaders)
	if reusedBody := readWebUIBody(t, reusedResponse); reusedResponse.StatusCode != http.StatusForbidden {
		t.Fatalf("reused pairing code status=%d body=%q", reusedResponse.StatusCode, reusedBody)
	}
	baseURL := origin + strings.TrimSuffix(paired.AuthenticatedPath, "/")
	if entryScope, _ := url.Parse(address); len(jar.Cookies(entryScope)) != 0 {
		t.Fatal("the browser credential reaches the public entry")
	}

	sessionResponse := webUIRequest(t, client, http.MethodGet, baseURL+"/browser-session", "", nil, nil)
	sessionBody := readWebUIBody(t, sessionResponse)
	if sessionResponse.StatusCode != http.StatusOK || !bytes.Contains(sessionBody, []byte(`"activation_required":true`)) {
		t.Fatalf("locator probe status=%d body=%q", sessionResponse.StatusCode, sessionBody)
	}
	csrfToken := activateWebUIBrowser(t, client, baseURL, origin)
	if bytes.Contains([]byte(commandOutput.String()), []byte(csrfToken)) {
		t.Fatal("the CSRF token reached the terminal")
	}

	deniedResponse := webUIRequest(t, client, http.MethodPost, baseURL+"/api/v1/sessions/operator"+webUIBrowserQuery, "", []byte(`{"attach_human":true}`), map[string]string{
		"Content-Type": "application/json", "Origin": origin, "X-Teamup-CSRF": csrfToken,
	})
	deniedBody := readWebUIBody(t, deniedResponse)
	if deniedResponse.StatusCode != http.StatusNotFound {
		t.Fatalf("privileged route status=%d body=%q", deniedResponse.StatusCode, deniedBody)
	}
	wrongOriginResponse := webUIRequest(t, client, http.MethodPost, baseURL+"/api/v1/channels"+webUIBrowserQuery, "", []byte(`{"name":"blocked"}`), map[string]string{
		"Content-Type": "application/json", "Origin": "http://localhost:" + parsed.Port(), "X-Teamup-CSRF": csrfToken,
	})
	wrongOriginBody := readWebUIBody(t, wrongOriginResponse)
	if wrongOriginResponse.StatusCode != http.StatusForbidden {
		t.Fatalf("wrong Origin status=%d body=%q", wrongOriginResponse.StatusCode, wrongOriginBody)
	}
	createResponse := webUIRequest(t, client, http.MethodPost, baseURL+"/api/v1/channels"+webUIBrowserQuery, "", []byte(`{"name":"webui-proof"}`), map[string]string{
		"Authorization": "TeamupSession browser-must-not-control-this",
		"Content-Type":  "application/json", "Origin": origin, "X-Teamup-CSRF": csrfToken,
		"Idempotency-Key": "webui-creates-worker",
	})
	createBody := readWebUIBody(t, createResponse)
	if createResponse.StatusCode != http.StatusCreated {
		t.Fatalf("authorized browser mutation status=%d body=%q", createResponse.StatusCode, createBody)
	}

	snapshotResponse := webUIRequest(t, client, http.MethodGet, baseURL+"/api/v1/snapshot"+webUIBrowserQuery, "", nil, map[string]string{
		"Authorization": "TeamupSession browser-must-not-control-this",
	})
	snapshotBody := readWebUIBody(t, snapshotResponse)
	if snapshotResponse.StatusCode != http.StatusOK || bytes.Contains(snapshotBody, []byte("session_handle")) || bytes.Contains(snapshotBody, []byte("socket_path")) {
		t.Fatalf("unsafe browser snapshot status=%d body=%q", snapshotResponse.StatusCode, snapshotBody)
	}
	var snapshot struct {
		ThroughSequence int64 `json:"through_sequence"`
		Caller          struct {
			Role     string `json:"role"`
			MemberID string `json:"member_id"`
		} `json:"caller"`
		Members []struct {
			ID       string `json:"id"`
			Kind     string `json:"kind"`
			Presence string `json:"presence"`
		} `json:"members"`
	}
	if err := json.Unmarshal(snapshotBody, &snapshot); err != nil || snapshot.Caller.Role != "operator" || snapshot.Caller.MemberID == "" || !snapshotMemberOnline(snapshot.Members, snapshot.Caller.MemberID) {
		t.Fatalf("Web UI did not attach one online human: body=%s err=%v", snapshotBody, err)
	}

	// The removed auxiliary stream stays visibly unavailable.
	removedPresence := webUIRequest(t, client, http.MethodGet, baseURL+"/browser-presence"+webUIBrowserQuery, "", nil, map[string]string{"Origin": origin})
	if body := readWebUIBody(t, removedPresence); removedPresence.StatusCode != http.StatusNotFound {
		t.Fatalf("removed presence route status=%d body=%q", removedPresence.StatusCode, body)
	}
	firstStream := openWebUIEvents(t, client, baseURL, origin, "0123456789abcdef0123456789abcdef")
	secondStream := openWebUIEvents(t, client, baseURL, origin, "fedcba9876543210fedcba9876543210")
	assertWebUIHumanOnline := func(want bool) {
		t.Helper()
		members := decodeObject(t, harness.run(t, project, "members", "--json"))
		values, _ := members["members"].([]any)
		for _, value := range values {
			member, _ := value.(map[string]any)
			if member["id"] == snapshot.Caller.MemberID {
				if (member["presence"] == "online") != want {
					t.Fatalf("Web UI human online=%v, want %v: %#v", member["presence"], want, member)
				}
				return
			}
		}
		t.Fatalf("Web UI human missing: %#v", members)
	}
	assertWebUIHumanOnline(true)
	if err := firstStream.Close(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if err := syscall.Kill(command.Process.Pid, 0); err != nil {
		t.Fatalf("closing one of two tabs stopped Web UI: %v", err)
	}
	assertWebUIHumanOnline(true)
	// Renew the surviving tab using its actual identity. This establishes the
	// last lease deadline; passive status/member reads below never renew it.
	renewal := webUIRequest(t, client, http.MethodPost, baseURL+"/browser-session:alive", "", []byte(`{"tab":"fedcba9876543210fedcba9876543210","load":"11111111111111111111111111111111"}`), map[string]string{"Content-Type": "application/json", "Origin": origin, "X-Teamup-CSRF": csrfToken})
	if body := readWebUIBody(t, renewal); renewal.StatusCode != http.StatusOK {
		t.Fatalf("renew surviving tab status=%d body=%q", renewal.StatusCode, body)
	}
	lastRenewal := time.Now()
	if err := secondStream.Close(); err != nil {
		t.Fatal(err)
	}

	// The launcher never stops on its own: closing the last tab leaves it
	// running until the user presses Ctrl-C. Waiting past the removed
	// 10-second final-tab grace makes this fail if that self-exit returns.
	select {
	case err := <-commandDone:
		waited = true
		t.Fatalf("Web UI stopped on its own after the last tab closed: %v\n%s", err, commandOutput.String())
	case <-time.After(12 * time.Second):
	}
	// closing streams does not cancel their leases. The periodic use
	// still advances after both closes; once the final 180s lease expires,
	// the human is offline and use stops, while the launcher remains running.
	assertWebUIHumanOnline(true)
	status := decodeObject(t, harness.run(t, project, "status", "--json"))
	firstUse, ok := status["last_use_at"].(string)
	if !ok || firstUse == "" {
		t.Fatalf("live lease has no activity: %#v", status)
	}
	time.Sleep(4 * time.Second)
	status = decodeObject(t, harness.run(t, project, "status", "--json"))
	if status["last_use_at"] == firstUse {
		t.Fatalf("activity stopped before leases expired: %#v", status)
	}
	if remaining := time.Until(lastRenewal.Add(185 * time.Second)); remaining > 0 {
		time.Sleep(remaining)
	}
	assertWebUIHumanOnline(false)
	status = decodeObject(t, harness.run(t, project, "status", "--json"))
	lastUse := status["last_use_at"]
	time.Sleep(4 * time.Second)
	status = decodeObject(t, harness.run(t, project, "status", "--json"))
	if status["last_use_at"] != lastUse {
		t.Fatalf("activity continued after the final lease: before=%v after=%#v", lastUse, status)
	}
	if err := syscall.Kill(command.Process.Pid, 0); err != nil {
		t.Fatalf("lease expiry stopped the launcher: %v", err)
	}
	if err := command.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-commandDone:
		waited = true
		if err != nil {
			t.Fatalf("Web UI Ctrl-C shutdown: %v\n%s", err, commandOutput.String())
		}
	case <-time.After(15 * time.Second):
		t.Fatalf("Web UI did not exit on Ctrl-C: %s", commandOutput.String())
	}

	harness.run(t, project, "server", "ensure") // reading never starts the server
	members := decodeObject(t, harness.run(t, project, "members", "--json"))
	memberValues, _ := members["members"].([]any)
	for _, value := range memberValues {
		member, _ := value.(map[string]any)
		if member["id"] == snapshot.Caller.MemberID && member["presence"] != "offline" {
			t.Fatalf("Web UI human remained online after launcher exit: %#v", member)
		}
	}

	// A foreground cancellation while a real browser lease is open must reap
	// the Web UI process, close its listener, and detach its logical human.
	launchRecord := filepath.Join(environmentValue(harness.env, "XDG_RUNTIME_DIR"), "teamup-webui-url")
	if err := os.Remove(launchRecord); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	terminated := exec.Command(harness.executableFor(project), "open")
	terminated.Dir, terminated.Env = project, harness.env
	var terminatedOutput syncedOutput
	terminated.Stdout, terminated.Stderr = &terminatedOutput, &terminatedOutput
	if err := terminated.Start(); err != nil {
		t.Fatal(err)
	}
	terminatedDone := make(chan error, 1)
	go func() { terminatedDone <- terminated.Wait() }()
	terminatedWaited := false
	t.Cleanup(func() {
		if !terminatedWaited && terminated.Process != nil {
			_ = terminated.Process.Kill()
			<-terminatedDone
		}
	})
	secondAddress, _ := waitWebUIPairingStatus(t, &terminatedOutput)
	secondURL, err := url.Parse(secondAddress)
	if err != nil {
		t.Fatal(err)
	}
	secondOrigin := secondURL.Scheme + "://" + secondURL.Host
	secondBase := secondOrigin + strings.TrimSuffix(paired.AuthenticatedPath, "/")
	// The browser paired with the first launch returns without a code: its
	// trust and locator persist, and cookies ignore the new port.
	secondClient := client
	_ = activateWebUIBrowser(t, secondClient, secondBase, secondOrigin)
	secondSnapshotResponse := webUIRequest(t, secondClient, http.MethodGet, secondBase+"/api/v1/snapshot"+webUIBrowserQuery, "", nil, nil)
	secondSnapshotBody := readWebUIBody(t, secondSnapshotResponse)
	var secondSnapshot struct {
		Caller struct {
			MemberID string `json:"member_id"`
		} `json:"caller"`
	}
	if err := json.Unmarshal(secondSnapshotBody, &secondSnapshot); err != nil || secondSnapshot.Caller.MemberID == "" {
		t.Fatalf("decode second snapshot: %v body=%s", err, secondSnapshotBody)
	}
	presence := openWebUIEvents(t, secondClient, secondBase, secondOrigin, "0123456789abcdef0123456789abcdef")

	// The room stops while this tab is open (here by an explicit down;
	// an unused room idles out the same way). Browser reads then fail through
	// the proxy, which is the disconnected path the page shows, and neither
	// those reads nor the launcher's passive heartbeat start the room again.
	harness.run(t, project, "stop")
	stoppedRead := webUIRequest(t, secondClient, http.MethodGet, secondBase+"/api/v1/snapshot"+webUIBrowserQuery, "", nil, nil)
	stoppedBody := readWebUIBody(t, stoppedRead)
	if stoppedRead.StatusCode != http.StatusBadGateway || !bytes.Contains(stoppedBody, []byte("upstream_unavailable")) {
		t.Fatalf("read against a stopped room status=%d body=%s", stoppedRead.StatusCode, stoppedBody)
	}
	time.Sleep(1500 * time.Millisecond)
	if stopped := decodeObject(t, harness.run(t, project, "status", "--json")); stopped["state"] != "not_running" {
		t.Fatalf("an open Web UI restarted the stopped room: %#v", stopped)
	}

	// The launcher still exits cleanly: the session went away with the room.
	if err := terminated.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-terminatedDone:
		terminatedWaited = true
		if err != nil {
			t.Fatalf("SIGTERM Web UI: %v\n%s", err, terminatedOutput.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("SIGTERM Web UI did not exit: %s", terminatedOutput.String())
	}
	_ = presence.Close()
	waitTCPRefused(t, secondURL.Host)

	// A killed server cannot release its project lock itself; process exit
	// does, so the next server starts.
	crashed := exec.Command(harness.executableFor(project), "open")
	crashed.Dir, crashed.Env = project, harness.env
	var crashedOutput syncedOutput
	crashed.Stdout, crashed.Stderr = &crashedOutput, &crashedOutput
	crashed.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := crashed.Start(); err != nil {
		t.Fatal(err)
	}
	crashedDone := make(chan error, 1)
	go func() { crashedDone <- crashed.Wait() }()
	crashedWaited := false
	t.Cleanup(func() { reapWebUIGroup(crashed, crashedDone, &crashedWaited) })
	_, _ = waitWebUIPairingStatus(t, &crashedOutput)
	// The process group holds the CLI and the Web UI process it started.
	if err := syscall.Kill(-crashed.Process.Pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	<-crashedDone
	crashedWaited = true
	// Reaping the CLI does not wait for its Web UI child; the lock is free
	// once the whole group is gone.
	groupDeadline := time.Now().Add(5 * time.Second)
	for syscall.Kill(-crashed.Process.Pid, 0) != syscall.ESRCH {
		if time.Now().After(groupDeadline) {
			t.Fatal("the killed Web UI process group did not exit")
		}
		time.Sleep(10 * time.Millisecond)
	}
	restarted := exec.Command(harness.executableFor(project), "open")
	restarted.Dir, restarted.Env = project, harness.env
	var restartedOutput syncedOutput
	restarted.Stdout, restarted.Stderr = &restartedOutput, &restartedOutput
	restarted.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := restarted.Start(); err != nil {
		t.Fatal(err)
	}
	restartedDone := make(chan error, 1)
	go func() { restartedDone <- restarted.Wait() }()
	restartedWaited := false
	t.Cleanup(func() { reapWebUIGroup(restarted, restartedDone, &restartedWaited) })
	_, _ = waitWebUIPairingStatus(t, &restartedOutput)
	if err := restarted.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-restartedDone:
		restartedWaited = true
		if err != nil {
			t.Fatalf("Web UI after a crashed one: %v\n%s", err, restartedOutput.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("Web UI after a crashed one did not exit: %s", restartedOutput.String())
	}
	harness.run(t, project, "server", "ensure") // reading never starts the server
	members = decodeObject(t, harness.run(t, project, "members", "--json"))
	memberValues, _ = members["members"].([]any)
	for _, value := range memberValues {
		member, _ := value.(map[string]any)
		if member["id"] == secondSnapshot.Caller.MemberID && member["presence"] != "offline" {
			t.Fatalf("SIGTERM Web UI human remained online: %#v", member)
		}
	}
}

// reapWebUIGroup kills and waits for a test's own teamup open process
// group unless the test already waited for it, so a failing test leaves no
// Web UI running.
func reapWebUIGroup(command *exec.Cmd, done <-chan error, waited *bool) {
	if *waited || command.Process == nil {
		return
	}
	_ = syscall.Kill(-command.Process.Pid, syscall.SIGKILL)
	<-done
	*waited = true
}

// syncedOutput collects a process's output for concurrent reading.
type syncedOutput struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (output *syncedOutput) Write(data []byte) (int, error) {
	output.mu.Lock()
	defer output.mu.Unlock()
	return output.buffer.Write(data)
}

func (output *syncedOutput) String() string {
	output.mu.Lock()
	defer output.mu.Unlock()
	return output.buffer.String()
}

var webUIPairingStatus = regexp.MustCompile(`Teamup Web UI: (http://\S+/) · pairing code ([0-9A-HJKMNP-TV-Z]{4}-[0-9A-HJKMNP-TV-Z]{4}) \(until \d\d:\d\d:\d\d\)\n`)

// waitWebUIPairingStatus reads the printed address and pairing code.
func waitWebUIPairingStatus(t *testing.T, output *syncedOutput) (string, string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if match := webUIPairingStatus.FindStringSubmatch(output.String()); match != nil {
			return match[1], match[2]
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("Web UI printed no address and pairing code: %q", output.String())
	return "", ""
}

// activateWebUIBrowser activates a trusted browser and returns its CSRF token.
func activateWebUIBrowser(t *testing.T, client *http.Client, baseURL, origin string) string {
	t.Helper()
	response := webUIRequest(t, client, http.MethodPost, baseURL+"/browser-session:activate", "", []byte(`{}`), map[string]string{"Content-Type": "application/json", "Origin": origin})
	body := readWebUIBody(t, response)
	var activation struct {
		CSRFToken string `json:"csrf_token"`
	}
	if response.StatusCode != http.StatusOK || json.Unmarshal(body, &activation) != nil || len(activation.CSRFToken) < 40 ||
		bytes.Contains(body, []byte("session_handle")) || bytes.Contains(body, []byte("socket_path")) {
		t.Fatalf("activation status=%d body=%q", response.StatusCode, body)
	}
	return activation.CSRFToken
}

func waitWebUILaunchURL(t *testing.T, path string) string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(path)
		if err == nil && len(data) != 0 {
			return string(data)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("Web UI opener did not publish %s", path)
	return ""
}

func installRootlessArtifact(t *testing.T, source, destination string, mode os.FileMode) {
	t.Helper()
	data, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(destination, data, mode); err != nil {
		t.Fatal(err)
	}
}

func assertNotListeningOnNonLoopback(t *testing.T, port string) {
	t.Helper()
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	for _, address := range addresses {
		ip, _, parseErr := net.ParseCIDR(address.String())
		if parseErr != nil || ip == nil || ip.IsLoopback() || ip.To4() == nil {
			continue
		}
		connection, dialErr := net.DialTimeout("tcp4", net.JoinHostPort(ip.String(), port), 250*time.Millisecond)
		if dialErr == nil {
			_ = connection.Close()
			t.Fatalf("Web UI listener accepted non-loopback connection on %s", ip)
		}
		return
	}
	t.Log("no non-loopback IPv4 interface available for negative listener probe")
}

func waitTCPRefused(t *testing.T, address string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		connection, err := net.DialTimeout("tcp4", address, 100*time.Millisecond)
		if err != nil {
			return
		}
		_ = connection.Close()
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("Web UI listener %s remained reachable after process exit", address)
}

func webUIRequest(t *testing.T, client *http.Client, method, target, host string, body []byte, headers map[string]string) *http.Response {
	t.Helper()
	request, err := http.NewRequest(method, target, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if host != "" {
		request.Host = host
	}
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("Web UI request %s %s: %v", method, target, err)
	}
	return response
}

func readWebUIBody(t *testing.T, response *http.Response) []byte {
	t.Helper()
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, 2<<20))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func snapshotMemberOnline(members []struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	Presence string `json:"presence"`
}, memberID string) bool {
	for _, member := range members {
		if member.ID == memberID {
			return member.Kind == "human" && member.Presence == "online"
		}
	}
	return false
}

func openWebUIEvents(t *testing.T, client *http.Client, baseURL, origin, tab string) io.ReadCloser {
	t.Helper()
	request, err := http.NewRequest(http.MethodGet, baseURL+"/api/v1/events?after_sequence=0&tab="+tab+"&load=11111111111111111111111111111111", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Accept", "text/event-stream")
	request.Header.Set("Origin", origin)
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("open Web UI stream: %v", err)
	}
	if response.StatusCode != http.StatusOK {
		body := readWebUIBody(t, response)
		t.Fatalf("open Web UI stream status=%d body=%q", response.StatusCode, body)
	}
	reader := bufio.NewReader(response.Body)
	var event strings.Builder
	for {
		line, readErr := reader.ReadString('\n')
		if readErr != nil {
			_ = response.Body.Close()
			t.Fatalf("read Web UI stream: %v", readErr)
		}
		event.WriteString(line)
		if line == "\n" {
			break
		}
	}
	if !strings.Contains(event.String(), "event: live.snapshot") {
		_ = response.Body.Close()
		t.Fatalf("first Web UI event was not live.snapshot: %q", event.String())
	}
	return response.Body
}

func environmentValue(environment []string, name string) string {
	prefix := name + "="
	for index := len(environment) - 1; index >= 0; index-- {
		if strings.HasPrefix(environment[index], prefix) {
			return strings.TrimPrefix(environment[index], prefix)
		}
	}
	return ""
}

// installWebUISettingsFiles puts the Web UI's declared settings schema and its
// packaged defaults beside a hand-built bundle's manifest, as the release does.
func installWebUISettingsFiles(t *testing.T, bundle string) {
	t.Helper()
	for _, dir := range []string{"schemas", "config-defaults"} {
		if err := os.MkdirAll(filepath.Join(bundle, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"schemas/plugin.schema.json", "config-defaults/settings.json"} {
		installRootlessArtifact(t, filepath.Join("..", "plugins", "webui", name), filepath.Join(bundle, name), 0o600)
	}
}
