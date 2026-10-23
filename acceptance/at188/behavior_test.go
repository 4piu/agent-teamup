//go:build acceptance && linux

package at188

import (
	"context"
	wirebinary "encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A repaired server can start before the same connector's already-armed use
// backoff expires. Establish actual read readiness, not an elapsed sleep or a
// replacement host. Existing bounds: max use delay 5s, passive wait 2s, ordinary
// bootstrap/read deadline 20s. The enclosing original case watchdog still wins.
func (h *host) awaitRestartReadiness() {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 27*time.Second)
	defer cancel()
	const pending = "Teamup reattachment is waiting for its bounded retry delay"
	const unauthenticated = "Teamup API returned HTTP 401 (unauthenticated): session is not authenticated; reattach failed: "
	for attempt := 1; ; attempt++ {
		callCtx, callCancel := context.WithTimeout(ctx, 20*time.Second)
		result, err := h.session.CallTool(callCtx, &mcp.CallToolParams{Name: "inbox", Arguments: map[string]any{"session_id": h.id, "limit": 1}})
		callCancel()
		if err != nil || result == nil {
			h.t.Fatalf("FIXTURE: same-process restart readiness failed: %v, %+v", err, result)
		}
		if !result.IsError {
			h.t.Logf("same-process restart readiness established by successful inbox: session=%s attempt=%d", h.id, attempt)
			return
		}
		var parts []string
		for _, part := range result.Content {
			if part, ok := part.(*mcp.TextContent); ok {
				parts = append(parts, part.Text)
			}
		}
		text := strings.TrimSpace(strings.Join(parts, "\n"))
		h.t.Logf("same-process restart readiness visible pending: session=%s attempt=%d text=%q", h.id, attempt, text)
		if text != pending && text != unauthenticated+pending {
			h.t.Fatalf("FIXTURE: unexpected restart readiness refusal (not retried): %s", text)
		}
		// Only the evidenced pending refusal authorizes another read. Never
		// repeat a mutation, swallow an arbitrary error, or count pending as ready.
		timer := time.NewTimer(250 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			h.t.Fatalf("same-process restart readiness did not complete within existing retry/probe/read bounds: %v", ctx.Err())
		case <-timer.C:
		}
	}
}

