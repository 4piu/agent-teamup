package codex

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

const codexDormantMember = "mem_00000000000000000000000004"

// bootstrapLocalSession probes for passive work and ensures only for a use.
func TestCodexDiscoveryProbesForPassiveAndEnsuresForUse(t *testing.T) {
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
	profile := codexBYOCProfile()
	if _, _, err := bootstrapLocalSession(connectorchat.Passive(context.Background()), testThreadID, profile, "", nil, nil); !errors.Is(err, runtimecore.ErrNotRunning) || probes != 1 || ensures != 0 {
		t.Fatalf("passive bootstrap: err=%v probes=%d ensures=%d", err, probes, ensures)
	}
	if _, _, err := bootstrapLocalSession(context.Background(), testThreadID, profile, "", nil, nil); err == nil || probes != 1 || ensures != 1 {
		t.Fatalf("use bootstrap: err=%v probes=%d ensures=%d", err, probes, ensures)
	}
}

// codexFakeCore answers like a server that can stop and come back, and
// records whether each bootstrap was passive.
type codexFakeCore struct {
	mu       sync.Mutex
	running  bool
	passive  []bool
	sessions int
}

func (core *codexFakeCore) client() *http.Client {
	return &http.Client{Transport: codexRoundTrip(func(request *http.Request) (*http.Response, error) {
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

func (core *codexFakeCore) bootstrap(ctx context.Context) (*http.Client, bootstrapResponse, error) {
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
	response.Member.ID = codexDormantMember
	response.Member.AuthorityEpoch = 1
	return core.client(), response, nil
}

type codexRoundTrip func(*http.Request) (*http.Response, error)

func (function codexRoundTrip) RoundTrip(request *http.Request) (*http.Response, error) {
	return function(request)
}

// Background loss goes dormant, only probes, and reattaches as the same member
// when the server returns.
func TestCodexPassiveLossGoesDormantAndReattaches(t *testing.T) {
	core := &codexFakeCore{running: true}
	ctx, cancel := context.WithCancel(context.Background())
	room := &localRoom{ctx: ctx, cancel: cancel, subject: testThreadID, fenced: make(chan struct{}),
		dormantWake: make(chan struct{}, 1), dormantProbeInterval: 20 * time.Millisecond}
	room.attachment = Attachment{MemberID: codexDormantMember, AuthorityEpoch: 1, NativeSubject: testThreadID}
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
	if err := room.request(connectorchat.Passive(context.Background()), http.MethodPost, "/v1/session:heartbeat", nil, nil, nil); err == nil {
		t.Fatal("a request to a stopped server succeeded")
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
	if room.Attachment().MemberID != codexDormantMember {
		t.Fatalf("attachment = %+v", room.Attachment())
	}
}

// A tool call while dormant is a use: failed passive probes never pace it, so
// it starts the server instead of waiting out a retry delay.
func TestCodexUseWhileDormantStartsTheServer(t *testing.T) {
	core := &codexFakeCore{running: true}
	ctx, cancel := context.WithCancel(context.Background())
	room := &localRoom{ctx: ctx, cancel: cancel, subject: testThreadID, fenced: make(chan struct{}),
		dormantWake: make(chan struct{}, 1), dormantProbeInterval: 10 * time.Millisecond}
	room.attachment = Attachment{MemberID: codexDormantMember, AuthorityEpoch: 1, NativeSubject: testThreadID}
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
	_ = room.request(connectorchat.Passive(context.Background()), http.MethodPost, "/v1/session:heartbeat", nil, nil, nil)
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
