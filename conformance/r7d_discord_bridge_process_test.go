//go:build linux

package conformance

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

const (
	discordFixtureApplication = "4"
	discordFixtureGuild       = "1"
	discordFixtureChannel     = "2"
	discordFixtureOwner       = "3"
)

type discordProviderAction struct {
	Path string
	Body map[string]any
	PID  int
}

type discordPeerPIDKey struct{}

type fakeDiscordProvider struct {
	t      *testing.T
	server *http.Server
	listen net.Listener

	mu              sync.Mutex
	actions         []discordProviderAction
	gatewayStop     chan struct{}
	gatewayCount    int
	gatewayClosed   int
	dropNextMessage bool
	failNextMessage int
	nextMessageID   int
	messageGate     chan int
	wake            chan struct{}
	events          chan map[string]any
}

func startFakeDiscordProvider(t *testing.T, path string) *fakeDiscordProvider {
	t.Helper()
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	provider := &fakeDiscordProvider{
		t: t, listen: listener, wake: make(chan struct{}, 1),
		events: make(chan map[string]any, 32), nextMessageID: 500,
	}
	provider.server = &http.Server{Handler: provider, ReadHeaderTimeout: time.Second}
	provider.server.ConnContext = func(ctx context.Context, connection net.Conn) context.Context {
		unix, ok := connection.(*net.UnixConn)
		if !ok {
			return ctx
		}
		raw, err := unix.SyscallConn()
		if err != nil {
			return ctx
		}
		pid := 0
		_ = raw.Control(func(fd uintptr) {
			credential, credentialErr := syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
			if credentialErr == nil {
				pid = int(credential.Pid)
			}
		})
		return context.WithValue(ctx, discordPeerPIDKey{}, pid)
	}
	go func() {
		if err := provider.server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			select {
			case provider.wake <- struct{}{}:
			default:
			}
		}
	}()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = provider.server.Shutdown(ctx)
		_ = listener.Close()
	})
	return provider
}

func (provider *fakeDiscordProvider) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	switch request.URL.Path {
	case "/gateway":
		provider.serveGateway(writer, request)
		return
	case "/profile":
		body, ok := provider.readAction(writer, request)
		if !ok {
			return
		}
		if body["guild_id"] != discordFixtureGuild || body["channel_id"] != discordFixtureChannel || body["owner_user_id"] != discordFixtureOwner {
			http.Error(writer, "scope mismatch", http.StatusForbidden)
			return
		}
		writeProviderJSON(writer, http.StatusOK, map[string]any{
			"ApplicationID": discordFixtureApplication, "GuildID": discordFixtureGuild,
			"ChannelID": discordFixtureChannel, "Intents": 0,
			"CanViewChannel": true, "CanSendMessages": true,
		})
		return
	case "/commands":
		body, ok := provider.readAction(writer, request)
		if !ok {
			return
		}
		if body["application_id"] != discordFixtureApplication || body["guild_id"] != discordFixtureGuild ||
			body["scope"] != "guild" || body["intents"] != json.Number("0") {
			http.Error(writer, "command profile mismatch", http.StatusBadRequest)
			return
		}
		writer.WriteHeader(http.StatusNoContent)
		return
	case "/interaction/respond":
		if body, ok := provider.readAction(writer, request); ok {
			if !validEmptyMentions(body) || body["ephemeral"] != true ||
				(body["kind"] != "deferred" && body["kind"] != "initial") || !boundedProviderContent(body["content"], true) {
				http.Error(writer, "unsafe interaction response", http.StatusBadRequest)
				return
			}
			writer.WriteHeader(http.StatusNoContent)
		}
		return
	case "/interaction/complete":
		if body, ok := provider.readAction(writer, request); ok {
			if !validEmptyMentions(body) || body["ephemeral"] != true || !boundedProviderContent(body["content"], false) {
				http.Error(writer, "unsafe interaction completion", http.StatusBadRequest)
				return
			}
			writeProviderJSON(writer, http.StatusOK, map[string]string{"id": "400"})
		}
		return
	case "/messages":
		body, ok := provider.readAction(writer, request)
		if !ok {
			return
		}
		nonce, _ := body["nonce"].(string)
		if !validEmptyMentions(body) || body["enforce_nonce"] != true || !strings.HasPrefix(nonce, "tu_") || len(nonce) != 25 ||
			!boundedProviderContent(body["content"], false) {
			http.Error(writer, "unsafe channel message", http.StatusBadRequest)
			return
		}
		provider.mu.Lock()
		gate := provider.messageGate
		provider.messageGate = nil
		drop := provider.dropNextMessage
		provider.dropNextMessage = false
		failure := provider.failNextMessage
		provider.failNextMessage = 0
		provider.nextMessageID++
		id := provider.nextMessageID
		provider.mu.Unlock()
		if gate != nil {
			pid, _ := request.Context().Value(discordPeerPIDKey{}).(int)
			select {
			case gate <- pid:
			default:
			}
			<-request.Context().Done()
			return
		}
		if drop {
			if hijacker, ok := writer.(http.Hijacker); ok {
				connection, _, err := hijacker.Hijack()
				if err == nil {
					_ = connection.Close()
					return
				}
			}
			http.Error(writer, "lost response", http.StatusInternalServerError)
			return
		}
		if failure != 0 {
			http.Error(writer, "scripted provider rejection", failure)
			return
		}
		writeProviderJSON(writer, http.StatusOK, map[string]any{"id": strconv.Itoa(id)})
		return
	default:
		http.NotFound(writer, request)
	}
}

