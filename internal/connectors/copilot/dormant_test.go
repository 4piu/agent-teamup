package copilot

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
)

const copilotDormantMember = "mem_00000000000000000000000004"

// bootstrapCopilotSession probes for passive work and ensures only for a use.
func TestCopilotDiscoveryProbesForPassiveAndEnsuresForUse(t *testing.T) {
	selected, err := runtimecore.Init(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var probes, ensures int
	originalProbe, originalEnsure := probeRuntime, ensureRuntime
	t.Cleanup(func() { probeRuntime, ensureRuntime = originalProbe, originalEnsure })
	probeRuntime = func(context.Context, string) (runtimecore.Status, error) {
		probes++
		return runtimecore.Status{}, runtimecore.ErrNotRunning
	}
	ensureRuntime = func(context.Context, string) (runtimecore.Status, error) {
		ensures++
		return runtimecore.Status{}, errors.New("stop here")
	}
	const subject = "123e4567-e89b-12d3-a456-426614174000"
	if _, _, err := bootstrapCopilotSession(connectorchat.Passive(context.Background()), selected.Root, subject, selected.Binding.ProjectID, nil); !errors.Is(err, runtimecore.ErrNotRunning) || probes != 1 || ensures != 0 {
		t.Fatalf("passive bootstrap: err=%v probes=%d ensures=%d", err, probes, ensures)
	}
	if _, _, err := bootstrapCopilotSession(context.Background(), selected.Root, subject, selected.Binding.ProjectID, nil); err == nil || probes != 1 || ensures != 1 {
		t.Fatalf("use bootstrap: err=%v probes=%d ensures=%d", err, probes, ensures)
	}
}

type copilotFakeCore struct {
	mu       sync.Mutex
	running  bool
	passive  []bool
	sessions int
}

func (core *copilotFakeCore) client() *http.Client {
	return &http.Client{Transport: copilotRoundTrip(func(request *http.Request) (*http.Response, error) {
		if request.Body != nil {
			_, _ = io.Copy(io.Discard, request.Body)
		}
		core.mu.Lock()
		running := core.running
		core.mu.Unlock()
		if !running {
			return nil, errors.New("dial unix: connection refused")
		}
		body := `{}`
		if request.URL.Path == "/v1/snapshot" {
			body = `{"through_sequence":0,"members":[],"channels":[],"cohorts":[],"instructions":[]}`
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
}

func (core *copilotFakeCore) bootstrap(ctx context.Context) (*http.Client, bootstrapResponse, error) {
	core.mu.Lock()
	core.passive = append(core.passive, connectorchat.IsPassive(ctx))
	running := core.running
	if running {
		core.sessions++
	}
	handle := fmt.Sprintf("ses_%d", core.sessions)
	core.mu.Unlock()
	if !running {
		return nil, bootstrapResponse{}, fmt.Errorf("probe: %w", runtimecore.ErrNotRunning)
	}
	var response bootstrapResponse
	response.SessionHandle = handle
	response.Member.ID = copilotDormantMember
	response.Member.AuthorityEpoch = 1
	return core.client(), response, nil
}

type copilotRoundTrip func(*http.Request) (*http.Response, error)

func (function copilotRoundTrip) RoundTrip(request *http.Request) (*http.Response, error) {
	return function(request)
}

// A background loss now recovers by itself: the dormant loop probes and
// reattaches as the same member when the server returns, without Ensure.
func TestCopilotBackgroundLossRecoversThroughDormantLoop(t *testing.T) {
	core := &copilotFakeCore{running: true}
	ctx, cancel := context.WithCancel(context.Background())
	const subject = "123e4567-e89b-12d3-a456-426614174000"
	room := &copilotRoom{ctx: ctx, cancel: cancel, subject: subject, fenced: make(chan struct{}),
		dormantWake: make(chan struct{}, 1), dormantProbeInterval: 20 * time.Millisecond}
	room.attachment = attachment{MemberID: copilotDormantMember, AuthorityEpoch: 1, NativeSubject: subject}
	room.session = roomSession{client: core.client(), handle: "ses_old", generation: 1}
	room.connected = true
	room.bootstrapSession = core.bootstrap
	room.group.Add(1)
	go func() { defer room.group.Done(); room.dormant(ctx) }()
	t.Cleanup(func() {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer closeCancel()
		_ = room.Close(closeCtx)
	})

	core.mu.Lock()
	core.running = false
	core.mu.Unlock()
	if err := room.requestAttached(context.Background(), http.MethodPost, "/v1/session:heartbeat", nil, nil, nil); err == nil {
		t.Fatal("a heartbeat to a stopped server succeeded")
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		core.mu.Lock()
		attempts := len(core.passive)
		core.mu.Unlock()
		if attempts >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the dormant loop did not probe")
		}
		time.Sleep(10 * time.Millisecond)
	}
	core.mu.Lock()
	core.running = true
	core.mu.Unlock()
	for !(room.isConnected() && room.currentSession().generation > 1) {
		if time.Now().After(deadline) {
			t.Fatal("the dormant loop did not reattach")
		}
		time.Sleep(10 * time.Millisecond)
	}
	core.mu.Lock()
	defer core.mu.Unlock()
	for index, passive := range core.passive {
		if !passive {
			t.Fatalf("dormant bootstrap %d was a use", index)
		}
	}
}

func TestCopilotBackgroundOperationsArePassive(t *testing.T) {
	for _, method := range []string{"chat.onboard", "delivery.claim", "delivery.effect_started", "delivery.finish", "session.signal"} {
		if !passiveBridgeOperation(method) {
			t.Errorf("%s is not passive", method)
		}
	}
	for _, method := range []string{"chat.status", "chat.send", "chat.history", "chat.inbox", "chat.acknowledge", "chat.instructions", "chat.send_budget", "chat.leave"} {
		if passiveBridgeOperation(method) {
			t.Errorf("tool %s is passive", method)
		}
	}
}

// A tool call while dormant is a use: failed passive probes never pace it, so
// it starts the server instead of waiting out a retry delay.
func TestCopilotUseWhileDormantStartsTheServer(t *testing.T) {
	core := &copilotFakeCore{running: true}
	ctx, cancel := context.WithCancel(context.Background())
	const subject = "123e4567-e89b-12d3-a456-426614174000"
	room := &copilotRoom{ctx: ctx, cancel: cancel, subject: subject, fenced: make(chan struct{}),
		dormantWake: make(chan struct{}, 1), dormantProbeInterval: 10 * time.Millisecond}
	room.attachment = attachment{MemberID: copilotDormantMember, AuthorityEpoch: 1, NativeSubject: subject}
	room.session = roomSession{client: core.client(), handle: "ses_old", generation: 1}
	room.connected = true
	room.bootstrapSession = func(ctx context.Context) (*http.Client, bootstrapResponse, error) {
		if !connectorchat.IsPassive(ctx) {
			core.mu.Lock()
			core.running = true // a use starts the server
			core.mu.Unlock()
		}
		return core.bootstrap(ctx)
	}
	room.group.Add(1)
	go func() { defer room.group.Done(); room.dormant(ctx) }()
	t.Cleanup(func() {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer closeCancel()
		_ = room.Close(closeCtx)
	})
	core.mu.Lock()
	core.running = false
	core.mu.Unlock()
	_ = room.requestAttached(connectorchat.Passive(context.Background()), http.MethodPost, "/v1/session:heartbeat", nil, nil, nil)
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		core.mu.Lock()
		attempts := len(core.passive)
		core.mu.Unlock()
		if attempts >= 4 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the dormant loop did not keep probing")
		}
	}
	if err := room.request(context.Background(), http.MethodGet, "/v1/snapshot", nil, nil, nil); err != nil {
		t.Fatalf("a use while dormant failed: %v", err)
	}
}
