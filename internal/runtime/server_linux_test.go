//go:build linux

package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/activity"
	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/httpapi"
	"github.com/4piu/agent-teamup/internal/session"
	"github.com/4piu/agent-teamup/internal/storage"
)

const runtimeTestProjectID = "prj_00000000000000000000000000"

func TestServerChildProcessConfigurationSeparatesDetachedAndForegroundLifetime(t *testing.T) {
	workingDirectory := t.TempDir()
	detached := exec.Command("true")
	configureServerChildCommand(detached, workingDirectory, false)
	if detached.Dir != workingDirectory || detached.SysProcAttr == nil || !detached.SysProcAttr.Setsid || detached.SysProcAttr.Pdeathsig != 0 {
		t.Fatalf("detached child configuration dir=%q attr=%#v", detached.Dir, detached.SysProcAttr)
	}
	foreground := exec.Command("true")
	configureServerChildCommand(foreground, workingDirectory, true)
	if foreground.Dir != workingDirectory || foreground.SysProcAttr == nil || foreground.SysProcAttr.Setsid || foreground.SysProcAttr.Pdeathsig != syscall.SIGTERM {
		t.Fatalf("foreground child configuration dir=%q attr=%#v", foreground.Dir, foreground.SysProcAttr)
	}
}

func TestServiceSessionTestDurationsAreGuardedAndValidated(t *testing.T) {
	t.Setenv("TEAMUP_ENABLE_TEST_COMMANDS", "")
	t.Setenv("TEAMUP_TEST_SERVICE_LEASE", "800ms")
	t.Setenv("TEAMUP_TEST_SERVICE_HEARTBEAT", "150ms")
	t.Setenv("TEAMUP_TEST_SERVICE_REAP", "50ms")
	config, err := testServiceSessionConfig()
	if err != nil || config.LeaseDuration != 0 {
		t.Fatalf("unguarded service-session config = %#v, %v", config, err)
	}
	t.Setenv("TEAMUP_ENABLE_TEST_COMMANDS", "1")
	config, err = testServiceSessionConfig()
	if err != nil || config.LeaseDuration != 800*time.Millisecond ||
		config.HeartbeatRecommendation != 150*time.Millisecond || config.ReapInterval != 50*time.Millisecond {
		t.Fatalf("guarded service-session config = %#v, %v", config, err)
	}
	t.Setenv("TEAMUP_TEST_SERVICE_HEARTBEAT", "900ms")
	if _, err := testServiceSessionConfig(); err == nil {
		t.Fatal("heartbeat not shorter than lease was accepted")
	}
	t.Setenv("TEAMUP_TEST_SERVICE_HEARTBEAT", "150ms")
	t.Setenv("TEAMUP_TEST_SERVICE_REAP", "")
	if _, err := testServiceSessionConfig(); err == nil {
		t.Fatal("partial service-session test configuration was accepted")
	}
}

func newDrainTestServer(t *testing.T) (*childServer, *storage.Store, chat.BootstrapResult, session.Issued) {
	t.Helper()
	return newDrainTestServerWithSessions(t, session.Config{})
}