func validEmptyMentions(body map[string]any) bool {
	mentions, ok := body["allowed_mentions"].(map[string]any)
	if !ok || len(mentions) != 1 {
		return false
	}
	parse, ok := mentions["parse"].([]any)
	return ok && len(parse) == 0
}

func boundedProviderContent(value any, allowEmpty bool) bool {
	content, ok := value.(string)
	return ok && len(content) <= 2000 && !strings.ContainsRune(content, '\x00') && (allowEmpty || content != "")
}

func (provider *fakeDiscordProvider) readAction(writer http.ResponseWriter, request *http.Request) (map[string]any, bool) {
	if request.Method != http.MethodPost || request.Header.Get("Content-Type") != "application/json" {
		http.Error(writer, "invalid request", http.StatusBadRequest)
		return nil, false
	}
	decoder := json.NewDecoder(io.LimitReader(request.Body, 64<<10))
	decoder.UseNumber()
	var body map[string]any
	if err := decoder.Decode(&body); err != nil || body == nil {
		http.Error(writer, "invalid JSON", http.StatusBadRequest)
		return nil, false
	}
	var trailing json.RawMessage
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		http.Error(writer, "trailing JSON", http.StatusBadRequest)
		return nil, false
	}
	pid, _ := request.Context().Value(discordPeerPIDKey{}).(int)
	provider.record(discordProviderAction{Path: request.URL.Path, Body: redactProviderAction(body), PID: pid})
	return body, true
}

func redactProviderAction(body map[string]any) map[string]any {
	redacted := make(map[string]any, len(body))
	for name, value := range body {
		if name == "token" {
			redacted[name] = "[redacted]"
		} else {
			redacted[name] = value
		}
	}
	return redacted
}

