//go:build acceptance && p4a2seam

package followup

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// A-6 (BIGDELETE M-1, M-2; scale): a connector whose member has mail_paused set
// and 10 000 messages waiting reads nothing from the room while 100 more
// arrive (no messages:summary and no message read, counted at the room), and
// after resume makes exactly one summary read, then lands today's way.
func TestBDA6PausedMailReadsNothing(t *testing.T) {
	f := newFixture(t)
	f.up()
	proxy := f.newFaultProxy(t)
	c := newConnectorRoom(t, f)
	c.setLanding(t, "normal_delay_ms", "1000", "fetch_interval_ms", "1000")
	op := f.operator()
	command := func(kind string) {
		t.Helper()
		res := f.do(http.MethodPost, "/v1/workers/"+c.member+"/commands", op, map[string]any{"kind": kind, "args": map[string]any{}, "idempotency_key": fmt.Sprintf("bd-a6-%s-%d", kind, time.Now().UnixNano())})
		if res.Status != http.StatusCreated {
			t.Fatalf("fixture precondition: %s on the connector's member answered %d %s", kind, res.Status, res.Body)
		}
	}
	paused := func() bool {
		return strings.Contains(string(f.do(http.MethodGet, "/v1/members/"+c.member, op, nil).Body), `"mail_paused":true`)
	}
	command("pause")
	f.waitFor(10*time.Second, paused, "the member to read mail_paused")
	time.Sleep(3 * time.Second) // the connector sees the pause

	send := func(from, n int) {
		var wg sync.WaitGroup
		sem := make(chan struct{}, 16)
		failures := make(chan string, n)
		for i := from; i < from+n; i++ {
			wg.Add(1)
			sem <- struct{}{}
			go func(i int) {
				defer wg.Done()
				defer func() { <-sem }()
				_, status, _, raw, err := f.postAttempt(c.person, c.chanID, c.member, fmt.Sprintf("bd-a6-%05d", i), nil, "")
				if err != nil || status != http.StatusCreated {
					failures <- fmt.Sprintf("%d: %d %s %v", i, status, raw, err)
				}
			}(i)
		}
		wg.Wait()
		close(failures)
		for fail := range failures {
			t.Fatalf("fixture precondition: a send failed: %s", fail)
		}
	}
	send(0, 10000)
	time.Sleep(5 * time.Second) // the last events and any read they cause are over

	summary := "GET /v1/members/" + c.member + "/messages:summary"
	messages := "GET /v1/members/" + c.member + "/messages"
	baseSummary, baseMessages := proxy.count(summary), proxy.count(messages)
	send(10000, 100)
	time.Sleep(8 * time.Second) // eight fetch intervals
	if d := proxy.count(summary) - baseSummary; d != 0 {
		t.Errorf("while mail was paused the connector made %d summary reads for 100 new messages, want 0", d)
	}
	if d := proxy.count(messages) - baseMessages; d != 0 {
		t.Errorf("while mail was paused the connector made %d message reads, want 0", d)
	}
	if n := c.app.count(); n != 0 {
		t.Errorf("while mail was paused %d landings reached the app, want 0", n)
	}

	// From here the connector's own periodic fetch is out of the way (the
	// longest interval), so the reads counted are those the resume causes.
	c.setLanding(t, "normal_delay_ms", "1000", "fetch_interval_ms", "600000")
	time.Sleep(3 * time.Second)
	baseSummary = proxy.count(summary)
	command("resume")
	// The summary reads the resume causes, counted up to the moment the
	// landing reaches the app; the read that confirms the landing afterwards
	// is today's landing, not the resume's.
	var atLanding int
	deadline := time.Now().Add(30 * time.Second)
	for c.app.count() < 1 {
		if time.Now().After(deadline) {
			t.Fatal("no landing within 30 s of the resume")
		}
		time.Sleep(2 * time.Millisecond)
	}
	atLanding = proxy.count(summary) - baseSummary
	time.Sleep(5 * time.Second)
	if atLanding != 1 {
		t.Errorf("between the resume and the landing the connector made %d summary reads, want exactly 1", atLanding)
	}
	if total := proxy.count(summary) - baseSummary; total > 2 {
		t.Errorf("after resume the connector made %d summary reads in all, want the one and at most the landing's own confirmation", total)
	}
	if n := c.app.count(); n != 1 {
		t.Errorf("after resume %d landings, want exactly 1", n)
	}
	if got := c.app.text(0); !strings.Contains(got, "10090 earlier messages") {
		t.Errorf("the landing after resume should count 10090 earlier messages:\n%.500s", got)
	}
}
