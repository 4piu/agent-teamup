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
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestR7BWebUILauncherBoundaryAndLifecycle(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Web UI process conformance in short mode")
	}
	harness := newConformanceHarness(t)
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

	// The launcher deliberately invokes a fixed argv without a shell. This
	// same-name test fixture records the URL using only an already-allowed XDG
	// directory, then exits as a normal desktop opener would.
	opener := filepath.Join(binDirectory, "xdg-open")
	openerScript := "#!/bin/sh\nset -eu\numask 077\nprintf '%s' \"$1\" > \"$XDG_RUNTIME_DIR/teamup-webui-url\"\n"
	if err := os.WriteFile(opener, []byte(openerScript), 0o700); err != nil {
		t.Fatal(err)
	}
	harness.env = replaceEnvironment(harness.env, "PATH="+binDirectory+":"+os.Getenv("PATH"))

	manifestPath := filepath.Join(pluginDirectory, "manifest.json")
	installRootlessArtifact(t, filepath.Join("..", "plugins", "webui", "manifest.json"), manifestPath, 0o600)
	project := harness.project(t, "webui-project")
	harness.installBundle(t, project, manifestPath)
	command := exec.Command(harness.executableFor(project), "webui")
	command.Dir, command.Env = project, harness.env
	var commandOutput bytes.Buffer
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

	launchURL := waitWebUILaunchURL(t, filepath.Join(environmentValue(harness.env, "XDG_RUNTIME_DIR"), "teamup-webui-url"))
	parsed, err := url.Parse(launchURL)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Scheme != "http" || parsed.Hostname() != "127.0.0.1" || parsed.Port() == "" || parsed.RawQuery != "" || len(parsed.Fragment) < 40 {
		t.Fatalf("unexpected Web UI launch URL %q", launchURL)
	}
	origin := parsed.Scheme + "://" + parsed.Host
	baseURL := origin + strings.TrimSuffix(parsed.Path, "/")
	assertNotListeningOnNonLoopback(t, parsed.Port())

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Jar: jar, Timeout: 3 * time.Second}
	indexResponse := webUIRequest(t, client, http.MethodGet, baseURL+"/", "", nil, nil)
	indexBody := readWebUIBody(t, indexResponse)
	if indexResponse.StatusCode != http.StatusOK || bytes.Contains(indexBody, []byte(parsed.Fragment)) || bytes.Contains(indexBody, []byte("session_handle")) {
		t.Fatalf("unsafe Web UI index status=%d body=%q", indexResponse.StatusCode, indexBody)
	}

	badHostRequest, err := http.NewRequest(http.MethodGet, baseURL+"/", nil)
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

	bootstrapPayload := []byte(`{"secret":` + strconv.Quote(parsed.Fragment) + `}`)
	bootstrapHeaders := map[string]string{"Content-Type": "application/json", "Origin": origin}
	bootstrapResponse := webUIRequest(t, client, http.MethodPost, baseURL+"/bootstrap", "", bootstrapPayload, bootstrapHeaders)
	bootstrapBody := readWebUIBody(t, bootstrapResponse)
	if bootstrapResponse.StatusCode != http.StatusOK {
		t.Fatalf("browser bootstrap status=%d body=%q", bootstrapResponse.StatusCode, bootstrapBody)
	}
	var bootstrapDocument struct {
		CSRFToken string `json:"csrf_token"`
	}
	if err := json.Unmarshal(bootstrapBody, &bootstrapDocument); err != nil || len(bootstrapDocument.CSRFToken) < 40 {
		t.Fatalf("invalid browser bootstrap body=%q err=%v", bootstrapBody, err)
	}
	if bytes.Contains(bootstrapBody, []byte("session_handle")) || bytes.Contains(bootstrapBody, []byte("socket_path")) {
		t.Fatalf("browser bootstrap leaked core authority: %s", bootstrapBody)
	}

	plainClient := &http.Client{Timeout: 3 * time.Second}
	// The sign-in link is reusable until the launcher stops (owner,
	// 2026-10-13): a second sign-in joins the same browser session; a wrong
	// secret is still refused.
	reuseResponse := webUIRequest(t, plainClient, http.MethodPost, baseURL+"/bootstrap", "", bootstrapPayload, bootstrapHeaders)
	reuseBody := readWebUIBody(t, reuseResponse)
	if reuseResponse.StatusCode != http.StatusOK || !bytes.Contains(reuseBody, []byte(bootstrapDocument.CSRFToken)) {
		t.Fatalf("reused launch secret status=%d body=%q", reuseResponse.StatusCode, reuseBody)
	}
	wrongPayload := []byte(`{"secret":` + strconv.Quote(strings.Repeat("A", len(parsed.Fragment))) + `}`)
	wrongResponse := webUIRequest(t, plainClient, http.MethodPost, baseURL+"/bootstrap", "", wrongPayload, bootstrapHeaders)
	wrongBody := readWebUIBody(t, wrongResponse)
	if wrongResponse.StatusCode != http.StatusForbidden {
		t.Fatalf("wrong launch secret status=%d body=%q", wrongResponse.StatusCode, wrongBody)
	}
	sessionResponse := webUIRequest(t, client, http.MethodGet, baseURL+"/browser-session", "", nil, nil)
	sessionBody := readWebUIBody(t, sessionResponse)
	if sessionResponse.StatusCode != http.StatusOK || !bytes.Contains(sessionBody, []byte(bootstrapDocument.CSRFToken)) {
		t.Fatalf("second-tab browser session status=%d body=%q", sessionResponse.StatusCode, sessionBody)
	}

	deniedResponse := webUIRequest(t, client, http.MethodPost, baseURL+"/api/v1/sessions/operator", "", []byte(`{"attach_human":true}`), map[string]string{
		"Content-Type": "application/json", "Origin": origin, "X-Teamup-CSRF": bootstrapDocument.CSRFToken,
	})
	deniedBody := readWebUIBody(t, deniedResponse)
	if deniedResponse.StatusCode != http.StatusNotFound {
		t.Fatalf("privileged route status=%d body=%q", deniedResponse.StatusCode, deniedBody)
	}
	wrongOriginResponse := webUIRequest(t, client, http.MethodPost, baseURL+"/api/v1/channels", "", []byte(`{"name":"blocked"}`), map[string]string{
		"Content-Type": "application/json", "Origin": "http://localhost:" + parsed.Port(), "X-Teamup-CSRF": bootstrapDocument.CSRFToken,
	})
	wrongOriginBody := readWebUIBody(t, wrongOriginResponse)
	if wrongOriginResponse.StatusCode != http.StatusForbidden {
		t.Fatalf("wrong Origin status=%d body=%q", wrongOriginResponse.StatusCode, wrongOriginBody)
	}
	createResponse := webUIRequest(t, client, http.MethodPost, baseURL+"/api/v1/channels", "", []byte(`{"name":"webui-proof"}`), map[string]string{
		"Authorization": "TeamupSession browser-must-not-control-this",
		"Content-Type":  "application/json", "Origin": origin, "X-Teamup-CSRF": bootstrapDocument.CSRFToken,
		"Idempotency-Key": "r7b-webui-create-proof",
	})
	createBody := readWebUIBody(t, createResponse)
	if createResponse.StatusCode != http.StatusCreated {
		t.Fatalf("authorized browser mutation status=%d body=%q", createResponse.StatusCode, createBody)
	}

	snapshotResponse := webUIRequest(t, client, http.MethodGet, baseURL+"/api/v1/snapshot", "", nil, map[string]string{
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

	firstStream := openWebUIPresence(t, client, baseURL, origin)
	secondStream := openWebUIPresence(t, client, baseURL, origin)
	if err := firstStream.Close(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if err := syscall.Kill(command.Process.Pid, 0); err != nil {
		t.Fatalf("closing one of two tabs stopped Web UI: %v", err)
	}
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
	members := decodeObject(t, harness.run(t, project, "chat", "members", "--json"))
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
	terminated := exec.Command(harness.executableFor(project), "webui")
	terminated.Dir, terminated.Env = project, harness.env
	var terminatedOutput bytes.Buffer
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
	secondURL, err := url.Parse(waitWebUILaunchURL(t, launchRecord))
	if err != nil {
		t.Fatal(err)
	}
	secondOrigin := secondURL.Scheme + "://" + secondURL.Host
	secondBase := secondOrigin + strings.TrimSuffix(secondURL.Path, "/")
	secondJar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	secondClient := &http.Client{Jar: secondJar, Timeout: 3 * time.Second}
	secondBootstrap := webUIRequest(t, secondClient, http.MethodPost, secondBase+"/bootstrap", "",
		[]byte(`{"secret":`+strconv.Quote(secondURL.Fragment)+`}`), map[string]string{"Content-Type": "application/json", "Origin": secondOrigin})
	if secondBootstrap.StatusCode != http.StatusOK {
		t.Fatalf("second bootstrap status=%d body=%q", secondBootstrap.StatusCode, readWebUIBody(t, secondBootstrap))
	}
	_ = readWebUIBody(t, secondBootstrap)
	secondSnapshotResponse := webUIRequest(t, secondClient, http.MethodGet, secondBase+"/api/v1/snapshot", "", nil, nil)
	secondSnapshotBody := readWebUIBody(t, secondSnapshotResponse)
	var secondSnapshot struct {
		Caller struct {
			MemberID string `json:"member_id"`
		} `json:"caller"`
	}
	if err := json.Unmarshal(secondSnapshotBody, &secondSnapshot); err != nil || secondSnapshot.Caller.MemberID == "" {
		t.Fatalf("decode second snapshot: %v body=%s", err, secondSnapshotBody)
	}
	presence := openWebUIPresence(t, secondClient, secondBase, secondOrigin)

	// S1 D2: the room stops while this tab is open (here by an explicit down;
	// an unused room idles out the same way). Browser reads then fail through
	// the proxy, which is the disconnected path the page shows, and neither
	// those reads nor the launcher's passive heartbeat start the room again.
	harness.run(t, project, "server", "down")
	stoppedRead := webUIRequest(t, secondClient, http.MethodGet, secondBase+"/api/v1/snapshot", "", nil, nil)
	stoppedBody := readWebUIBody(t, stoppedRead)
	if stoppedRead.StatusCode != http.StatusBadGateway || !bytes.Contains(stoppedBody, []byte("upstream_unavailable")) {
		t.Fatalf("read against a stopped room status=%d body=%s", stoppedRead.StatusCode, stoppedBody)
	}
	time.Sleep(1500 * time.Millisecond)
	if stopped := decodeObject(t, harness.run(t, project, "server", "status", "--json")); stopped["state"] != "not_running" {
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
	harness.run(t, project, "server", "ensure") // reading never starts the server
	members = decodeObject(t, harness.run(t, project, "chat", "members", "--json"))
	memberValues, _ = members["members"].([]any)
	for _, value := range memberValues {
		member, _ := value.(map[string]any)
		if member["id"] == secondSnapshot.Caller.MemberID && member["presence"] != "offline" {
			t.Fatalf("SIGTERM Web UI human remained online: %#v", member)
		}
	}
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

func openWebUIPresence(t *testing.T, client *http.Client, baseURL, origin string) io.ReadCloser {
	t.Helper()
	request, err := http.NewRequest(http.MethodGet, baseURL+"/browser-presence", nil)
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
	if !strings.Contains(event.String(), "event: browser.presence") {
		_ = response.Body.Close()
		t.Fatalf("first Web UI event was not browser.presence: %q", event.String())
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