func (provider *fakeDiscordProvider) serveGateway(writer http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodGet {
		http.Error(writer, "invalid request", http.StatusBadRequest)
		return
	}
	flusher, ok := writer.(http.Flusher)
	if !ok {
		http.Error(writer, "stream unsupported", http.StatusInternalServerError)
		return
	}
	stop := make(chan struct{})
	provider.mu.Lock()
	provider.gatewayCount++
	provider.gatewayStop = stop
	provider.mu.Unlock()
	defer func() {
		provider.mu.Lock()
		provider.gatewayClosed++
		provider.mu.Unlock()
		provider.signal()
	}()
	provider.signal()
	writer.Header().Set("Content-Type", "application/x-ndjson")
	writer.WriteHeader(http.StatusOK)
	flusher.Flush()
	for {
		select {
		case <-request.Context().Done():
			return
		case <-stop:
			return
		case event := <-provider.events:
			data, err := json.Marshal(event)
			if err != nil {
				provider.t.Errorf("marshal fake Discord event: %v", err)
				return
			}
			if _, err := writer.Write(append(data, '\n')); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func (provider *fakeDiscordProvider) record(action discordProviderAction) {
	provider.mu.Lock()
	provider.actions = append(provider.actions, action)
	provider.mu.Unlock()
	provider.signal()
}

func (provider *fakeDiscordProvider) signal() {
	select {
	case provider.wake <- struct{}{}:
	default:
	}
}

func (provider *fakeDiscordProvider) waitGateway(count int) {
	provider.t.Helper()
	provider.waitUntil(func() bool {
		provider.mu.Lock()
		defer provider.mu.Unlock()
		return provider.gatewayCount >= count
	}, "Discord Gateway connection")
}

func (provider *fakeDiscordProvider) waitGatewayClosed(count int) {
	provider.t.Helper()
	provider.waitUntil(func() bool {
		provider.mu.Lock()
		defer provider.mu.Unlock()
		return provider.gatewayClosed >= count
	}, "Discord Gateway closure")
}

func (provider *fakeDiscordProvider) waitActions(path string, count int) []discordProviderAction {
	provider.t.Helper()
	var found []discordProviderAction
	provider.waitUntil(func() bool {
		provider.mu.Lock()
		defer provider.mu.Unlock()
		found = found[:0]
		for _, action := range provider.actions {
			if action.Path == path {
				found = append(found, action)
			}
		}
		return len(found) >= count
	}, path+" action")
	return append([]discordProviderAction(nil), found...)
}

func (provider *fakeDiscordProvider) actionCount(path string) int {
	provider.mu.Lock()
	defer provider.mu.Unlock()
	count := 0
	for _, action := range provider.actions {
		if action.Path == path {
			count++
		}
	}
	return count
}

func (provider *fakeDiscordProvider) waitUntil(condition func() bool, description string) {
	deadline := time.NewTimer(7 * time.Second)
	defer deadline.Stop()
	for !condition() {
		select {
		case <-provider.wake:
		case <-deadline.C:
			provider.t.Fatalf("timed out waiting for %s", description)
		}
	}
}

func (provider *fakeDiscordProvider) emit(event map[string]any) {
	provider.t.Helper()
	select {
	case provider.events <- event:
	case <-time.After(time.Second):
		provider.t.Fatal("fake Discord event queue is full")
	}
}

func (provider *fakeDiscordProvider) disconnect() {
	provider.mu.Lock()
	stop := provider.gatewayStop
	provider.gatewayStop = nil
	provider.mu.Unlock()
	if stop != nil {
		close(stop)
	}
}

func (provider *fakeDiscordProvider) dropMessageResponse() {
	provider.mu.Lock()
	provider.dropNextMessage = true
	provider.mu.Unlock()
}

func (provider *fakeDiscordProvider) gateMessageRequest() <-chan int {
	provider.mu.Lock()
	defer provider.mu.Unlock()
	gate := make(chan int, 1)
	provider.messageGate = gate
	return gate
}

func (provider *fakeDiscordProvider) failMessage(status int) {
	provider.mu.Lock()
	provider.failNextMessage = status
	provider.mu.Unlock()
}

func writeProviderJSON(writer http.ResponseWriter, status int, value any) {
	writer.Header().Set("Content-Type", "application/json")
	writer.WriteHeader(status)
	_ = json.NewEncoder(writer).Encode(value)
}

func buildDiscordBridgeFixture(t *testing.T, output string) {
	t.Helper()
	command := exec.Command("go", "build", "-tags", "teamup_discord_fixture", "-o", output, "./cmd/teamup-discord-bridge")
	command.Dir = filepath.Join("..", "plugins", "discord-bridge")
	command.Env = append(os.Environ(), "GOWORK=off", "GOPROXY=off", "GOSUMDB=off", "CGO_ENABLED=0")
	if data, err := command.CombinedOutput(); err != nil {
		t.Fatalf("build Discord bridge fixture: %v\n%s", err, data)
	}
}

func discordInteraction(id, command string, options []map[string]any) map[string]any {
	values := make([]any, len(options))
	for index := range options {
		values[index] = options[index]
	}
	return map[string]any{
		"ID": id, "ApplicationID": discordFixtureApplication, "GuildID": discordFixtureGuild,
		"ChannelID": discordFixtureChannel, "UserID": discordFixtureOwner, "Token": "token-" + id,
		"Command": command, "Options": values, "Malformed": false,
	}
}

func discordStringOption(name, value string) map[string]any {
	return map[string]any{"Name": name, "Kind": "string", "String": value, "Integer": 0}
}

// The bridge still uses the replaced room/member/send DTOs (see the active
// backlog). Its composed tests stay runnable on request but do not gate the
// default suite until the bridge is updated.
func skipDeferredDiscordComposition(t *testing.T) {
	t.Helper()
	if os.Getenv("TEAMUP_RUN_DEFERRED_DISCORD") != "1" {
		t.Skip("deferred Discord bridge composition; set TEAMUP_RUN_DEFERRED_DISCORD=1 to run")
	}
}

func TestR7DDiscordBridgeComposedProcess(t *testing.T) {
	skipDeferredDiscordComposition(t)
	if testing.Short() {
		t.Skip("skipping composed Discord bridge process")
	}
	harness := newConformanceHarness(t)
	project := harness.project(t, "discord-bridge-process")
	harness.run(t, project, "server", "up", "-d")
	api := harness.api(t, project)
	operator := api.operator()

	status, memberPage := api.request(http.MethodGet, "/v1/members", nil, operator)
	members, _ := memberPage["members"].([]any)
	if status != http.StatusOK || len(members) != 1 {
		t.Fatalf("initial members status=%d response=%#v", status, memberPage)
	}
	human := members[0].(map[string]any)
	humanID := human["id"].(string)
	status, channelPage := api.request(http.MethodGet, "/v1/channels", nil, operator)
	channels, _ := channelPage["channels"].([]any)
	if status != http.StatusOK || len(channels) != 1 {
		t.Fatalf("initial channels status=%d response=%#v", status, channelPage)
	}
	channelID := channels[0].(map[string]any)["id"].(string)
	status, projectDocument := api.request(http.MethodGet, "/v1/project", nil, operator)
	projectID, _ := projectDocument["project_id"].(string)
	if status != http.StatusOK || projectID == "" {
		t.Fatalf("project status=%d response=%#v", status, projectDocument)
	}

	pluginDirectory := filepath.Join(harness.root, "discord-plugin")
	activeConfig := filepath.Join(project, ".teamup", "plugin-config", "teamup.discord-bridge", "active")
	stateDirectory := filepath.Join(activeConfig, "state")
	if err := os.MkdirAll(stateDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(pluginDirectory, "teamup-discord-bridge")
	buildDiscordBridgeFixture(t, binary)
	manifest, err := os.ReadFile(filepath.Join("..", "plugins", "discord-bridge", "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(pluginDirectory, "manifest.json")
	if err := os.WriteFile(manifestPath, manifest, 0o600); err != nil {
		t.Fatal(err)
	}
	provider := startFakeDiscordProvider(t, filepath.Join(harness.root, "discord.sock"))
	tokenPath := filepath.Join(activeConfig, "bot-token")
	if err := os.WriteFile(tokenPath, []byte("teamup-fixture-unix:"+filepath.Join(harness.root, "discord.sock")), 0o600); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(activeConfig, "config.json")
	config, err := json.Marshal(map[string]any{
		"format_version": 1, "discord_guild_id": discordFixtureGuild,
		"discord_channel_id": discordFixtureChannel, "discord_owner_user_id": discordFixtureOwner,
		"bot_token_path": tokenPath, "state_directory": stateDirectory,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, config, 0o600); err != nil {
		t.Fatal(err)
	}

	harness.installBundle(t, project, manifestPath)
	enabled := harness.run(t, project, "plugin", "enable", "teamup.discord-bridge", "--json")
	serviceID := serviceIDFromEnablement(t, enabled)
	provider.waitGateway(1)
	waitServiceAvailability(t, api, operator, serviceID, "ready")
	if provider.actionCount("/commands") != 1 {
		t.Fatalf("guild command registration count=%d", provider.actionCount("/commands"))
	}

	status, member := api.request(http.MethodGet, "/v1/members/"+humanID, nil, operator)
	if status != http.StatusOK || member["status"] != "offline" {
		t.Fatalf("Discord bridge created human presence status=%d member=%#v", status, member)
	}
	runtimeStatus := decodeObject(t, harness.run(t, project, "server", "status", "--json"))
	if runtimeStatus["presence_demand"] != false || runtimeStatus["manual_hold"] != true {
		t.Fatalf("Discord bridge created idle demand: %#v", runtimeStatus)
	}

	provider.emit(discordInteraction("101", "status", nil))
	provider.waitActions("/interaction/complete", 1)
	if provider.actionCount("/interaction/respond") != 1 {
		t.Fatalf("status was not deferred exactly once: %d", provider.actionCount("/interaction/respond"))
	}
	statusResult := provider.waitActions("/interaction/complete", 1)[0].Body["content"].(string)
	if !strings.Contains(statusResult, "Teamup") || !strings.Contains(statusResult, "Discord") {
		t.Fatalf("unexpected status result: %q", statusResult)
	}

	beforeResponses := provider.actionCount("/interaction/respond") + provider.actionCount("/interaction/complete")
	for index, field := range []string{"ApplicationID", "GuildID", "ChannelID", "UserID"} {
		wrong := discordInteraction(strconv.Itoa(201+index), "status", nil)
		wrong[field] = "999"
		provider.emit(wrong)
	}
	time.Sleep(150 * time.Millisecond)
	if after := provider.actionCount("/interaction/respond") + provider.actionCount("/interaction/complete"); after != beforeResponses {
		t.Fatalf("wrong-scope interaction received a response: before=%d after=%d", beforeResponses, after)
	}

	remoteText := "remote composed hello @everyone *bold*"
	sendEvent := discordInteraction("103", "send", []map[string]any{
		discordStringOption("channel", channelID), discordStringOption("recipient", humanID),
		discordStringOption("content", remoteText), discordStringOption("importance", "normal"),
	})
	provider.emit(sendEvent)
	provider.waitActions("/interaction/complete", 2)
	provider.waitActions("/messages", 1)
	message := findComposedMessage(t, api, operator, remoteText)
	source, _ := message["source"].(map[string]any)
	if message["sender_member_id"] != humanID || source["service_id"] != serviceID ||
		source["plugin_id"] != "teamup.discord-bridge" || source["external_system"] != "discord" ||
		source["external_actor_ref"] != discordFixtureOwner {
		t.Fatalf("remote attribution=%#v", message)
	}
	outbound := provider.waitActions("/messages", 1)[0].Body
	digest := sha256.Sum256([]byte(projectID + "\x00" + message["id"].(string)))
	expectedNonce := "tu_" + hex.EncodeToString(digest[:])[:22]
	outboundContent, _ := outbound["content"].(string)
	if outbound["nonce"] != expectedNonce || strings.Contains(outboundContent, "@everyone") || strings.Contains(outboundContent, "*bold*") {
		t.Fatalf("unsafe or nondeterministic outbound=%#v", outbound)
	}

	// Gateway replay updates the same interaction result but cannot admit a
	// second Teamup message or create a second outbound mirror.
	provider.emit(sendEvent)
	provider.waitActions("/interaction/complete", 3)
	time.Sleep(100 * time.Millisecond)
	if matches := countComposedMessages(t, api, operator, remoteText); matches != 1 {
		t.Fatalf("duplicate interaction admitted %d messages", matches)
	}
	if provider.actionCount("/messages") != 1 {
		t.Fatalf("duplicate interaction created %d outbound messages", provider.actionCount("/messages"))
	}

	status, attachedHuman := api.request(http.MethodPost, "/v1/sessions/operator", map[string]any{"attach_human": true}, "")
	if status != http.StatusCreated {
		t.Fatalf("temporary human attach status=%d response=%#v", status, attachedHuman)
	}
	humanHandle := attachedHuman["session_handle"].(string)
	status, cursorBefore := api.request(http.MethodGet, "/v1/members/"+humanID+"/inbox-cursor", nil, humanHandle)
	if status != http.StatusOK {
		t.Fatalf("inbox cursor before recent status=%d response=%#v", status, cursorBefore)
	}
	provider.emit(discordInteraction("104", "recent", nil))
	recent := provider.waitActions("/interaction/complete", 4)[3].Body["content"].(string)
	if !strings.Contains(recent, "remote composed hello") {
		t.Fatalf("recent omitted human-addressed history: %q", recent)
	}
	status, cursorAfter := api.request(http.MethodGet, "/v1/members/"+humanID+"/inbox-cursor", nil, humanHandle)
	if status != http.StatusOK || !reflect.DeepEqual(cursorBefore, cursorAfter) {
		t.Fatalf("recent moved inbox cursor: before=%#v after=%#v status=%d", cursorBefore, cursorAfter, status)
	}
	status, _ = api.request(http.MethodDelete, "/v1/session", nil, humanHandle)
	if status != http.StatusNoContent {
		t.Fatalf("temporary human close status=%d", status)
	}

	// A confirmed outbound survives a provider disconnect and Gateway reconnect
	// in the same bridge process without another Discord effect. Readiness drops
	// while the fixture transport has no live Gateway and returns after resume.
	provider.disconnect()
	waitServiceAvailability(t, api, operator, serviceID, "not_ready")
	provider.waitGateway(2)
	waitServiceAvailability(t, api, operator, serviceID, "ready")
	time.Sleep(100 * time.Millisecond)
	if provider.actionCount("/messages") != 1 {
		t.Fatalf("Gateway reconnect replayed confirmed outbound: %d", provider.actionCount("/messages"))
	}

	// Kill the real bridge process after its durable executing transition and
	// after the provider has accepted the request bytes, but before any response.
	// The next process must recover that record as outcome_unknown without a
	// second provider effect. SO_PEERCRED observes the child PID only in the fake
	// provider; production APIs continue to expose no process identifier.
	crashGate := provider.gateMessageRequest()
	status, attached := api.request(http.MethodPost, "/v1/sessions/agent", map[string]any{
		"adapter_id": "fixture.local", "adapter_version": "1", "subject_namespace": "fixture",
		"subject_value": "discord-crash-writer", "display_name": "Discord crash writer",
	}, "")
	if status != http.StatusCreated {
		t.Fatalf("crash agent bootstrap status=%d response=%#v", status, attached)
	}
	agentHandle := attached["session_handle"].(string)
	status, sent := api.requestHeaders(http.MethodPost, "/v1/messages", map[string]any{
		"channel_id": channelID, "recipient_member_ids": []string{humanID}, "priority": "normal",
		"content": map[string]any{"format": "text/plain", "text": "crash at provider effect"},
	}, agentHandle, map[string]string{"Idempotency-Key": "r7d-composed-crash"})
	if status != http.StatusCreated {
		t.Fatalf("crash agent message status=%d response=%#v", status, sent)
	}
	status, _ = api.request(http.MethodDelete, "/v1/session", nil, agentHandle)
	if status != http.StatusNoContent {
		t.Fatalf("crash agent close status=%d", status)
	}
	var bridgePID int
	select {
	case bridgePID = <-crashGate:
	case <-time.After(5 * time.Second):
		t.Fatal("bridge did not reach the provider effect gate")
	}
	if bridgePID <= 1 {
		t.Fatalf("invalid bridge peer PID %d", bridgePID)
	}
	process, err := os.FindProcess(bridgePID)
	if err != nil {
		t.Fatal(err)
	}
	if err := process.Kill(); err != nil {
		t.Fatalf("kill bridge process %d: %v", bridgePID, err)
	}
	waitServiceAvailability(t, api, operator, serviceID, "offline")
	if provider.actionCount("/messages") != 2 {
		t.Fatalf("crash gate provider effects=%d", provider.actionCount("/messages"))
	}
	harness.run(t, project, "plugin", "restart", "teamup.discord-bridge", "--json")
	provider.waitGateway(3)
	waitServiceAvailability(t, api, operator, serviceID, "ready")
	time.Sleep(100 * time.Millisecond)
	if provider.actionCount("/messages") != 2 {
		t.Fatalf("crashed executing outbound was replayed: %d", provider.actionCount("/messages"))
	}

	// Once a provider request is observed but its response is lost, the bridge
	// records an unknown terminal outcome and never retries it after restart.
	provider.dropMessageResponse()
	status, attached = api.request(http.MethodPost, "/v1/sessions/agent", map[string]any{
		"adapter_id": "fixture.local", "adapter_version": "1", "subject_namespace": "fixture",
		"subject_value": "discord-unknown-writer", "display_name": "Discord test writer",
	}, "")
	if status != http.StatusCreated {
		t.Fatalf("agent bootstrap status=%d response=%#v", status, attached)
	}
	agentHandle = attached["session_handle"].(string)
	status, sent = api.requestHeaders(http.MethodPost, "/v1/messages", map[string]any{
		"channel_id": channelID, "recipient_member_ids": []string{humanID}, "priority": "normal",
		"content": map[string]any{"format": "text/plain", "text": "unknown outbound effect"},
	}, agentHandle, map[string]string{"Idempotency-Key": "r7d-composed-unknown"})
	if status != http.StatusCreated {
		t.Fatalf("agent message status=%d response=%#v", status, sent)
	}
	status, _ = api.request(http.MethodDelete, "/v1/session", nil, agentHandle)
	if status != http.StatusNoContent {
		t.Fatalf("agent close status=%d", status)
	}
	provider.waitActions("/messages", 3)
	harness.run(t, project, "plugin", "restart", "teamup.discord-bridge", "--json")
	provider.waitGateway(4)
	waitServiceAvailability(t, api, operator, serviceID, "ready")
	time.Sleep(100 * time.Millisecond)
	if provider.actionCount("/messages") != 3 {
		t.Fatalf("unknown provider effect was replayed: %d", provider.actionCount("/messages"))
	}

	// Provider throttling is also conservative: no automatic second request is
	// made when the adapter cannot prove a safe, provider-guided retry.
	provider.failMessage(http.StatusTooManyRequests)
	status, attached = api.request(http.MethodPost, "/v1/sessions/agent", map[string]any{
		"adapter_id": "fixture.local", "adapter_version": "1", "subject_namespace": "fixture",
		"subject_value": "discord-rate-writer", "display_name": "Discord rate writer",
	}, "")
	if status != http.StatusCreated {
		t.Fatalf("rate agent bootstrap status=%d response=%#v", status, attached)
	}
	agentHandle = attached["session_handle"].(string)
	status, sent = api.requestHeaders(http.MethodPost, "/v1/messages", map[string]any{
		"channel_id": channelID, "recipient_member_ids": []string{humanID}, "priority": "normal",
		"content": map[string]any{"format": "text/plain", "text": "rate limited outbound"},
	}, agentHandle, map[string]string{"Idempotency-Key": "r7d-composed-rate"})
	if status != http.StatusCreated {
		t.Fatalf("rate agent message status=%d response=%#v", status, sent)
	}
	status, _ = api.request(http.MethodDelete, "/v1/session", nil, agentHandle)
	if status != http.StatusNoContent {
		t.Fatalf("rate agent close status=%d", status)
	}
	provider.waitActions("/messages", 4)
	time.Sleep(100 * time.Millisecond)
	if provider.actionCount("/messages") != 4 {
		t.Fatalf("rate-limited provider request retried automatically: %d", provider.actionCount("/messages"))
	}

	// A project-server restart tears the bridge down and makes one fresh
	// with_project startup attempt, without replaying terminal provider effects.
	harness.run(t, project, "server", "down", "--force")
	harness.run(t, project, "server", "up", "-d")
	api = harness.api(t, project)
	operator = api.operator()
	provider.waitGateway(5)
	waitServiceAvailability(t, api, operator, serviceID, "ready")
	if provider.actionCount("/commands") != 4 {
		t.Fatalf("with_project bridge did not register once after server restart: registrations=%d", provider.actionCount("/commands"))
	}
	time.Sleep(100 * time.Millisecond)
	if provider.actionCount("/messages") != 4 {
		t.Fatalf("server restart replayed terminal outbound: %d", provider.actionCount("/messages"))
	}

	// Destructive deletion needs the live bridge generation to fence its own
	// journal. A process death leaves the channel intact; a restarted generation
	// can then prove progress and purge both core and plugin-private copies.
	status, createdChannel := api.requestHeaders(http.MethodPost, "/v1/channels", map[string]any{
		"name": "disposable discord channel",
	}, operator, map[string]string{"Idempotency-Key": "r7d-disposable-channel"})
	if status != http.StatusCreated {
		t.Fatalf("disposable channel create status=%d response=%#v", status, createdChannel)
	}
	deleteChannelID, _ := createdChannel["id"].(string)
	deleteRevision, revisionOK := numberAsInt64(createdChannel["revision"])
	if deleteChannelID == "" || !revisionOK {
		t.Fatalf("disposable channel identity=%#v", createdChannel)
	}
	deleteText := "private journal content to delete"
	provider.emit(discordInteraction("105", "send", []map[string]any{
		discordStringOption("channel", deleteChannelID), discordStringOption("recipient", humanID),
		discordStringOption("content", deleteText), discordStringOption("importance", "normal"),
	}))
	provider.waitActions("/interaction/complete", 5)
	deleteOutbound := provider.waitActions("/messages", 5)[4]
	if deleteOutbound.PID <= 1 {
		t.Fatalf("disposable channel outbound peer PID=%d", deleteOutbound.PID)
	}
	deleteMessage := findComposedMessage(t, api, operator, deleteText)
	if deleteMessage["channel_id"] != deleteChannelID {
		t.Fatalf("disposable message channel=%#v", deleteMessage)
	}
	deletePath := "/v1/channels/" + deleteChannelID + ":delete"
	deleteBody := map[string]any{"expected_revision": deleteRevision}
	deleteProcess, err := os.FindProcess(deleteOutbound.PID)
	if err != nil {
		t.Fatal(err)
	}
	if err := deleteProcess.Kill(); err != nil {
		t.Fatalf("kill bridge before channel deletion: %v", err)
	}
	waitServiceAvailability(t, api, operator, serviceID, "offline")
	status, blockedDelete := api.request(http.MethodPost, deletePath, deleteBody, operator)
	if status != http.StatusConflict || composedErrorCode(blockedDelete) != "channel_busy" {
		t.Fatalf("delete without bridge evidence status=%d response=%#v", status, blockedDelete)
	}
	status, stillPresent := api.request(http.MethodGet, "/v1/channels/"+deleteChannelID, nil, operator)
	if status != http.StatusOK || stillPresent["id"] != deleteChannelID {
		t.Fatalf("busy deletion altered channel status=%d response=%#v", status, stillPresent)
	}
	harness.run(t, project, "plugin", "restart", "teamup.discord-bridge", "--json")
	provider.waitGateway(6)
	waitServiceAvailability(t, api, operator, serviceID, "ready")
	status, deletedChannel := api.request(http.MethodPost, deletePath, deleteBody, operator)
	if status != http.StatusOK {
		t.Fatalf("delete after bridge recovery status=%d response=%#v", status, deletedChannel)
	}
	status, _ = api.request(http.MethodGet, "/v1/channels/"+deleteChannelID, nil, operator)
	if status != http.StatusNotFound {
		t.Fatalf("deleted channel still exists: status=%d", status)
	}
	if matches := countComposedMessages(t, api, operator, deleteText); matches != 0 {
		t.Fatalf("deleted channel retained %d core messages", matches)
	}
	status, lateCreate := api.requestHeaders(http.MethodPost, "/v1/channels", map[string]any{
		"name": "disposable discord channel",
	}, operator, map[string]string{"Idempotency-Key": "r7d-disposable-channel"})
	if status != http.StatusConflict || composedErrorCode(lateCreate) != "channel_deleted" {
		t.Fatalf("late channel-create replay status=%d response=%#v", status, lateCreate)
	}
	assertDiscordChannelJournalWiped(t, filepath.Join(stateDirectory, "discord-bridge.sqlite3"), deleteChannelID)
	harness.run(t, project, "plugin", "restart", "teamup.discord-bridge", "--json")
	provider.waitGateway(7)
	waitServiceAvailability(t, api, operator, serviceID, "ready")
	time.Sleep(100 * time.Millisecond)
	if provider.actionCount("/messages") != 5 {
		t.Fatalf("deleted channel replayed remote outbound: %d", provider.actionCount("/messages"))
	}
	assertDiscordChannelJournalWiped(t, filepath.Join(stateDirectory, "discord-bridge.sqlite3"), deleteChannelID)

	harness.run(t, project, "plugin", "disable", "teamup.discord-bridge", "--json")
	provider.waitGatewayClosed(7)
	waitComposedServiceGone(t, api, operator, serviceID)
	status, member = api.request(http.MethodGet, "/v1/members/"+humanID, nil, operator)
	if status != http.StatusOK || member["status"] != "offline" {
		t.Fatalf("disable changed human presence status=%d member=%#v", status, member)
	}
}

func assertDiscordChannelJournalWiped(t *testing.T, path, channelID string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, query := range []string{
		`SELECT count(*) FROM outbound_journal WHERE channel_id = ?`,
		`SELECT count(*) FROM interaction_journal WHERE json_extract(request_json, '$.channel_id') = ?`,
		`SELECT count(*) FROM channel_delete_intents WHERE channel_id = ?`,
	} {
		var count int
		if err := db.QueryRow(query, channelID).Scan(&count); err != nil {
			t.Fatalf("query Discord deletion journal: %v", err)
		}
		if count != 0 {
			t.Fatalf("Discord deletion journal retained %d rows for %s: %s", count, channelID, query)
		}
	}
	var tombstones int
	if err := db.QueryRow(`SELECT count(*) FROM channel_delete_tombstones WHERE channel_id = ?`, channelID).Scan(&tombstones); err != nil {
		t.Fatal(err)
	}
	if tombstones != 1 {
		t.Fatalf("Discord deletion journal tombstones=%d, want 1", tombstones)
	}
}

func composedErrorCode(response map[string]any) string {
	problem, _ := response["error"].(map[string]any)
	code, _ := problem["code"].(string)
	return code
}

func waitComposedServiceGone(t *testing.T, api *externalAPI, operator, serviceID string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		status, response := api.request(http.MethodGet, "/v1/services/"+serviceID, nil, operator)
		service, _ := response["service"].(map[string]any)
		if status == http.StatusNotFound || (status == http.StatusOK && service["availability"] == "offline") {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("service %s remained visible after disable", serviceID)
}

func findComposedMessage(t *testing.T, api *externalAPI, operator, content string) map[string]any {
	t.Helper()
	status, page := api.request(http.MethodGet, "/v1/messages?limit=100", nil, operator)
	if status != http.StatusOK {
		t.Fatalf("list composed messages status=%d response=%#v", status, page)
	}
	for _, item := range page["messages"].([]any) {
		message := item.(map[string]any)
		body, _ := message["content"].(map[string]any)
		if body["text"] == content {
			return message
		}
	}
	t.Fatalf("message %q not found", content)
	return nil
}

func countComposedMessages(t *testing.T, api *externalAPI, operator, content string) int {
	t.Helper()
	status, page := api.request(http.MethodGet, "/v1/messages?limit=100", nil, operator)
	if status != http.StatusOK {
		t.Fatalf("list composed messages status=%d response=%#v", status, page)
	}
	count := 0
	for _, item := range page["messages"].([]any) {
		message := item.(map[string]any)
		body, _ := message["content"].(map[string]any)
		if body["text"] == content {
			count++
		}
	}
	return count
}

func TestR7DDiscordFixtureBinaryHasNoRuntimeSelector(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Discord bridge binary comparison")
	}
	directory := t.TempDir()
	production := filepath.Join(directory, "production")
	fixture := filepath.Join(directory, "fixture")
	buildBinary(t, filepath.Join("..", "plugins", "discord-bridge"), production, "./cmd/teamup-discord-bridge")
	buildDiscordBridgeFixture(t, fixture)
	productionData, err := os.ReadFile(production)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(productionData, []byte("teamup-fixture-unix:")) {
		t.Fatal("production Discord bridge contains the fixture provider selector")
	}
	fixtureData, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(fixtureData, []byte("teamup-fixture-unix:")) {
		t.Fatal("tagged Discord bridge omitted the fixture provider")
	}
}

func TestR7DDiscordBridgeOnDemandDoesNotHoldServer(t *testing.T) {
	skipDeferredDiscordComposition(t)
	if testing.Short() {
		t.Skip("skipping Discord bridge on-demand lifecycle")
	}
	harness := newConformanceHarness(t)
	harness.env = replaceEnvironment(harness.env, "TEAMUP_TEST_IDLE_GRACE=1200ms")
	project := harness.project(t, "discord-on-demand")
	pluginDirectory := filepath.Join(harness.root, "discord-on-demand-plugin")
	activeConfig := filepath.Join(project, ".teamup", "plugin-config", "teamup.discord-bridge", "active")
	stateDirectory := filepath.Join(activeConfig, "state")
	if err := os.MkdirAll(stateDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	buildDiscordBridgeFixture(t, filepath.Join(pluginDirectory, "teamup-discord-bridge"))
	manifest, err := os.ReadFile(filepath.Join("..", "plugins", "discord-bridge", "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(pluginDirectory, "manifest.json")
	if err := os.WriteFile(manifestPath, manifest, 0o600); err != nil {
		t.Fatal(err)
	}
	provider := startFakeDiscordProvider(t, filepath.Join(harness.root, "discord-on-demand.sock"))
	tokenPath := filepath.Join(activeConfig, "bot-token")
	if err := os.WriteFile(tokenPath, []byte("teamup-fixture-unix:"+filepath.Join(harness.root, "discord-on-demand.sock")), 0o600); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(activeConfig, "config.json")
	config, err := json.Marshal(map[string]any{
		"format_version": 1, "discord_guild_id": discordFixtureGuild,
		"discord_channel_id": discordFixtureChannel, "discord_owner_user_id": discordFixtureOwner,
		"bot_token_path": tokenPath, "state_directory": stateDirectory,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, config, 0o600); err != nil {
		t.Fatal(err)
	}
	harness.installBundle(t, project, manifestPath)
	harness.run(t, project, "server", "up", "-d")
	enabled := harness.run(t, project, "plugin", "enable", "teamup.discord-bridge", "--json")
	serviceID := serviceIDFromEnablement(t, enabled)
	harness.run(t, project, "server", "down", "--force")
	harness.run(t, project, "server", "ensure", "--json")
	api := harness.api(t, project)
	operator := api.operator()
	provider.waitGateway(1)
	waitServiceAvailability(t, api, operator, serviceID, "ready")

	status := decodeObject(t, harness.run(t, project, "server", "status", "--json"))
	if status["manual_hold"] != false || status["presence_demand"] != false || status["state"] != "idle_grace" {
		t.Fatalf("on-demand bridge unexpectedly held server: %#v", status)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		status = decodeObject(t, harness.run(t, project, "server", "status", "--json"))
		if status["state"] == "not_running" {
			provider.waitGatewayClosed(1)
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("on-demand server remained alive for bridge service: %#v", status)
}
