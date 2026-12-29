//go:build acceptance && workerhost

package followup

// The room records a worker or host report in the
// change log only when something the page shows changed. The fake host sends
// the reports; the oracle counts durable events in the room's database.

import (
	"database/sql"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func (r *managedRoom) eventCount(eventType string) int64 {
	r.f.t.Helper()
	path := filepath.Join(r.f.teamup(), "data", "room.sqlite3")
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&_pragma=busy_timeout(5000)"}).String())
	if err != nil {
		r.f.t.Fatal(err)
	}
	defer db.Close()
	var n int64
	if err := db.QueryRow(`SELECT count(*) FROM durable_events WHERE event_type=?`, eventType).Scan(&n); err != nil {
		r.f.t.Fatal(err)
	}
	return n
}

func (r *managedRoom) workerReport(member string, state string, model string, context any, observedAt string, effort string) hostReply {
	r.f.t.Helper()
	sub := any(nil)
	if state == "running" {
		sub = "idle"
	}
	return r.host.call(http.MethodPut, "/v1/hosts/self/workers/"+member, map[string]any{
		"adapter": "claude-stream-json", "state": state, "sub_state": sub, "reason": nil, "model": model, "effort": effort,
		"context": context, "limits": []any{map[string]any{"bucket_id": "acct", "bucket_label": nil, "slot": "primary", "kind": "five_hour", "window_minutes": 300, "used_percent": 37, "resets_at": nil, "observed_at": observedAt, "source": "fixture.report", "historical": false}},
		"resumes_at": nil, "background_tasks": 0,
		"app_process": nil, "reason_detail": nil, "recovering_since": nil, "autocompact": "auto",
	})
}

// 30 workers report on a fast cycle; the log gets 30 first reports plus
// the 20 reports that changed the state, model or effort, not one per report.
// The 10-minute length is the spec's soak; the count does not depend on the
// Time, so the rounds are set by SR_STREAM_ROUNDS (default 20 per worker).
func TestScaleroomWorkerReports(t *testing.T) {
	rounds := 20
	if v, err := strconv.Atoi(os.Getenv("SR_STREAM_ROUNDS")); err == nil && v > 0 {
		rounds = v
	}
	r := newManagedHostFixture(t)
	before := r.eventCount("worker.state")
	members := make([]string, 30)
	for i := range members {
		members[i] = r.create(fmt.Sprintf("sr-a1-%02d", i)).MemberID
	}
	afterCreate := r.eventCount("worker.state")
	t.Logf("worker.state before the reports: %d (created 30 workers; %d from creation)", before, afterCreate-before)
	base := r.eventCount("worker.state")
	asOf := func(i int) string { return time.Date(2026, 11, 4, 0, 0, i%60, 0, time.UTC).Format(time.RFC3339) }
	// first report of each worker
	for i, m := range members {
		if rep := r.workerReport(m, "running", managedModel, map[string]any{"used_tokens": 1000, "window_tokens": 200000}, asOf(0), "medium"); rep.Status != http.StatusNoContent {
			t.Fatalf("first report of %s: %d %s", m, rep.Status, rep.Body)
		}
		_ = i
	}
	first := r.eventCount("worker.state") - base
	// repeated reports: only the context grows and only the limit's observed_at moves
	for round := 1; round <= rounds; round++ {
		for _, m := range members {
			rep := r.workerReport(m, "running", managedModel, map[string]any{"used_tokens": 1000 + round*37, "window_tokens": 200000}, asOf(round), "medium")
			if rep.Status != http.StatusNoContent {
				t.Fatalf("report %d of %s: %d %s", round, m, rep.Status, rep.Body)
			}
		}
	}
	quiet := r.eventCount("worker.state") - base - first
	// 20 reports that change what the page shows
	for i := 0; i < 20; i++ {
		var rep hostReply
		switch i % 4 {
		case 0:
			rep = r.workerReport(members[i], "recovering", managedModel, nil, asOf(99), "medium")
		case 1:
			rep = r.workerReport(members[i], "running", "claude-haiku-5-5", nil, asOf(99), "medium")
		case 2:
			rep = r.workerReport(members[i], "running", managedModel, nil, asOf(99), "high")
		default:
			rep = r.workerReport(members[i], "stopped", managedModel, nil, asOf(99), "medium")
		}
		if rep.Status != http.StatusNoContent {
			t.Fatalf("changing report %d: %d %s", i, rep.Status, rep.Body)
		}
	}
	changed := r.eventCount("worker.state") - base - first - quiet
	t.Logf("worker.state events: first reports %d, repeats with only context and as_of %d (%d reports), changing reports %d", first, quiet, rounds*30, changed)
	if first != 30 {
		t.Errorf("30 first reports should append 30 worker.state events, got %d", first)
	}
	if quiet != 0 {
		t.Errorf("%d reports changed only the context or a limit's observed_at; they should append 0 worker.state events, got %d", rounds*30, quiet)
	}
	if changed != 20 {
		t.Errorf("20 reports changed the state, model or effort; want 20 worker.state events, got %d", changed)
	}
}

// the same capability report in another candidate order appends nothing;
// A new candidate appends one host.updated.
func TestScaleroomHostReports(t *testing.T) {
	r := newManagedHostFixture(t) // sends the first report
	const (
		c1 = "11111111-1111-4111-8111-111111111111"
		c2 = "22222222-2222-4222-8222-222222222222"
		c3 = "33333333-3333-4333-8333-333333333333"
	)
	send := func(cands ...string) {
		if rep := r.host.report(cands...); rep.Status != http.StatusNoContent {
			t.Fatalf("capability report: %d %s", rep.Status, rep.Body)
		}
	}
	send(c1, c2)
	base := r.eventCount("host.updated")
	send(c2, c1)
	if got := r.eventCount("host.updated") - base; got != 0 {
		t.Errorf("a report whose candidates only changed order appended %d host.updated events, want 0", got)
	}
	send(c2, c1, c3)
	if got := r.eventCount("host.updated") - base; got != 1 {
		t.Errorf("a report with a new candidate appended %d host.updated events in total, want 1", got)
	}
}