func newDrainTestServerWithSessions(t *testing.T, sessionConfig session.Config) (*childServer, *storage.Store, chat.BootstrapResult, session.Issued) {
	t.Helper()
	store, err := storage.Open(runtimeTestProjectID, filepath.Join(t.TempDir(), "state", "room.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	manager, err := session.NewManager("runtime-drain-test", sessionConfig)
	if err != nil {
		t.Fatal(err)
	}
	repository, err := chat.New(context.Background(), store, manager, chat.Config{})
	if err != nil {
		t.Fatal(err)
	}
	boot, err := repository.BootstrapProject(context.Background(), "Owner", "")
	if err != nil {
		t.Fatal(err)
	}
	operator, err := repository.IssueOperatorSession(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	server := &childServer{
		repository: repository, store: store, state: "ready",
		idleTimeout: time.Millisecond, stop: make(chan stopRequest, 1),
		shutdownBudget: 200 * time.Millisecond,
	}
	server.gate = activity.New(activity.Config{IdleTimeout: time.Millisecond, Recheck: time.Millisecond})
	server.gate.SetReady()
	api, err := httpapi.New(httpapi.Config{Repository: repository, Ready: server.isReady, Gate: server.gate})
	if err != nil {
		t.Fatal(err)
	}
	server.api = api
	return server, store, boot, operator
}

func TestBeginDrainIsIdempotentStartsBudgetAtRequestAndFreezesControls(t *testing.T) {
	server, store, boot, operator := newDrainTestServer(t)
	api, err := httpapi.New(httpapi.Config{
		Repository: server.repository, Ready: server.isReady, Gate: server.gate, Profiling: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	server.api = api
	mux := http.NewServeMux()
	api.Register(mux)
	ctx, cancel := context.WithCancel(context.Background())
	profile := &drainProfileProbe{
		Context: ctx, ResponseRecorder: httptest.NewRecorder(), recording: make(chan struct{}),
	}
	request := httptest.NewRequest(http.MethodGet, "/v1/diagnostics/profiles/cpu?seconds=2", nil).WithContext(profile)
	request.Header.Set("Authorization", "TeamupSession "+string(operator.Handle))
	request.Header.Set(activity.IntentHeader, activity.IntentPassive)
	profileDone := make(chan struct{})
	go func() {
		defer close(profileDone)
		mux.ServeHTTP(profile, request)
	}()
	defer func() {
		cancel()
		<-profileDone
	}()
	select {
	case <-profile.recording:
	case <-profileDone:
		t.Fatalf("CPU profile did not start: status=%d body=%s", profile.Code, profile.Body)
	case <-time.After(time.Second):
		t.Fatal("CPU profile did not start")
	}

	blocker, err := store.BeginWrite(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback()
	mutationDone := make(chan error, 1)
	go func() {
		_, updateErr := server.repository.UpdateMemberMetadata(context.Background(),
			chat.ActorFromSession(operator.Session), boot.Human.ID, boot.Human.Revision, "Owner", "updated")
		mutationDone <- updateErr
	}()
	deadline := time.Now().Add(time.Second)
	for store.DB().Stats().InUse < 2 {
		if time.Now().After(deadline) {
			_ = blocker.Rollback()
			t.Fatal("mutation did not acquire repository serialization and a database connection")
		}
		time.Sleep(time.Millisecond)
	}
	drainDone := make(chan struct{})
	requestedAt := time.Now()
	go func() {
		server.beginDrain()
		close(drainDone)
	}()

	deadline = time.Now().Add(100 * time.Millisecond)
	for {
		server.mu.Lock()
		started := server.drainStarted
		server.mu.Unlock()
		if !started.IsZero() {
			if started.Before(requestedAt) || started.Sub(requestedAt) > 50*time.Millisecond {
				t.Fatalf("drain budget started at %s for request at %s", started, requestedAt)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("drain start time was not recorded while repository gate waited")
		}
		time.Sleep(time.Millisecond)
	}

	manual := httptest.NewRecorder()
	server.manualHold(manual, httptest.NewRequest(http.MethodPost, "/control/manual-hold", nil))
	if manual.Code != http.StatusServiceUnavailable {
		t.Fatalf("manual hold during drain status=%d", manual.Code)
	}
	select {
	case <-profileDone:
		var result struct {
			Error struct{ Code, Message string }
		}
		if err := json.Unmarshal(profile.Body.Bytes(), &result); err != nil ||
			profile.Code != http.StatusServiceUnavailable || result.Error.Code != "server_stopping" ||
			result.Error.Message != "server is stopping" {
			t.Errorf("profile during pending domain drain: status=%d type=%s error=%+v, want 503 server_stopping",
				profile.Code, profile.Header().Get("Content-Type"), result.Error)
		}
	case <-time.After(3 * time.Second):
		t.Error("CPU profile remained open during pending domain drain")
	}

	if err := blocker.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := <-mutationDone; err != nil {
		t.Fatalf("pre-gate mutation = %v", err)
	}
	select {
	case <-drainDone:
	case <-time.After(time.Second):
		t.Fatal("drain gate did not complete")
	}
	firstStarted := server.drainStarted
	server.beginDrain()
	if !server.drainStarted.Equal(firstStarted) || !server.repository.IsDraining() || server.isReady() {
		t.Fatalf("idempotent drain state started=%s first=%s draining=%t ready=%t",
			server.drainStarted, firstStarted, server.repository.IsDraining(), server.isReady())
	}
	server.setState("ready")
	if server.isReady() {
		t.Fatal("late publication acknowledgement restored readiness during drain")
	}
}

type drainProfileProbe struct {
	context.Context
	*httptest.ResponseRecorder
	authenticated atomic.Bool
	recording     chan struct{}
	once          sync.Once
}

func (probe *drainProfileProbe) Header() http.Header {
	probe.authenticated.Store(true)
	return probe.ResponseRecorder.Header()
}

func (probe *drainProfileProbe) Done() <-chan struct{} {
	// The session expiry header has been set. The capture next selects on
	// cancellation after the profiler has started.
	if probe.authenticated.Load() {
		probe.once.Do(func() { close(probe.recording) })
	}
	return probe.Context.Done()
}

// waitIdleDeadline lets the test server's 1 ms deadlines pass.
func waitIdleDeadline() { time.Sleep(5 * time.Millisecond) }

func TestIdleCheckDrainsUnusedServer(t *testing.T) {
	server, _, _, _ := newDrainTestServer(t)
	waitIdleDeadline()
	if !server.checkIdle() || !server.repository.IsDraining() || !server.gate.Draining() {
		t.Fatal("an unused server with no holds did not drain")
	}
	if _, err := server.gate.AdmitUse(context.Background()); !errors.Is(err, activity.ErrDraining) {
		t.Fatalf("use after idle drain = %v", err)
	}
}

func TestAttachedAgentAloneDoesNotHoldServer(t *testing.T) {
	server, _, _, _ := newDrainTestServer(t)
	if _, err := enrollAndAttach(server, chat.AgentSessionRequest{
		Subject:     chat.AgentSubject{Namespace: "fixture", Value: "attached-idle"},
		DisplayName: "Attached idle", AdapterID: "fixture.local", AdapterVersion: "1",
	}); err != nil {
		t.Fatal(err)
	}
	waitIdleDeadline()
	if !server.checkIdle() {
		t.Fatal("a live agent lease kept an unused server up")
	}
	_, err := enrollAndAttach(server, chat.AgentSessionRequest{
		Subject:     chat.AgentSubject{Namespace: "fixture", Value: "after-idle"},
		DisplayName: "After idle", AdapterID: "fixture.local", AdapterVersion: "1",
	})
	if !errors.Is(err, chat.ErrServerStopping) {
		t.Fatalf("attachment after idle drain = %v", err)
	}
}

func TestUnsettledUseAndManualHoldBlockIdle(t *testing.T) {
	server, _, _, _ := newDrainTestServer(t)
	settle, err := server.gate.AdmitUse(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	waitIdleDeadline()
	if server.checkIdle() {
		t.Fatal("drained during an unsettled use")
	}
	settle.Done()
	response := httptest.NewRecorder()
	server.manualHold(response, httptest.NewRequest(http.MethodPost, "/control/manual-hold", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("manual hold = %d", response.Code)
	}
	waitIdleDeadline()
	if server.checkIdle() || server.repository.IsDraining() {
		t.Fatal("drained under a manual hold")
	}
}

func TestFixtureHoldAndUnreadableWorkerCount(t *testing.T) {
	server, store, _, _ := newDrainTestServer(t)
	hold := httptest.NewRecorder()
	server.testHold(hold, httptest.NewRequest(http.MethodPost, "/_test/hold?active=true", nil))
	waitIdleDeadline()
	if server.checkIdle() {
		t.Fatal("drained with the fixture hold")
	}
	server.fixtureHold.Store(false)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	waitIdleDeadline()
	if server.checkIdle() || server.gate.Draining() {
		t.Fatal("an unreadable worker count allowed idle shutdown")
	}
}

func TestCompleteDomainDrainRevokesSessionsWithinSharedDeadline(t *testing.T) {
	server, _, _, operator := newDrainTestServer(t)
	server.beginDrain()
	if err := server.completeDomainDrain(); err != nil {
		t.Fatal(err)
	}
	if _, err := server.repository.LookupSession(context.Background(), operator.Handle); !errors.Is(err, session.ErrSessionRevoked) {
		t.Fatalf("shutdown session = %v", err)
	}
	if time.Now().After(server.shutdownDeadline()) {
		t.Fatal("domain drain exceeded the child shutdown deadline")
	}
}

// enrollAndAttach models a BYOC connector after P3: explicit join, then the
// lookup-only reattach.
func enrollAndAttach(server *childServer, request chat.AgentSessionRequest) (chat.AgentAttachment, error) {
	if _, err := server.repository.EnrollAgent(context.Background(), chat.JoinRequest{
		Subject: request.Subject, DisplayName: request.DisplayName, Description: request.Description,
		AdapterID: request.AdapterID, AdapterVersion: request.AdapterVersion, IdempotencyKey: "fixture-join",
	}); err != nil {
		return chat.AgentAttachment{}, err
	}
	return server.repository.ReattachAgentSession(context.Background(), request)
}

func healthJSON(t *testing.T, server *childServer) map[string]json.RawMessage {
	t.Helper()
	recorder := httptest.NewRecorder()
	server.health(recorder, httptest.NewRequest(http.MethodGet, "/health", nil))
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(recorder.Body.Bytes(), &fields); err != nil {
		t.Fatal(err)
	}
	return fields
}

// The idle fields are always present, as explicit nulls when unavailable.
func TestHealthIdleFieldsAreExplicitNulls(t *testing.T) {
	server, _, _, _ := newDrainTestServer(t)
	server.gate = activity.New(activity.Config{IdleTimeout: time.Hour})
	server.gate.SetReady()
	expect := func(fields map[string]json.RawMessage, name, want string) {
		t.Helper()
		got, ok := fields[name]
		if !ok {
			t.Fatalf("%s is missing", name)
		}
		if want == "set" {
			if string(got) == "null" {
				t.Fatalf("%s is null", name)
			}
			return
		}
		if string(got) != want {
			t.Fatalf("%s = %s, want %s", name, got, want)
		}
	}
	startup := healthJSON(t, server)
	expect(startup, "phase", `"active"`)
	expect(startup, "last_use_at", "set")
	expect(startup, "idle_deadline_at", "set")

	settle, err := server.gate.AdmitUse(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	settle.Done()
	active := healthJSON(t, server)
	expect(active, "phase", `"active"`)
	expect(active, "last_use_at", "set")

	server.gate.SetManual(true)
	held := healthJSON(t, server)
	expect(held, "phase", `"held"`)
	expect(held, "idle_deadline_at", "null")

	unavailable, err := json.Marshal(Status{State: "not_running"})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(unavailable, &fields); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"phase", "last_use_at", "idle_deadline_at"} {
		expect(fields, name, "null")
	}
}

// A lapsed lease is not a release boundary: the executing input holds the
// server until reconciliation commits its terminal transition.
