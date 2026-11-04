//go:build acceptance

package hostservice

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type scaleBlockedApp struct {
	serviceApp
	entered chan time.Time
	calls   atomic.Int32
}

func (a *scaleBlockedApp) Candidates(ctx context.Context) ([]adapter.Candidate, error) {
	a.calls.Add(1)
	a.entered <- time.Now()
	select {
	case <-time.After(15 * time.Second):
		return []adapter.Candidate{}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type scaleObservedRoom struct {
	*serviceRoom
	pulses  chan time.Time
	running sync.Map
	stopped sync.Map
}

func (r *scaleObservedRoom) PutWorkerReport(ctx context.Context, id string, raw json.RawMessage) error {
	var d teamup.WorkerReport
	if err := json.Unmarshal(raw, &d); err != nil {
		return err
	}
	if d.State == "running" {
		r.running.Store(id, true)
	}
	if d.State == "stopped" {
		r.stopped.Store(id, true)
	}
	return r.serviceRoom.PutWorkerReport(ctx, id, raw)
}
func (r *scaleObservedRoom) Publish(context.Context, bool, []teamup.PublishedOperation) error {
	r.pulses <- time.Now()
	return nil
}

// A-5: actual host loop, store, actors and managed-link sockets. Only the
// room transport and deliberately slow app are replaced.
func TestSCALEHOSTA5BlockedReadCoalescesAndKeepsThirtyWorkerReports(t *testing.T) {
	b, base, _ := serviceFixture(t)
	base.reports = make(chan teamup.WorkerReport, 10000)
	base.results = make(chan teamup.WorkerCommandResult, 1000)
	base.fetches = make(chan int, 10000)
	room := &scaleObservedRoom{serviceRoom: base, pulses: make(chan time.Time, 10000)}
	app := &scaleBlockedApp{serviceApp: serviceApp{launches: make(chan adapter.Launch, 64), events: make(chan adapter.Event, 64)}, entered: make(chan time.Time, 16)}
	project := filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(b.DataPath))))
	for i := 0; i < 30; i++ {
		args, _ := json.Marshal(map[string]any{"host": "host", "template": "template", "folder": project, "model": "requested", "effort": nil, "autocompact": "auto"})
		base.commands = append(base.commands, teamup.HostCommand{ID: fmt.Sprintf("create-%d", i), MemberID: fmt.Sprintf("member-%d", i), Kind: "create", Args: args})
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, b, room, func() adapter.Adapter { return app }) }()
	t.Cleanup(func() {
		cancel()
		select {
		case e := <-done:
			if e != nil {
				t.Error(e)
			}
		case <-time.After(5 * time.Second):
			t.Error("owned host loop failed to stop")
		}
	})
	watch := receive(t, base.watch)
	var conns []net.Conn
	defer func() {
		for _, c := range conns {
			c.Close()
		}
	}()
	for i := 0; i < 30; i++ {
		l := receive(t, app.launches)
		var nonce, path, member string
		for _, kv := range l.Env {
			if v, ok := strings.CutPrefix(kv, "TEAMUP_MANAGED_NONCE="); ok {
				nonce = v
			}
			if v, ok := strings.CutPrefix(kv, "TEAMUP_MANAGED_LINK="); ok {
				path = v
			}
			if v, ok := strings.CutPrefix(kv, "TEAMUP_MANAGED_MEMBER="); ok {
				member = v
			}
		}
		c, e := net.Dial("unix", path)
		if e != nil {
			t.Fatal(e)
		}
		conns = append(conns, c)
		c.SetDeadline(time.Now().Add(3 * time.Second))
		enc := json.NewEncoder(c)
		enc.Encode(map[string]any{"type": "hello", "protocol": 1, "member_id": member, "launch_nonce": nonce})
		line, e := bufio.NewReader(c).ReadString('\n')
		if e != nil || !strings.Contains(line, "welcome") {
			t.Fatalf("managed fixture hello: %s %v", line, e)
		}
		enc.Encode(map[string]any{"type": "joined"})
		c.SetDeadline(time.Time{})
	}
	count := func(m *sync.Map) int { n := 0; m.Range(func(_, _ any) bool { n++; return true }); return n }
	deadline := time.Now().Add(5 * time.Second)
	for count(&room.running) < 30 {
		if time.Now().After(deadline) {
			t.Fatalf("fixture running reports=%d/30", count(&room.running))
		}
		time.Sleep(10 * time.Millisecond)
	}
	watch(teamup.Event{Sequence: 100, EventType: "host.candidates_requested", TargetServiceID: "host"})
	started := receive(t, app.entered)
	for i := int64(101); i < 104; i++ {
		watch(teamup.Event{Sequence: i, EventType: "host.candidates_requested", TargetServiceID: "host"})
	}
	// Commands admitted during the blocked read must still fetch and report.
	base.mu.Lock()
	for i := 0; i < 30; i++ {
		base.commands = append(base.commands, teamup.HostCommand{ID: fmt.Sprintf("stop-%d", i), MemberID: fmt.Sprintf("member-%d", i), Kind: "stop", Args: json.RawMessage(`{}`)})
	}
	base.mu.Unlock()
	watch(teamup.Event{Sequence: 104, EventType: "worker.command", TargetServiceID: "host"})
	deadline = time.Now().Add(2 * time.Second)
	for count(&room.stopped) < 30 {
		if time.Now().After(deadline) {
			t.Fatalf("blocked read delayed worker reports: stopped=%d/30", count(&room.stopped))
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Drain setup heartbeats, then observe fresh pulses throughout the block.
drain:
	for {
		select {
		case <-room.pulses:
		default:
			break drain
		}
	}
	for time.Since(started) < 15*time.Second {
		select {
		case at := <-room.pulses:
			if time.Since(at) > 2*time.Second {
				t.Fatal("heartbeat >2s late")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("blocked read stalled heartbeat")
		}
	}
	if time.Since(started) < 15*time.Second {
		t.Fatal("fixture did not hold Candidates for 15s")
	}
	select {
	case <-app.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("request during read did not produce one follow-up")
	}
	time.Sleep(15*time.Second + time.Duration(b.HeartbeatIntervalMS)*time.Millisecond*2)
	if got := app.calls.Load(); got != 2 {
		t.Fatalf("A-5 read count=%d want initial plus one coalesced follow-up", got)
	}
}
