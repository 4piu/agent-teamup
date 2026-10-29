package codex

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/roomtest"
)

type fakeEpisodeClock struct {
	mu sync.Mutex
	at time.Time
}

func (clock *fakeEpisodeClock) now() time.Time {
	clock.mu.Lock()
	defer clock.mu.Unlock()
	return clock.at
}
func (clock *fakeEpisodeClock) advance(d time.Duration) {
	clock.mu.Lock()
	defer clock.mu.Unlock()
	clock.at = clock.at.Add(d)
}

// episodeDriver is a fake managed driver: the native thread's status is whatever the test sets, and a start is answered
// by startResult (a started turn by default).
type episodeDriver struct {
	fakeManagedDriver
	mu          sync.Mutex
	clock       *fakeEpisodeClock
	status      string
	failedID    string
	kind        string
	leak        string
	starts      []codexWakeCall
	reads       int
	startResult func() (ManagedDriverResponse, error)
}

func (driver *episodeDriver) Execute(_ context.Context, method, id, text string) (ManagedDriverResponse, error) {
	driver.mu.Lock()
	defer driver.mu.Unlock()
	if method == "codex/status" {
		driver.reads++
		response := ManagedDriverResponse{Version: managedDriverProtocolVersion, NativeThreadID: testThreadID, Outcome: "succeeded", Status: driver.status}
		stamp := driver.clock.now().UTC().Format(time.RFC3339Nano)
		switch driver.status {
		case "idle":
			response.ObservedAt = stamp
		case "busy":
			response.ObservedAt, response.ActiveTurnID = stamp, testTurnID
		case "failed":
			response.ObservedAt, response.FailedTurnID, response.Code, response.Summary = stamp, driver.failedID, driver.kind, driver.leak
		}
		return response, nil
	}
	driver.starts = append(driver.starts, codexWakeCall{method, id, text})
	if driver.startResult != nil {
		return driver.startResult()
	}
	return ManagedDriverResponse{Outcome: "succeeded", ReceiptState: "turn_started", NativeThreadID: testThreadID, ActiveTurnID: testTurnID}, nil
}

func (driver *episodeDriver) set(status, failedID, kind string) {
	driver.mu.Lock()
	driver.status, driver.failedID, driver.kind = status, failedID, kind
	driver.mu.Unlock()
}

func (driver *episodeDriver) startCount() int {
	driver.mu.Lock()
	defer driver.mu.Unlock()
	return len(driver.starts)
}

type episodeHarness struct {
	t      *testing.T
	room   *localRoom
	driver *episodeDriver
	clock  *fakeEpisodeClock
	wire   *roomtest.Wire
	minute time.Duration
	bounds [2]time.Duration
}

