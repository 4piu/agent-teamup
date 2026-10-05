//go:build linux

package runtime

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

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

func TestIdleGraceIsNotExtendedByUnchangedAbsence(t *testing.T) {
	server := &childServer{idleGrace: 100 * time.Millisecond, idleFire: make(chan uint64, 1)}
	server.mu.Lock()
	server.resetIdleLocked()
	firstTimer, firstDeadline, firstGeneration := server.idle, server.idleDeadline, server.idleGeneration
	server.mu.Unlock()
	defer firstTimer.Stop()

	for range 3 {
		time.Sleep(20 * time.Millisecond) // Model healthy reaper ticks shorter than grace.
		server.mu.Lock()
		server.resetIdleLocked()
		if server.idle != firstTimer || !server.idleDeadline.Equal(firstDeadline) || server.idleGeneration != firstGeneration {
			server.mu.Unlock()
			t.Fatal("unchanged absence restarted the idle grace")
		}
		server.mu.Unlock()
	}

	select {
	case generation := <-server.idleFire:
		server.mu.Lock()
		applies := server.idleExpiryAppliesLocked(generation)
		server.mu.Unlock()
		if !applies || generation != firstGeneration {
			t.Fatalf("idle expiry generation %d did not apply to original deadline", generation)
		}
	case <-time.After(time.Second):
		t.Fatal("idle grace did not expire after unchanged absence")
	}
}

func TestDemandTransitionCancelsGraceAndOldExpiryCannotStopNewInterval(t *testing.T) {
	server := &childServer{idleGrace: time.Hour, idleFire: make(chan uint64, 1)}
	server.mu.Lock()
	server.resetIdleLocked()
	oldGeneration, oldDeadline := server.idleGeneration, server.idleDeadline
	server.idleFire <- oldGeneration // The old timer fired just before demand returned.
	server.fixtureDemand = true
	server.resetIdleLocked()
	if server.idle != nil || !server.idleDeadline.IsZero() || len(server.idleFire) != 0 {
		server.mu.Unlock()
		t.Fatal("new demand did not cancel and drain old idle expiry")
	}
	server.fixtureDemand = false
	server.resetIdleLocked()
	newGeneration, newDeadline, newTimer := server.idleGeneration, server.idleDeadline, server.idle
	server.mu.Unlock()
	defer newTimer.Stop()
	if newGeneration == oldGeneration || !newDeadline.After(oldDeadline) {
		t.Fatal("new absence did not start a fresh idle grace")
	}
	server.mu.Lock()
	server.idleDeadline = time.Now().Add(-time.Millisecond) // Even after expiry, the old token is invalid.
	staleApplies := server.idleExpiryAppliesLocked(oldGeneration)
	currentApplies := server.idleExpiryAppliesLocked(newGeneration)
	server.mu.Unlock()
	if staleApplies || !currentApplies {
		t.Fatalf("expiry identities: stale=%t current=%t", staleApplies, currentApplies)
	}
}

func armExpiredIdle(t *testing.T, server *childServer) uint64 {
	t.Helper()
	server.mu.Lock()
	defer server.mu.Unlock()
	server.resetIdleLocked()
	if server.idle == nil {
		t.Fatal("idle timer was not armed")
	}
	server.idle.Stop()
	server.idleDeadline = time.Now().Add(-time.Millisecond)
	return server.idleGeneration
}