func TestDormantMalformedSettingUsesVisibleCompiledDefaultAndRecovers(t *testing.T) {
	r := newRoom(t)
	r.must("server", "on-demand", "off")
	h := r.join("18800013-0000-4000-8000-000000000013", true)
	original, e := os.ReadFile(r.configPath())
	if e != nil {
		t.Fatal(e)
	}
	r.must("server", "down")
	r.set(map[string]any{"dormant_probe_interval_ms": "not-an-integer"})
	t.Cleanup(func() { writeFixture(t, r.configPath(), original, 0600) })
	fd, e := syscall.InotifyInit1(syscall.IN_NONBLOCK | syscall.IN_CLOEXEC)
	if e != nil {
		t.Fatalf("FIXTURE: cannot observe owned config reads: %v", e)
	}
	defer syscall.Close(fd)
	if _, e = syscall.InotifyAddWatch(fd, r.configPath(), syscall.IN_OPEN); e != nil {
		t.Fatalf("FIXTURE: cannot watch owned config: %v", e)
	}
	// Observe actual file-open cycles without adding room traffic or replacing
	// runtime discovery. Tight groups are one probe cycle, not multiple waits.
	var cycles []time.Time
	last := time.Time{}
	deadline := time.Now().Add(9 * time.Second)
	buffer := make([]byte, 4096)
	for time.Now().Before(deadline) && len(cycles) < 4 {
		n, e := syscall.Read(fd, buffer)
		if e != nil && e != syscall.EAGAIN && e != syscall.EINTR {
			t.Fatal(e)
		}
		for offset := 0; offset+16 <= n; {
			mask := wirebinary.LittleEndian.Uint32(buffer[offset+4 : offset+8])
			length := int(wirebinary.LittleEndian.Uint32(buffer[offset+12 : offset+16]))
			offset += 16 + length
			if mask&syscall.IN_OPEN != 0 {
				now := time.Now()
				if last.IsZero() || now.Sub(last) > 600*time.Millisecond {
					cycles = append(cycles, now)
				}
				last = now
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	if len(cycles) < 3 {
		t.Fatalf("dormant connector did not produce compiled-default probe cycles (possible remembered 250ms interval or stopped recovery): %v", cycles)
	}
	// Ignore the first transition from the previous valid 250ms wait. The
	// remaining cadence must be near the existing compiled two-second default.
	for i := 2; i < len(cycles); i++ {
		gap := cycles[i].Sub(cycles[i-1])
		if gap < 1250*time.Millisecond || gap > 4500*time.Millisecond {
			t.Fatalf("invalid dormant setting did not use compiled default cadence: %s", gap)
		}
	}
	status, _ := rawClaude(h, "status", map[string]any{})
	stderr, e := os.ReadFile(filepath.Join(r.root, "connector.stderr"))
	if e != nil {
		t.Fatal(e)
	}
	warning := "The saved settings file can't be read; waiting for the server at the default interval."
	if !strings.Contains(status, warning) && !strings.Contains(string(stderr), warning) {
		t.Fatalf("missing exact native-host-visible dormant warning; status=%s stderr=%s", status, stderr)
	}
	writeFixture(t, r.configPath(), original, 0600)
	r.must("server", "up", "-d")
	h.awaitRestartReadiness()
	text, failed := rawClaude(h, "inbox", map[string]any{})
	if failed {
		t.Fatalf("same dormant connector did not recover after repair/start: %s", text)
	}
}

func TestSameFieldAndKilledCLIWriterLeaveAWholeSavedVersion(t *testing.T) {
	r := newRoom(t)
	initial := r.inspect()
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, duration := range []string{"21s", "31s"} {
		duration := duration
		wg.Add(1)
		go func() {
			defer wg.Done()
			out, e := r.run("server", "idle-timeout", duration)
			if e == nil && !strings.Contains(out, "Saved. Takes effect when the server restarts.") {
				e = fmt.Errorf("setter did not report its true boundary: %s", out)
			}
			errs <- e
		}()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		if e != nil {
			t.Fatal(e)
		}
	}
	chosen := r.config()["idle_timeout_ms"]
	if chosen != float64(21000) && chosen != float64(31000) {
		t.Fatalf("same-field writers left neither whole version: %v", chosen)
	}
	// Completion order is not write order. A later serialized writer provides
	// an unambiguous last-write oracle without guessing which racing one won.
	r.must("server", "idle-timeout", "41s")
	beforeKill := r.config()
	if v := r.config()["idle_timeout_ms"]; v != float64(41000) {
		t.Fatalf("last successful writer did not win: %v", v)
	}
	command := r.command("server", "idle-timeout", "51s")
	if e := command.Start(); e != nil {
		t.Fatal(e)
	}
	_ = command.Process.Kill()
	_ = command.Wait() // exact owned PID, including an already-completed writer
	afterKill := r.config()
	newVersion := make(map[string]any, len(beforeKill))
	for k, v := range beforeKill {
		newVersion[k] = v
	}
	newVersion["idle_timeout_ms"] = float64(51000)
	if !reflect.DeepEqual(afterKill, beforeKill) && !reflect.DeepEqual(afterKill, newVersion) {
		t.Fatalf("killed setter did not leave the complete old or complete new file: %v", afterKill)
	}
	chosen = afterKill["idle_timeout_ms"]
	if chosen != float64(41000) && chosen != float64(51000) {
		t.Fatalf("interrupted writer left a partial/reset setting: %v", chosen)
	}
	s := r.inspect()
	for _, key := range roomFields {
		if value, ok := afterKill[key].(float64); !ok || s.Saved.RoomValues[key] != int64(value) {
			t.Fatalf("settings did not show the whole final file for %s", key)
		}
	}
	if s.Saved.RoomValues["idle_timeout_ms"] != int64(chosen.(float64)) || s.Effective.Revision != initial.Effective.Revision {
		t.Fatal("inspection hid final saved version or applied the interrupted write early")
	}
	r.restart()
	if got := r.inspect().Effective.Values["idle_timeout_ms"]; got != int64(chosen.(float64)) {
		t.Fatalf("restart did not apply one complete saved version: %d", got)
	}
}

func TestManualPartialFileFailsStartWithoutResetAndRepairs(t *testing.T) {
	r := newRoom(t)
	original, e := os.ReadFile(r.configPath())
	if e != nil {
		t.Fatal(e)
	}
	r.must("server", "down")
	partial := []byte(`{"format_version":1,"max_tool_result_bytes":`)
	writeFixture(t, r.configPath(), partial, 0600)
	t.Cleanup(func() { writeFixture(t, r.configPath(), original, 0600) })
	out, e := r.run("server", "up", "-d")
	if e == nil || strings.TrimSpace(out) == "" {
		t.Fatalf("partial manual edit did not visibly refuse start: %v %s", e, out)
	}
	unchanged, e := os.ReadFile(r.configPath())
	if e != nil {
		t.Fatal(e)
	}
	if string(unchanged) != string(partial) {
		t.Fatal("refused start reset, replaced or repaired the owner's partial file")
	}
	out, e = r.run("settings", "--json")
	if e == nil {
		t.Fatalf("offline partial settings file falsely succeeded: %s", out)
	}
	var failed inspection
	decode(t, out, &failed)
	if failed.Server != "not_running" || failed.Effective != nil || failed.Saved.State != "invalid" || failed.Saved.RoomValues != nil {
		t.Fatalf("offline partial file returned default/partial/effective values: %+v", failed)
	}
	writeFixture(t, r.configPath(), original, 0600)
	r.must("server", "up", "-d")
	if r.inspect().Saved.State != "valid" {
		t.Fatal("manual repair did not restore a usable start")
	}
}

func TestExcerptBehaviorStaysEffectiveUntilRestart(t *testing.T) {
	for _, route := range []string{"claude", "codex", "opencode", "copilot"} {
		t.Run(route, func(t *testing.T) {
			r := newRoom(t)
			r.set(map[string]any{"excerpt_bytes": 256})
			r.restart()
			call := r.connector(route)
			member := r.onlyMember()
			body := "AT188_EXCERPT_BEGIN_" + strings.Repeat("a", 90) + "_MIDDLE_VISIBLE_AT_256_" + strings.Repeat("b", 500) + "_WHOLE_END"
			id := r.send(member, body, "low")
			args := map[string]any{"limit": 100, "channel_id": r.channel()}
			containsAll(t, call("history", args), "_MIDDLE_VISIBLE_AT_256_")
			r.set(map[string]any{"excerpt_bytes": 64})
			containsAll(t, call("history", args), "_MIDDLE_VISIBLE_AT_256_")
			r.restart()
			if route == "claude" {
				r.claudeHost.awaitRestartReadiness()
			}
			page := call("history", args)
			containsAll(t, page, "AT188_EXCERPT_BEGIN_")
			if strings.Contains(page, "_MIDDLE_VISIBLE_AT_256_") {
				t.Fatalf("post-restart history retained old excerpt size: %s", page)
			}
			containsAll(t, call("message", map[string]any{"id": id}), "_MIDDLE_VISIBLE_AT_256_", "_WHOLE_END")
		})
	}
}
