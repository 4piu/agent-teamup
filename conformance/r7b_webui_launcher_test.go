//go:build linux

package conformance

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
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
	binDirectory := filepath.Join(harness.root, "webui-bin")
	if err := os.Mkdir(binDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	webUIBinary := filepath.Join(binDirectory, "teamup-webui")
	buildBinary(t, filepath.Join("..", "plugins", "webui"), webUIBinary, "./cmd/teamup-webui")

	// The launcher deliberately invokes a fixed argv without a shell. This
	// same-name test fixture records the URL using only an already-allowed XDG
	// directory, then exits as a normal desktop opener would.
	opener := filepath.Join(binDirectory, "xdg-open")
	openerScript := "#!/bin/sh\nset -eu\numask 077\nprintf '%s' \"$1\" > \"$XDG_RUNTIME_DIR/teamup-webui-url\"\n"
	if err := os.WriteFile(opener, []byte(openerScript), 0o700); err != nil {
		t.Fatal(err)
	}
	harness.env = replaceEnvironment(harness.env, "PATH="+binDirectory+":"+os.Getenv("PATH"))

	manifestData, err := os.ReadFile(filepath.Join("..", "plugins", "webui", "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(binDirectory, "manifest.json")
	if err := os.WriteFile(manifestPath, manifestData, 0o600); err != nil {
		t.Fatal(err)
	}
	harness.run(t, harness.root, "plugin", "register", manifestPath, "--json")
	project := harness.project(t, "webui-project")
	command := exec.Command(harness.teamup, "webui")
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

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Jar: jar, Timeout: 3 * time.Second}
	indexResponse := webUIRequest(t, client, http.MethodGet, origin+"/", "", nil, nil)
	indexBody := readWebUIBody(t, indexResponse)
	if indexResponse.StatusCode != http.StatusOK || bytes.Contains(indexBody, []byte(parsed.Fragment)) || bytes.Contains(indexBody, []byte("session_handle")) {
		t.Fatalf("unsafe Web UI index status=%d body=%q", indexResponse.StatusCode, indexBody)
	}

	badHostRequest, err := http.NewRequest(http.MethodGet, origin+"/", nil)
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
	bootstrapResponse := webUIRequest(t, client, http.MethodPost, origin+"/bootstrap", "", bootstrapPayload, bootstrapHeaders)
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
	reuseResponse := webUIRequest(t, plainClient, http.MethodPost, origin+"/bootstrap", "", bootstrapPayload, bootstrapHeaders)
	reuseBody := readWebUIBody(t, reuseResponse)
	if reuseResponse.StatusCode != http.StatusForbidden {
		t.Fatalf("reused launch secret status=%d body=%q", reuseResponse.StatusCode, reuseBody)
	}
	sessionResponse := webUIRequest(t, client, http.MethodGet, origin+"/browser-session", "", nil, nil)
	sessionBody := readWebUIBody(t, sessionResponse)
	if sessionResponse.StatusCode != http.StatusOK || !bytes.Contains(sessionBody, []byte(bootstrapDocument.CSRFToken)) {
		t.Fatalf("second-tab browser session status=%d body=%q", sessionResponse.StatusCode, sessionBody)
	}

	deniedResponse := webUIRequest(t, client, http.MethodPost, origin+"/api/v1/sessions/operator", "", []byte(`{"attach_human":true}`), map[string]string{
		"Content-Type": "application/json", "Origin": origin, "X-Teamup-CSRF": bootstrapDocument.CSRFToken,
	})
	deniedBody := readWebUIBody(t, deniedResponse)
	if deniedResponse.StatusCode != http.StatusNotFound {
		t.Fatalf("privileged route status=%d body=%q", deniedResponse.StatusCode, deniedBody)
	}
	wrongOriginResponse := webUIRequest(t, client, http.MethodPost, origin+"/api/v1/channels", "", []byte(`{"name":"blocked"}`), map[string]string{
		"Content-Type": "application/json", "Origin": "http://localhost:" + parsed.Port(), "X-Teamup-CSRF": bootstrapDocument.CSRFToken,
	})
	wrongOriginBody := readWebUIBody(t, wrongOriginResponse)
	if wrongOriginResponse.StatusCode != http.StatusForbidden {
		t.Fatalf("wrong Origin status=%d body=%q", wrongOriginResponse.StatusCode, wrongOriginBody)
	}
	createResponse := webUIRequest(t, client, http.MethodPost, origin+"/api/v1/channels", "", []byte(`{"name":"webui-proof"}`), map[string]string{
		"Authorization": "TeamupSession browser-must-not-control-this",
		"Content-Type":  "application/json", "Origin": origin, "X-Teamup-CSRF": bootstrapDocument.CSRFToken,
	})
	createBody := readWebUIBody(t, createResponse)
	if createResponse.StatusCode != http.StatusCreated {
		t.Fatalf("authorized browser mutation status=%d body=%q", createResponse.StatusCode, createBody)
	}

	snapshotResponse := webUIRequest(t, client, http.MethodGet, origin+"/api/v1/snapshot", "", nil, map[string]string{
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
			ID     string `json:"id"`
			Kind   string `json:"kind"`
			Online bool   `json:"online"`
		} `json:"members"`
	}
	if err := json.Unmarshal(snapshotBody, &snapshot); err != nil || snapshot.Caller.Role != "operator" || snapshot.Caller.MemberID == "" || !snapshotMemberOnline(snapshot.Members, snapshot.Caller.MemberID) {
		t.Fatalf("Web UI did not attach one online human: body=%s err=%v", snapshotBody, err)
	}

	firstStream := openWebUIStream(t, client, origin, snapshot.ThroughSequence)
	secondStream := openWebUIStream(t, client, origin, snapshot.ThroughSequence)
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

	select {
	case err := <-commandDone:
		waited = true
		if err != nil {
			t.Fatalf("Web UI final-tab shutdown: %v\n%s", err, commandOutput.String())
		}
	case <-time.After(15 * time.Second):
		t.Fatalf("Web UI did not exit after final-tab grace: %s", commandOutput.String())
	}

	members := decodeObject(t, harness.run(t, project, "chat", "members", "--json"))
	memberValues, _ := members["members"].([]any)
	for _, value := range memberValues {
		member, _ := value.(map[string]any)
		if member["id"] == snapshot.Caller.MemberID && member["online"] != false {
			t.Fatalf("Web UI human remained online after launcher exit: %#v", member)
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
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	Online bool   `json:"online"`
}, memberID string) bool {
	for _, member := range members {
		if member.ID == memberID {
			return member.Kind == "human" && member.Online
		}
	}
	return false
}

func openWebUIStream(t *testing.T, client *http.Client, origin string, cursor int64) io.ReadCloser {
	t.Helper()
	request, err := http.NewRequest(http.MethodGet, origin+"/api/v1/events?after_sequence="+strconv.FormatInt(cursor, 10), nil)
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