func newDrainTestServer(t *testing.T) (*childServer, *storage.Store, chat.BootstrapResult, session.Issued) {
	t.Helper()
	store, err := storage.Open(runtimeTestProjectID, filepath.Join(t.TempDir(), "state", "room.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	manager, err := session.NewManager("runtime-drain-test", session.Config{})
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
		repository: repository, store: store, state: "ready", idleGrace: time.Second,
		idleFire: make(chan uint64, 1), stop: make(chan stopRequest, 1),
		effectDrain: 25 * time.Millisecond, shutdownBudget: 200 * time.Millisecond,
	}
	api, err := httpapi.New(httpapi.Config{Repository: repository, Ready: server.isReady})
	if err != nil {
		t.Fatal(err)
	}
	server.api = api
	return server, store, boot, operator
}

func TestBeginDrainIsIdempotentStartsBudgetAtRequestAndFreezesControls(t *testing.T) {
	server, store, boot, operator := newDrainTestServer(t)
	blocker, err := store.BeginWrite(context.Background())
	if err != nil {
		t.Fatal(err)
	}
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
	if manual.Code != http.StatusServiceUnavailable || server.manual {
		t.Fatalf("manual hold during drain status=%d manual=%t", manual.Code, server.manual)
	}
	presence := httptest.NewRecorder()
	server.testPresence(presence, httptest.NewRequest(http.MethodPost, "/_test/presence?active=true", nil))
	if presence.Code != http.StatusServiceUnavailable || server.fixtureDemand {
		t.Fatalf("test presence during drain status=%d presence=%t", presence.Code, server.fixtureDemand)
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

func TestIdleExpiryAndFreshAttachmentHaveOneAdmissionOrder(t *testing.T) {
	t.Run("attachment wins", func(t *testing.T) {
		server, _, _, operator := newDrainTestServer(t)
		if _, err := server.repository.CloseSession(context.Background(), operator.Handle); err != nil {
			t.Fatal(err)
		}
		server.refreshDemand()
		generation := armExpiredIdle(t, server)
		attached, err := enrollAndAttach(server, chat.AgentSessionRequest{
			Subject:     chat.AgentSubject{Namespace: "fixture", Value: "idle-attach-winner"},
			DisplayName: "Idle attach winner", AdapterID: "fixture.local", AdapterVersion: "1",
		})
		if err != nil {
			t.Fatal(err)
		}
		// Deliberately do not refresh the runtime cache: the irreversible stop
		// decision must use fresh durable presence under the mutation gate.
		accepted, err := server.beginIdleDrain(generation)
		if err != nil || accepted || server.repository.IsDraining() {
			t.Fatalf("idle drain after attachment accepted=%t draining=%t err=%v", accepted, server.repository.IsDraining(), err)
		}
		if _, err := server.repository.Heartbeat(context.Background(), attached.Issued.Handle); err != nil {
			t.Fatalf("winning attachment was not usable: %v", err)
		}
	})

	t.Run("expiry wins", func(t *testing.T) {
		server, _, _, operator := newDrainTestServer(t)
		if _, err := server.repository.CloseSession(context.Background(), operator.Handle); err != nil {
			t.Fatal(err)
		}
		server.refreshDemand()
		generation := armExpiredIdle(t, server)
		accepted, err := server.beginIdleDrain(generation)
		if err != nil || !accepted || !server.repository.IsDraining() {
			t.Fatalf("idle drain accepted=%t draining=%t err=%v", accepted, server.repository.IsDraining(), err)
		}
		_, err = enrollAndAttach(server, chat.AgentSessionRequest{
			Subject:     chat.AgentSubject{Namespace: "fixture", Value: "idle-stop-winner"},
			DisplayName: "Idle stop loser", AdapterID: "fixture.local", AdapterVersion: "1",
		})
		if !errors.Is(err, chat.ErrServerStopping) {
			t.Fatalf("attachment after idle drain = %v", err)
		}
	})
}

func TestIdleExpiryAndManualHoldHaveOneAdmissionOrder(t *testing.T) {
	t.Run("hold wins", func(t *testing.T) {
		server, _, _, operator := newDrainTestServer(t)
		if _, err := server.repository.CloseSession(context.Background(), operator.Handle); err != nil {
			t.Fatal(err)
		}
		server.refreshDemand()
		generation := armExpiredIdle(t, server)
		response := httptest.NewRecorder()
		server.manualHold(response, httptest.NewRequest(http.MethodPost, "/control/manual-hold", nil))
		if response.Code != http.StatusOK || !server.manual {
			t.Fatalf("manual hold response=%d manual=%t", response.Code, server.manual)
		}
		accepted, err := server.beginIdleDrain(generation)
		if err != nil || accepted || server.repository.IsDraining() {
			t.Fatalf("idle drain after hold accepted=%t draining=%t err=%v", accepted, server.repository.IsDraining(), err)
		}
	})

	t.Run("expiry wins at barrier", func(t *testing.T) {
		server, _, _, operator := newDrainTestServer(t)
		if _, err := server.repository.CloseSession(context.Background(), operator.Handle); err != nil {
			t.Fatal(err)
		}
		server.refreshDemand()
		entered := make(chan struct{})
		release := make(chan struct{})
		stopDone := make(chan error, 1)
		go func() {
			accepted, err := server.repository.BeginIdleDrain(context.Background(), func() bool {
				close(entered)
				<-release
				return true
			})
			if err == nil && !accepted {
				err = errors.New("idle drain was not accepted")
			}
			stopDone <- err
		}()
		<-entered
		holdDone := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			response := httptest.NewRecorder()
			server.manualHold(response, httptest.NewRequest(http.MethodPost, "/control/manual-hold", nil))
			holdDone <- response
		}()
		close(release)
		if err := <-stopDone; err != nil {
			t.Fatal(err)
		}
		response := <-holdDone
		if response.Code != http.StatusServiceUnavailable || server.manual {
			t.Fatalf("losing manual hold response=%d manual=%t", response.Code, server.manual)
		}
	})
}

func TestPresenceRefreshCallbacksCannotApplyOutOfOrder(t *testing.T) {
	server, _, _, operator := newDrainTestServer(t)
	if _, err := server.repository.CloseSession(context.Background(), operator.Handle); err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	applied := make(chan bool, 2)
	firstDone := make(chan error, 1)
	go func() {
		firstDone <- server.repository.RefreshPresenceDemand(context.Background(), func(value bool) {
			close(entered)
			<-release
			applied <- value
		})
	}()
	<-entered
	attachDone := make(chan error, 1)
	go func() {
		_, err := enrollAndAttach(server, chat.AgentSessionRequest{
			Subject:     chat.AgentSubject{Namespace: "fixture", Value: "ordered-refresh"},
			DisplayName: "Ordered refresh", AdapterID: "fixture.local", AdapterVersion: "1",
		})
		attachDone <- err
	}()
	close(release)
	if err := <-firstDone; err != nil {
		t.Fatal(err)
	}
	if err := <-attachDone; err != nil {
		t.Fatal(err)
	}
	if err := server.repository.RefreshPresenceDemand(context.Background(), func(value bool) { applied <- value }); err != nil {
		t.Fatal(err)
	}
	if first, second := <-applied, <-applied; first || !second {
		t.Fatalf("ordered demand samples = %t, %t; want false, true", first, second)
	}
}

func startRuntimeTestDelivery(t *testing.T, server *childServer, boot chat.BootstrapResult, operator session.Issued) (chat.AgentAttachment, chat.DeliveryInput, string) {
	t.Helper()
	agent, err := enrollAndAttach(server, chat.AgentSessionRequest{
		Subject:     chat.AgentSubject{Namespace: "fixture", Value: "runtime-drain"},
		DisplayName: "Runtime drain agent", AdapterID: "fixture.local", AdapterVersion: "1",
	})
	if err != nil {
		t.Fatal(err)
	}
	observedAt := time.Now().UTC()
	_, err = server.repository.PublishAgentStatus(context.Background(), agent.Issued.Handle, chat.AgentStatusRequest{
		Status: "idle", ObservedAt: &observedAt, NativeSupport: chat.NativeSupport{Start: true, Queue: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	accepted, err := server.repository.SendMessage(context.Background(), chat.ActorFromSession(operator.Session), chat.SendMessageRequest{
		ChannelID: boot.Global.ID, RecipientIDs: []string{agent.Member.ID}, ContentFormat: "text/plain",
		ContentText: "runtime drain delivery", Priority: "normal", IdempotencyKey: "runtime-drain-delivery",
	})
	if err != nil || len(accepted.Deliveries) != 1 {
		t.Fatalf("admit runtime delivery = %#v, %v", accepted, err)
	}
	started, err := server.repository.StartDeliveryInput(context.Background(), chat.ActorFromSession(agent.Issued.Session),
		chat.StartDeliveryInputRequest{Kind: "live", DeliveryID: accepted.Deliveries[0].ID, ExpectedRevision: 1, IdempotencyKey: "runtime-drain-input"})
	if err != nil || started.Input == nil || started.Input.State != "executing" {
		t.Fatalf("start runtime delivery = %#v, %v", started, err)
	}
	return agent, *started.Input, accepted.Deliveries[0].ID
}

func TestCompleteDomainDrainWakesForFinishBeforeDeadline(t *testing.T) {
	server, _, boot, operator := newDrainTestServer(t)
	server.effectDrain = time.Second
	server.shutdownBudget = 2 * time.Second
	agent, input, deliveryID := startRuntimeTestDelivery(t, server, boot, operator)
	server.beginDrain()
	drainDone := make(chan error, 1)
	startedAt := time.Now()
	go func() {
		drainDone <- server.completeDomainDrain()
	}()
	if _, err := server.repository.FinishDeliveryInput(context.Background(), chat.ActorFromSession(agent.Issued.Session), input.ID,
		chat.FinishDeliveryInputRequest{ExpectedRevision: input.Revision, Outcome: "succeeded", Boundary: "accepted"}); err != nil {
		t.Fatal(err)
	}
	if err := <-drainDone; err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(startedAt); elapsed >= server.effectDrain/2 {
		t.Fatalf("finish did not wake drain promptly: %s", elapsed)
	}
	got, err := server.repository.GetDelivery(context.Background(), deliveryID)
	if err != nil || got.State != chat.DeliverySucceeded {
		t.Fatalf("finished delivery = %#v, %v", got, err)
	}
}

func TestCompleteDomainDrainDeadlineMakesExecutionUnknown(t *testing.T) {
	server, _, boot, operator := newDrainTestServer(t)
	server.effectDrain = 20 * time.Millisecond
	server.shutdownBudget = 200 * time.Millisecond
	_, _, deliveryID := startRuntimeTestDelivery(t, server, boot, operator)
	server.beginDrain()
	if err := server.completeDomainDrain(); err != nil {
		t.Fatal(err)
	}
	got, err := server.repository.GetDelivery(context.Background(), deliveryID)
	if err != nil || got.State != chat.DeliveryOutcomeUnknown || got.TerminalCode != "server_shutdown" {
		t.Fatalf("deadline delivery = %#v, %v", got, err)
	}
}

func TestCompleteDomainDrainRevokesSessionsWithinSharedDeadline(t *testing.T) {
	server, store, _, operator := newDrainTestServer(t)
	server.beginDrain()
	if err := server.completeDomainDrain(); err != nil {
		t.Fatal(err)
	}
	var status, code string
	if err := store.DB().QueryRow(`SELECT status, close_code FROM logical_sessions WHERE session_id = ?`,
		operator.Session.ID).Scan(&status, &code); err != nil {
		t.Fatal(err)
	}
	if status != "revoked" || code != "server_shutdown" {
		t.Fatalf("shutdown session status=%q code=%q", status, code)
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