// P4 R-46 reads the current own-member copy, without a delivery-fence request.
func setCodexMailPaused(t *testing.T, room *localRoom, wire *roomtest.Wire, paused bool) {
	t.Helper()
	snapshot, err := room.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	snapshot["members"] = []map[string]any{{"id": codexFixtureMember, "mail_paused": paused, "membership": "active", "kind": "agent"}}
	data, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	wire.Set("room", "GET", "/v1/snapshot", roomtest.Reply{Status: 200, Body: string(data)})
	if err := room.RefreshContext(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func (harness *episodeHarness) fenceReads() int {
	return harness.wire.Count("room", "GET", "/v1/members/"+codexFixtureMember+"/delivery-fence")
}

const episodeNoMail = `{"unread_total":0,"unread_priority":0,"unread_notices":0,"senders":[],"priority_ids":[],"more":false}`

func newEpisodeHarness(t *testing.T) *episodeHarness {
	t.Helper()
	clock := &fakeEpisodeClock{at: time.Date(2026, 10, 20, 8, 0, 0, 0, time.UTC)}
	driver := &episodeDriver{clock: clock, status: "idle"}
	wire := newCodexWire()
	setCodexUnread(wire, codexOneUnread)
	room := testSharedCodexRoom(t, wire, driver)
	harness := &episodeHarness{t: t, room: room, driver: driver, clock: clock, wire: wire, minute: time.Minute, bounds: [2]time.Duration{time.Minute, 15 * time.Minute}}
	room.clock = clock.now
	sessionBounds := harness.bounds
	room.retryBounds = func() (time.Duration, time.Duration, error) { return sessionBounds[0], sessionBounds[1], nil }
	return harness
}

// tick advances the clock, reads the thread's status and runs the due attempt, as one pass of the wake loop does.
func (harness *episodeHarness) tick(after time.Duration, wake bool) bool {
	harness.t.Helper()
	harness.clock.advance(after)
	harness.room.lastStatusRefresh = time.Time{}
	harness.room.refreshNativeActivity(context.Background())
	return harness.room.attemptWakeStart(context.Background(), wake)
}

type publishedActivity struct {
	Status string `json:"status"`
	Reason *struct {
		Code    string     `json:"code"`
		Summary string     `json:"summary"`
		RetryAt *time.Time `json:"retry_at"`
	} `json:"reason"`
	ObservedAt *time.Time `json:"observed_at"`
}

func (harness *episodeHarness) published() publishedActivity {
	harness.t.Helper()
	var latest publishedActivity
	for _, request := range harness.wire.Requests() {
		if request.Path == "/v1/session/agent-status" {
			latest = publishedActivity{}
			if err := json.Unmarshal([]byte(request.Body), &latest); err != nil {
				harness.t.Fatal(err)
			}
		}
	}
	return latest
}

func (harness *episodeHarness) since(start time.Time) time.Duration {
	return harness.clock.now().Sub(start)
}

// C-3 and C-14: every listed kind maps to its class and its fixed text, and an unlisted or empty kind is permanent.
func TestFailureKindsAreClassifiedAndPublishedAsFixedText(t *testing.T) {
	const temporary, permanent = failureCodeTemporary, failureCodePermanent
	for _, test := range []struct{ kind, code, summary string }{
		{"serverOverloaded", temporary, "The model is at capacity."}, {"flexUnavailable", temporary, "The model is at capacity."},
		{"rateLimitExceeded", temporary, "The provider's rate limit was reached."}, {"internalServerError", temporary, "The provider had a server error."},
		{"httpConnectionFailed", temporary, "The connection to the provider failed."}, {"responseStreamConnectionFailed", temporary, "The connection to the provider failed."},
		{"responseStreamDisconnected", temporary, "The connection to the provider failed."}, {"responseTooManyFailedAttempts", temporary, "The connection to the provider failed."},
		{"unauthorized", permanent, "The provider needs sign-in. Someone needs to act."},
		{"usageLimitExceeded", permanent, "The usage limit was reached. Someone needs to act."}, {"sessionBudgetExceeded", permanent, "The usage limit was reached. Someone needs to act."},
		{"contextWindowExceeded", permanent, "The conversation is too long for the model. Someone needs to act."},
		{"cyberPolicy", permanent, "The provider refused the request. Someone needs to act."}, {"misalignmentPolicyViolation", permanent, "The provider refused the request. Someone needs to act."},
		{"tooManyDenials", permanent, "Too many actions were denied. Someone needs to act."},
		{"badRequest", permanent, "The last turn failed. Someone needs to act."}, {"threadRollbackFailed", permanent, "The last turn failed. Someone needs to act."},
		{"sandboxError", permanent, "The last turn failed. Someone needs to act."}, {"activeTurnNotSteerable", permanent, "The last turn failed. Someone needs to act."},
		{"other", permanent, "The last turn failed. Someone needs to act."},
		{"somethingNew", permanent, "The last turn failed. Someone needs to act."}, {"", permanent, "The last turn failed. Someone needs to act."},
	} {
		t.Run("kind "+test.kind, func(t *testing.T) {
			harness := newEpisodeHarness(t)
			harness.driver.set("failed", "turn-1", test.kind)
			harness.tick(time.Second, false)
			activity := harness.published()
			if activity.Status != "unavailable" || activity.Reason == nil || activity.Reason.Code != test.code || activity.Reason.Summary != test.summary {
				t.Fatalf("published %+v", activity)
			}
			if (test.code == temporary) != (activity.Reason.RetryAt != nil) {
				t.Fatalf("retry_at present = %v for %s", activity.Reason.RetryAt != nil, test.code)
			}
		})
	}
}

// C-14: a provider message with a path and a token-like string, or a kind that is such text, never reaches the activity.
func TestNoRawProviderTextReachesTheActivity(t *testing.T) {
	harness := newEpisodeHarness(t)
	harness.driver.leak = "failed at /home/foo/secret with token sk-ABCDEF0123456789"
	harness.driver.set("failed", "turn-1", "/home/foo/secret sk-ABCDEF0123456789")
	harness.tick(time.Second, false)
	for _, request := range harness.wire.Requests() {
		if request.Path == "/v1/session/agent-status" && (strings.Contains(request.Body, "/home/foo") || strings.Contains(request.Body, "sk-ABC")) {
			t.Fatalf("raw provider text was published: %s", request.Body)
		}
	}
	if activity := harness.published(); activity.Reason == nil || activity.Reason.Summary != "The last turn failed. Someone needs to act." {
		t.Fatalf("%+v", activity)
	}
}

// C-4: waiting publishes unavailable with the retry time exactly when temporary; attempting publishes busy; recovery
// resumes the normal activity.
func TestEpisodePublishesUnavailableThenBusyThenTheNormalActivity(t *testing.T) {
	harness := newEpisodeHarness(t)
	first := harness.clock.now()
	harness.driver.set("failed", "turn-1", "serverOverloaded")
	harness.tick(time.Second, false)
	seen := harness.clock.now()
	waiting := harness.published()
	if waiting.Status != "unavailable" || waiting.ObservedAt == nil || !waiting.ObservedAt.Equal(seen) || waiting.Reason.RetryAt == nil || !waiting.Reason.RetryAt.Equal(seen.Add(time.Minute)) {
		t.Fatalf("waiting = %+v (first read %v, first %v)", waiting, seen, first)
	}
	if !harness.tick(time.Minute, false) {
		t.Fatal("the due attempt did not start")
	}
	if attempting := harness.published(); attempting.Status != "busy" {
		t.Fatalf("attempting = %+v", attempting)
	}
	harness.driver.set("idle", "", "")
	harness.tick(5*time.Second, false)
	if recovered := harness.published(); recovered.Status != "idle" || recovered.Reason != nil || harness.room.episode.state != episodeNone {
		t.Fatalf("recovered = %+v, state %v", recovered, harness.room.episode.state)
	}
	harness.driver.set("failed", "turn-9", "unauthorized")
	harness.tick(time.Second, false)
	if permanent := harness.published(); permanent.Reason == nil || permanent.Reason.RetryAt != nil || permanent.Reason.Code != failureCodePermanent {
		t.Fatalf("permanent = %+v", permanent)
	}
}

// C-5: attempts at cumulative 1, 3, 7, 15, 30 and 45 minutes after the first failure, with the defaults, each attempt
// followed by the next turn failing.
func TestTemporaryAttemptsFollowTheBackoffAndNeedUnreadMail(t *testing.T) {
	harness := newEpisodeHarness(t)
	origin := harness.clock.now()
	harness.driver.set("failed", "turn-0", "serverOverloaded")
	harness.tick(0, false)
	var attempts []time.Duration
	for step := 1; len(attempts) < 6 && step < 3000; step++ {
		if harness.tick(10*time.Second, false) {
			attempts = append(attempts, harness.since(origin))
			harness.driver.set("busy", "", "")
			harness.tick(0, false)
			harness.driver.set("failed", "turn-"+time.Duration(len(attempts)).String(), "serverOverloaded")
			harness.tick(0, false)
		}
	}
	want := []time.Duration{1, 3, 7, 15, 30, 45}
	if len(attempts) != 6 {
		t.Fatalf("attempts at %v", attempts)
	}
	for index, minutes := range want {
		if attempts[index] != minutes*time.Minute {
			t.Fatalf("attempts at %v, want cumulative %v minutes", attempts, want)
		}
	}
}

func TestADueAttemptWithoutUnreadMailRunsOnTheNextMailboxWake(t *testing.T) {
	harness := newEpisodeHarness(t)
	setCodexUnread(harness.wire, episodeNoMail)
	harness.driver.set("failed", "turn-1", "serverOverloaded")
	harness.tick(time.Second, false)
	for step := 0; step < 30; step++ {
		harness.tick(10*time.Second, false)
	}
	reads := harness.wire.Count("room", "GET", "/v1/members/"+codexFixtureMember+"/inbox/summary")
	if harness.driver.startCount() != 0 || reads != 1 {
		t.Fatalf("starts=%d summary reads=%d: a due attempt without mail must check once and wait", harness.driver.startCount(), reads)
	}
	setCodexUnread(harness.wire, codexOneUnread)
	if !harness.tick(time.Second, true) || harness.driver.startCount() != 1 {
		t.Fatal("the next mailbox wake did not run the due attempt")
	}
	if text := harness.driver.starts[0].text; !strings.HasPrefix(text, "Teamup: 1 unread") || harness.driver.starts[0].method != StartTurnMethodID {
		t.Fatalf("attempt = %+v", harness.driver.starts[0])
	}
}

// C-6: a permanent failure is never retried automatically; a turn started by someone else moves it to attempting, and
// its failure keeps the same episode.
func TestPermanentFailureHasNoAutomaticStartAndKeepsItsEpisodeAcrossADirectTurn(t *testing.T) {
	harness := newEpisodeHarness(t)
	harness.driver.set("failed", "turn-1", "unauthorized")
	harness.tick(time.Second, false)
	for step := 0; step < 8640; step++ {
		harness.tick(10*time.Second, true)
	}
	if harness.driver.startCount() != 0 {
		t.Fatalf("a permanent failure was started %d times", harness.driver.startCount())
	}
	harness.driver.set("busy", "", "")
	harness.tick(5*time.Second, false)
	if harness.room.episode.state != episodeAttempting || harness.room.episode.n != 1 {
		t.Fatalf("after a direct turn started: %+v", harness.room.episode)
	}
	harness.driver.set("failed", "turn-2", "unauthorized")
	harness.tick(5*time.Second, false)
	if episode := harness.room.episode; episode.state != episodeWaiting || episode.n != 2 || episode.class != classPermanent {
		t.Fatalf("after the direct turn failed: %+v", episode)
	}
}

// C-7: every transition of the state machine.
func TestEpisodeStateMachineTransitions(t *testing.T) {
	start := time.Date(2026, 10, 20, 8, 0, 0, 0, time.UTC)
	delay := func(n int) time.Duration { return backoffDelay(n, time.Minute, 15*time.Minute) }
	failed := func(id, kind string, at time.Time) nativeObservation {
		return nativeObservation{status: "failed", failureID: id, kind: kind, at: at}
	}
	observe := func(status string) nativeObservation { return nativeObservation{status: status, at: start} }
	waiting := func() *failureEpisode {
		episode := &failureEpisode{}
		episode.observe(failed("a", "serverOverloaded", start), start, delay)
		return episode
	}
	attempting := func() *failureEpisode {
		episode := waiting()
		episode.observe(observe("busy"), start, delay)
		return episode
	}
	check := func(name string, episode *failureEpisode, state episodeState, class failureClass, n int, next time.Time) {
		t.Helper()
		if episode.state != state || (state != episodeNone && (episode.class != class || episode.n != n)) || (!next.IsZero() && !episode.nextAt.Equal(next)) {
			t.Fatalf("%s: %+v", name, episode)
		}
	}
	later := start.Add(30 * time.Second)

	episode := &failureEpisode{}
	episode.observe(failed("a", "serverOverloaded", start), start, delay)
	check("none to waiting", episode, episodeWaiting, classTemporary, 1, start.Add(time.Minute))
	// A suspended episode (delivery fence active) has no timer; a release makes a temporary one due, a permanent one never.
	episode = waiting()
	episode.suspend()
	check("suspended keeps n and has no timer", episode, episodeWaiting, classTemporary, 1, time.Time{})
	if !episode.nextAt.IsZero() || !episode.suspended {
		t.Fatalf("suspended episode %+v", episode)
	}
	episode.observe(failed("a", "serverOverloaded", later), later, delay)
	episode.observe(observe("unknown"), start.Add(time.Hour), delay)
	if !episode.nextAt.IsZero() {
		t.Fatal("a suspended episode was rescheduled")
	}
	episode.release(later)
	check("release makes a temporary episode due now", episode, episodeWaiting, classTemporary, 1, later)
	episode = &failureEpisode{}
	episode.observe(failed("a", "unauthorized", start), start, delay)
	episode.suspend()
	episode.release(later)
	if !episode.nextAt.IsZero() || episode.suspended {
		t.Fatalf("a permanent release has no timer: %+v", episode)
	}

	episode = waiting()
	episode.observe(observe("busy"), later, delay)
	check("waiting to attempting on busy", episode, episodeAttempting, classTemporary, 1, time.Time{})
	episode = waiting()
	if episode.observe(failed("a", "serverOverloaded", later), later, delay) {
		t.Fatal("the same failure changed the episode")
	}
	check("waiting, failed(same)", episode, episodeWaiting, classTemporary, 1, start.Add(time.Minute))
	episode = waiting()
	episode.observe(failed("b", "unauthorized", later), later, delay)
	check("waiting, failed(new) merges to permanent", episode, episodeWaiting, classPermanent, 2, time.Time{})
	episode = waiting()
	episode.observe(failed("b", "rateLimitExceeded", later), later, delay)
	check("waiting, failed(new) stays temporary", episode, episodeWaiting, classTemporary, 2, later.Add(2*time.Minute))
	episode = waiting()
	episode.observe(observe("idle"), later, delay)
	check("waiting to none on idle", episode, episodeNone, 0, 0, time.Time{})

	episode = attempting()
	episode.observe(observe("busy"), later, delay)
	episode.observe(observe("unknown"), later, delay)
	check("attempting ignores busy and unknown", episode, episodeAttempting, classTemporary, 1, time.Time{})
	episode.observe(failed("a", "serverOverloaded", later), later, delay)
	check("attempting, failed(same) returns to waiting with the same n", episode, episodeWaiting, classTemporary, 1, later.Add(time.Minute))
	episode = attempting()
	episode.observe(failed("b", "serverOverloaded", later), later, delay)
	check("attempting, failed(new)", episode, episodeWaiting, classTemporary, 2, later.Add(2*time.Minute))
	episode = attempting()
	episode.observe(observe("idle"), later, delay)
	check("attempting to none on idle", episode, episodeNone, 0, 0, time.Time{})

	// Permanent never returns to temporary within an episode.
	episode = waiting()
	episode.observe(failed("b", "unauthorized", later), later, delay)
	episode.observe(failed("c", "serverOverloaded", later), later, delay)
	check("permanent stays permanent", episode, episodeWaiting, classPermanent, 3, time.Time{})
}

// C-8: an observed idle ends the episode, from waiting or attempting.
func TestObservedIdleEndsTheEpisode(t *testing.T) {
	for _, mid := range []string{"waiting", "attempting"} {
		harness := newEpisodeHarness(t)
		harness.driver.set("failed", "turn-1", "serverOverloaded")
		harness.tick(time.Second, false)
		if mid == "attempting" {
			harness.driver.set("busy", "", "")
			harness.tick(5*time.Second, false)
		}
		harness.driver.set("idle", "", "")
		harness.tick(5*time.Second, false)
		if harness.room.episode.state != episodeNone {
			t.Fatalf("%s: %+v", mid, harness.room.episode)
		}
	}
}

// C-10: an unknown read during an episode starts nothing and reschedules at the same delay, without doubling.
func TestUnknownDuringAnEpisodeReschedulesAtTheSameDelay(t *testing.T) {
	harness := newEpisodeHarness(t)
	harness.driver.set("failed", "turn-1", "serverOverloaded")
	harness.tick(time.Second, false)
	harness.driver.set("unknown", "", "")
	harness.tick(time.Minute, false)
	episode := harness.room.episode
	if harness.driver.startCount() != 0 || episode.n != 1 || !episode.nextAt.Equal(harness.clock.now().Add(time.Minute)) {
		t.Fatalf("starts=%d %+v at %v", harness.driver.startCount(), episode, harness.clock.now())
	}
}

// C-11: only a definite refusal increments n.
func TestOnlyADefiniteRefusalIncrementsTheOrdinal(t *testing.T) {
	refuse := func(code string) func() (ManagedDriverResponse, error) {
		return func() (ManagedDriverResponse, error) {
			return ManagedDriverResponse{Outcome: "failed", Code: code, Summary: "refused"}, nil
		}
	}
	for _, test := range []struct {
		name    string
		result  func() (ManagedDriverResponse, error)
		reread  string
		wantN   int
		wantNew episodeState
	}{
		{"native_busy then failed(same)", refuse("native_busy"), "failed", 2, episodeWaiting},
		{"native_busy then busy", refuse("native_busy"), "busy", 1, episodeAttempting},
		{"another refusal code", refuse("native_not_executed"), "failed", 2, episodeWaiting},
		{"a definite transport refusal", func() (ManagedDriverResponse, error) {
			return ManagedDriverResponse{}, &ManagedDriverError{Operation: "send", DefiniteNoEffect: true}
		}, "failed", 2, episodeWaiting},
		{"an uncertain transport result", func() (ManagedDriverResponse, error) {
			return ManagedDriverResponse{}, &ManagedDriverError{Operation: "send", OutcomeUnknown: true}
		}, "failed", 1, episodeAttempting},
		{"an outcome_unknown receipt", func() (ManagedDriverResponse, error) {
			return ManagedDriverResponse{Outcome: "outcome_unknown", Code: "native_outcome_unknown", Summary: "unknown"}, nil
		}, "failed", 1, episodeAttempting},
	} {
		t.Run(test.name, func(t *testing.T) {
			harness := newEpisodeHarness(t)
			harness.driver.set("failed", "turn-1", "serverOverloaded")
			harness.tick(time.Second, false)
			harness.driver.startResult = func() (ManagedDriverResponse, error) {
				harness.driver.mu.Unlock()
				defer harness.driver.mu.Lock()
				// The thread changed under the start: what the re-read sees.
				harness.driver.set(test.reread, "turn-1", "serverOverloaded")
				return test.result()
			}
			harness.tick(time.Minute, false)
			if episode := harness.room.episode; episode.n != test.wantN || episode.state != test.wantNew {
				t.Fatalf("%+v", episode)
			}
		})
	}
}

// C-12: a connector restart starts a new episode with n = 1 and the normal first delay.
func TestRestartStartsANewEpisodeAtTheFirstDelay(t *testing.T) {
	harness := newEpisodeHarness(t)
	harness.driver.set("failed", "turn-1", "serverOverloaded")
	harness.tick(time.Second, false)
	for _, wait := range []time.Duration{time.Minute, 2 * time.Minute} {
		harness.driver.set("failed", "turn-1", "serverOverloaded")
		harness.tick(wait, false)
	}
	second := newCodexWire()
	setCodexUnread(second, codexOneUnread)
	restarted := testSharedCodexRoom(t, second, harness.driver)
	restarted.clock = harness.clock.now
	restarted.retryBounds = harness.room.retryBounds
	restarted.refreshNativeActivity(context.Background())
	episode := restarted.episode
	if episode.state != episodeWaiting || episode.n != 1 || !episode.nextAt.Equal(harness.clock.now().Add(time.Minute)) {
		t.Fatalf("restarted episode %+v at %v", episode, harness.clock.now())
	}
	if restarted.attemptWakeStart(context.Background(), true) {
		t.Fatal("a restart bypassed the first delay")
	}
}

// C-13: every retry delay uses the immutable settings snapshot attached to
// this connector session, even after the saved project settings change.
func TestRetrySettingsStayFixedForTheConnectorSession(t *testing.T) {
	harness := newEpisodeHarness(t)
	harness.driver.set("failed", "turn-1", "serverOverloaded")
	harness.tick(time.Second, false)
	first := harness.room.episode.nextAt
	harness.bounds = [2]time.Duration{5 * time.Second, 20 * time.Second}
	harness.tick(time.Minute, false)
	harness.driver.set("busy", "", "")
	harness.tick(0, false)
	harness.driver.set("failed", "turn-2", "serverOverloaded")
	harness.tick(0, false)
	if want := harness.clock.now().Add(2 * time.Minute); !harness.room.episode.nextAt.Equal(want) || first.Equal(want) {
		t.Fatalf("saved edit changed the active session: next %v want %v", harness.room.episode.nextAt, want)
	}
	if backoffDelay(9, 5*time.Second, 20*time.Second) != 20*time.Second || backoffDelay(1, time.Minute, 15*time.Minute) != time.Minute {
		t.Fatal("backoff arithmetic")
	}
}

// C-16: repeated reads of the same failure change nothing the member shows.
func TestRepeatedReadsOfOneFailureLeaveTheEpisodeUnchanged(t *testing.T) {
	harness := newEpisodeHarness(t)
	harness.driver.set("failed", "turn-1", "serverOverloaded")
	harness.tick(time.Second, false)
	before, shown := harness.room.episode, harness.published()
	for read := 0; read < 10; read++ {
		harness.tick(5*time.Second, false)
	}
	after, now := harness.room.episode, harness.published()
	if after.n != before.n || after.class != before.class || !after.nextAt.Equal(before.nextAt) || !after.firstSeen.Equal(before.firstSeen) ||
		now.Reason.RetryAt == nil || !now.Reason.RetryAt.Equal(*shown.Reason.RetryAt) || !now.ObservedAt.Equal(*shown.ObservedAt) {
		t.Fatalf("before %+v after %+v shown %+v now %+v", before, after, shown, now)
	}
}

// C-17: busy and unknown during attempting cause no start.
func TestAttemptingStartsNothingOnBusyOrUnknown(t *testing.T) {
	harness := newEpisodeHarness(t)
	harness.driver.set("failed", "turn-1", "serverOverloaded")
	harness.tick(time.Second, false)
	harness.tick(time.Minute, false)
	if harness.driver.startCount() != 1 {
		t.Fatal("no attempt")
	}
	for _, status := range []string{"busy", "unknown", "busy"} {
		harness.driver.set(status, "", "")
		for step := 0; step < 30; step++ {
			harness.tick(30*time.Second, true)
		}
	}
	if harness.driver.startCount() != 1 || harness.room.episode.state != episodeAttempting {
		t.Fatalf("starts=%d %+v", harness.driver.startCount(), harness.room.episode)
	}
}

// C-18: an attempt whose outcome is not definite enters attempting; failed(same) returns to waiting with the same n,
// and no second start goes out before next_at.
func TestUncertainAttemptSettlesByTheNextReadsWithoutASecondStart(t *testing.T) {
	harness := newEpisodeHarness(t)
	harness.driver.set("failed", "turn-1", "serverOverloaded")
	harness.tick(time.Second, false)
	harness.driver.startResult = func() (ManagedDriverResponse, error) {
		return ManagedDriverResponse{}, &ManagedDriverError{Operation: "send", OutcomeUnknown: true}
	}
	harness.tick(time.Minute, false)
	if harness.room.episode.state != episodeAttempting || harness.driver.startCount() != 1 {
		t.Fatalf("%+v", harness.room.episode)
	}
	harness.tick(5*time.Second, true)
	episode := harness.room.episode
	if episode.state != episodeWaiting || episode.n != 1 || !episode.nextAt.Equal(harness.clock.now().Add(time.Minute)) {
		t.Fatalf("after the read: %+v", episode)
	}
	harness.tick(30*time.Second, true)
	if harness.driver.startCount() != 1 {
		t.Fatal("a second start went out before next_at")
	}
	harness.tick(31*time.Second, true)
	if harness.driver.startCount() != 2 {
		t.Fatal("the attempt did not run at next_at")
	}
}

// C-9: the loop owns the episode; a fence, a lifetime end or the connector stopping leaves no start behind.
func TestStoppingTheWakeLoopCancelsTheEpisode(t *testing.T) {
	harness := newEpisodeHarness(t)
	harness.driver.set("failed", "turn-1", "serverOverloaded")
	source := make(codexChannelWakes)
	done := make(chan struct{})
	if err := harness.room.StartWorker(func(ctx context.Context) {
		defer close(done)
		harness.room.mailboxWakes(ctx, source)
	}); err != nil {
		t.Fatal(err)
	}
	waitCodex(t, func() bool { return harness.published().Status == "unavailable" }, "episode did not start")
	if err := harness.room.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	<-done
	harness.clock.advance(24 * time.Hour)
	harness.room.attemptWakeStart(context.Background(), true)
	if harness.driver.startCount() != 0 || harness.room.episode.state != episodeNone {
		t.Fatalf("starts=%d %+v", harness.driver.startCount(), harness.room.episode)
	}
}

// C-20: a fence active before a due start sends nothing, leaves n unchanged, suspends the episode and reads the fence
// no more until a wake.
func TestMailPausedSuspendsTheEpisodeWithoutAStartOrALegacyFencePoll(t *testing.T) {
	harness := newEpisodeHarness(t)
	setCodexMailPaused(t, harness.room, harness.wire, true)
	harness.driver.set("failed", "turn-1", "serverOverloaded")
	harness.tick(time.Second, false)
	for step := 0; step < 3; step++ {
		harness.tick(time.Minute, false)
	}
	episode := harness.room.episode
	if harness.driver.startCount() != 0 || !episode.suspended || episode.n != 1 || episode.state != episodeWaiting || !episode.nextAt.IsZero() {
		t.Fatalf("starts=%d %+v", harness.driver.startCount(), episode)
	}
	if reads := harness.fenceReads(); reads != 0 {
		t.Fatalf("fence reads = %d, want no legacy fence requests", reads)
	}
	for step := 0; step < 100; step++ {
		harness.tick(10*time.Minute, false)
	}
	if harness.fenceReads() != 0 || harness.driver.startCount() != 0 {
		t.Fatalf("a suspended episode polled the fence (%d reads) or started (%d)", harness.fenceReads(), harness.driver.startCount())
	}
	if shown := harness.published(); shown.Status != "unavailable" || shown.Reason == nil || shown.Reason.RetryAt != nil {
		t.Fatalf("suspended activity %+v", shown)
	}
}

// A failure first seen at a registration wake while the fence is active starts a suspended episode with no timer.
func TestAFailureSeenWhileMailPausedStartsSuspended(t *testing.T) {
	harness := newEpisodeHarness(t)
	setCodexMailPaused(t, harness.room, harness.wire, true)
	harness.room.onResetWake(context.Background())
	harness.driver.set("failed", "turn-1", "serverOverloaded")
	harness.tick(time.Second, false)
	episode := harness.room.episode
	if !episode.suspended || episode.n != 1 || !episode.nextAt.IsZero() {
		t.Fatalf("%+v", episode)
	}
	harness.tick(time.Hour, true)
	if harness.driver.startCount() != 0 || harness.fenceReads() != 0 {
		t.Fatalf("starts=%d fence reads=%d", harness.driver.startCount(), harness.fenceReads())
	}
}

// C-19: a release reset wake for a fence-suspended temporary episode with unread mail sends exactly one immediate start;
// a permanent episode sends none; a reset wake from a cold reconnect with the fence released keeps the normal delay.
func TestReleaseResetWakeStartsOneImmediateAttemptForATemporaryEpisode(t *testing.T) {
	harness := newEpisodeHarness(t)
	setCodexMailPaused(t, harness.room, harness.wire, true)
	harness.driver.set("failed", "turn-1", "serverOverloaded")
	harness.tick(time.Second, false)
	harness.tick(time.Minute, false) // due: the fence read suspends the episode
	if !harness.room.episode.suspended || harness.driver.startCount() != 0 {
		t.Fatalf("not suspended: %+v", harness.room.episode)
	}
	setCodexMailPaused(t, harness.room, harness.wire, false)
	harness.room.onResetWake(context.Background())
	if started := harness.room.attemptWakeStart(context.Background(), true); !started || harness.driver.startCount() != 1 {
		t.Fatalf("release did not start one attempt: started=%v starts=%d", started, harness.driver.startCount())
	}
	harness.room.fenceFresh = false
	if harness.fenceReads() != 0 {
		t.Fatalf("fence reads = %d: the own-member pause copy needs no fence request", harness.fenceReads())
	}
	if again := harness.tick(5*time.Second, true); again || harness.driver.startCount() != 1 {
		t.Fatalf("a second start went out: %d", harness.driver.startCount())
	}
}

func TestReleaseResetWakeStartsNothingForAPermanentEpisodeOrAColdReconnect(t *testing.T) {
	harness := newEpisodeHarness(t)
	setCodexMailPaused(t, harness.room, harness.wire, true)
	harness.driver.set("failed", "turn-1", "unauthorized")
	harness.room.onResetWake(context.Background())
	harness.tick(time.Second, false)
	setCodexMailPaused(t, harness.room, harness.wire, false)
	harness.room.onResetWake(context.Background())
	if harness.room.attemptWakeStart(context.Background(), true) || harness.driver.startCount() != 0 {
		t.Fatal("a permanent episode started after release")
	}

	cold := newEpisodeHarness(t)
	cold.driver.set("failed", "turn-1", "serverOverloaded")
	cold.room.onResetWake(context.Background()) // a reconnect: the fence is released, nothing is suspended
	cold.tick(time.Second, true)
	if cold.driver.startCount() != 0 || cold.room.episode.suspended || !cold.room.episode.nextAt.Equal(cold.clock.now().Add(time.Minute)) {
		t.Fatalf("cold reconnect bypassed the first delay: starts=%d %+v at %v", cold.driver.startCount(), cold.room.episode, cold.clock.now())
	}
}

// Through the loop: a fence-suspended episode is released by a reset wake and starts once.
func TestLoopReleasesASuspendedEpisodeOnAResetWake(t *testing.T) {
	harness := newEpisodeHarness(t)
	setCodexMailPaused(t, harness.room, harness.wire, true)
	harness.driver.set("failed", "turn-1", "serverOverloaded")
	source := make(codexChannelWakes)
	if err := harness.room.StartWorker(func(ctx context.Context) { harness.room.mailboxWakes(ctx, source) }); err != nil {
		t.Fatal(err)
	}
	waitCodex(t, func() bool { return harness.published().Status == "unavailable" }, "episode did not start")
	harness.clock.advance(2 * time.Minute)
	waitCodex(t, func() bool {
		activity := harness.published()
		return activity.Status == "unavailable" && activity.Reason != nil && activity.Reason.RetryAt == nil
	}, "the due start did not suspend on mail_paused")
	if harness.driver.startCount() != 0 {
		t.Fatal("started under an active fence")
	}
	setCodexMailPaused(t, harness.room, harness.wire, false)
	wake := codexTestWake(harness.room.SessionGeneration(), "normal").wake
	wake.Reason = "reset"
	sendCodexWake(t, source, wake)
	waitCodex(t, func() bool { return harness.driver.startCount() == 1 }, "the release reset wake did not start one attempt")
}
