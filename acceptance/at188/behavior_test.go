//go:build acceptance && linux

package at188

import (
	"context"
	"os"
	"reflect"
	"strings"
	"sync"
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

// Retired by P2: TestDormantMalformedSettingUsesVisibleCompiledDefaultAndRecovers
// watched the dormant connector re-open .teamup/config.json on every probe
// cycle and fall back to a compiled interval. P2 D2 forbids any component
// reading the files itself (connectors use their bootstrap snapshot plus
// config.changed) and P3 removes the dormant probe with its setting, so
// neither the per-cycle read nor the warning can exist. Its intent that a bad
// saved file never silently becomes defaults is carried by
// TestInvalidMissingAndUnreadableSavedFiles and TestManualPartialFileFailsStart.

func TestSameFieldAndKilledCLIWriterLeaveAWholeSavedVersion(t *testing.T) {
	r := newRoom(t)
	initial := r.inspect()
	var wg sync.WaitGroup
	type outcome struct {
		value string
		out   string
		err   error
	}
	outcomes := make(chan outcome, 2)
	for _, value := range []string{"21000", "31000"} {
		value := value
		wg.Add(1)
		go func() {
			defer wg.Done()
			out, e := r.run("config", "set", "idle_timeout_ms", value)
			outcomes <- outcome{value, out, e}
		}()
	}
	wg.Wait()
	close(outcomes)
	saved := 0
	for o := range outcomes {
		switch {
		case o.err == nil:
			saved++
			if !strings.Contains(o.out, "Saved configuration") || !strings.Contains(o.out, "(applies at next start)") {
				t.Fatalf("setter did not report its true boundary: %s", o.out)
			}
		case strings.Contains(o.out, "The configuration changed. Reload it and try again."):
			// P2 D6: two writers on one revision, the second is stale.
		default:
			t.Fatalf("setter %s neither saved nor refused as stale: %v %s", o.value, o.err, o.out)
		}
	}
	if saved == 0 {
		t.Fatal("neither same-field writer was accepted")
	}
	chosen := r.config()["idle_timeout_ms"]
	if chosen != float64(21000) && chosen != float64(31000) {
		t.Fatalf("same-field writers left neither whole version: %v", chosen)
	}
	// Completion order is not write order. A later serialized writer provides
	// an unambiguous last-write oracle without guessing which racing one won.
	r.must("config", "set", "idle_timeout_ms", "41000")
	beforeKill := r.config()
	if v := r.config()["idle_timeout_ms"]; v != float64(41000) {
		t.Fatalf("last successful writer did not win: %v", v)
	}
	command := r.command("config", "set", "idle_timeout_ms", "51000")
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
		// settings.json is sparse: a key the file lacks shows its default.
		want, ok := afterKill[key]
		if !ok {
			want = s.entry(key).Default
		}
		if s.entry(key).Saved != want {
			t.Fatalf("configuration did not show the whole final file for %s: %v != %v", key, s.entry(key).Saved, want)
		}
	}
	if s.entry("idle_timeout_ms").Saved != chosen || !reflect.DeepEqual(s.values(), initial.values()) {
		t.Fatal("inspection hid final saved version or applied the interrupted write early")
	}
	r.restart()
	if got := r.inspect().values()["idle_timeout_ms"]; got != int64(chosen.(float64)) {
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
	partial := []byte(`{"format_version":2,"max_tool_result_bytes":`)
	writeFixture(t, r.configPath(), partial, 0600)
	t.Cleanup(func() { writeFixture(t, r.configPath(), original, 0600) })
	out, e := r.run("server", "up", "-d")
	if e == nil || !strings.Contains(out, "settings.json: ") {
		t.Fatalf("partial manual edit did not visibly refuse start with a <file>: line: %v %s", e, out)
	}
	unchanged, e := os.ReadFile(r.configPath())
	if e != nil {
		t.Fatal(e)
	}
	if string(unchanged) != string(partial) {
		t.Fatal("refused start reset, replaced or repaired the owner's partial file")
	}
	out, e = r.run("config", "show", "--json")
	if e == nil {
		t.Fatalf("offline partial settings file falsely succeeded: %s", out)
	}
	if strings.Contains(out, "entries") || strings.Contains(out, "max_tool_result_bytes\":") {
		t.Fatalf("offline partial file returned default/partial/running values: %s", out)
	}
	writeFixture(t, r.configPath(), original, 0600)
	r.must("server", "up", "-d")
	if s := r.inspect(); !s.Running {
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
