package antigravity

import (
	"context"
	"errors"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

const (
	batchA   = "bat_aaaaaaaaaaaaaaaaaaaaaaaaaa"
	batchB   = "bat_bbbbbbbbbbbbbbbbbbbbbbbbbb"
	convoID  = "11111111-2222-3333-4444-555555555555"
	baseTime = "2026-11-30T10:00:00.000Z"
)

// fakeClock hands out timers that fire only when the test says so.
type fakeClock struct {
	mu     sync.Mutex
	timers []*fakeTimer
}

type fakeTimer struct {
	d       time.Duration
	c       chan time.Time
	stopped bool
	fired   bool
}

func (f *fakeClock) newTimer(d time.Duration) (<-chan time.Time, func() bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t := &fakeTimer{d: d, c: make(chan time.Time, 1)}
	f.timers = append(f.timers, t)
	return t.c, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		was := !t.stopped && !t.fired
		t.stopped = true
		return was
	}
}

func (f *fakeClock) snapshot() (started, live int, durations []time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, t := range f.timers {
		started++
		durations = append(durations, t.d)
		if !t.stopped && !t.fired {
			live++
		}
	}
	return
}

// fireLast fires the newest live timer.
func (f *fakeClock) fireLast(t *testing.T) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.timers) - 1; i >= 0; i-- {
		if timer := f.timers[i]; !timer.stopped && !timer.fired {
			timer.fired = true
			timer.c <- time.Now()
			return
		}
	}
	t.Fatal("no live timer to fire")
}

func waitFor(t *testing.T, what string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func prompt(id string) connectorchat.Prompt {
	return connectorchat.Prompt{BatchID: id, Text: "Teamup mail: 1 message · batch " + id + "\nBody <&> of " + id}
}

func req(event string, opts ...func(*HookRequest)) HookRequest {
	r := HookRequest{V: 1, Event: event, ConversationID: convoID, ObservedAt: baseTime, BatchIDs: []string{}}
	for _, opt := range opts {
		opt(&r)
	}
	return r
}

func at(ts string) func(*HookRequest) { return func(r *HookRequest) { r.ObservedAt = ts } }
func ids(v ...string) func(*HookRequest) {
	return func(r *HookRequest) { r.BatchIDs = v }
}
func inv(n int) func(*HookRequest) { return func(r *HookRequest) { r.InvocationNum = &n } }
func stop(idle bool) func(*HookRequest) {
	return func(r *HookRequest) { zero := 0; r.ExecutionNum, r.FullyIdle = &zero, &idle }
}

func hooksPort(clock *fakeClock) *port {
	p := newPort(routeHooks, nil)
	p.newTimer = clock.newTimer
	return p
}

type submitted struct {
	done   chan struct{}
	result localroom.DeliveryResult
}

func submitAsync(t *testing.T, p *port, ctx context.Context, pr connectorchat.Prompt, urgent bool) *submitted {
	s := &submitted{done: make(chan struct{})}
	go func() { s.result = p.Submit(ctx, pr, urgent); close(s.done) }()
	waitFor(t, "offer", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.offer != nil || p.pending != nil
	})
	return s
}

func (s *submitted) wait(t *testing.T) localroom.DeliveryResult {
	t.Helper()
	select {
	case <-s.done:
		return s.result
	case <-time.After(3 * time.Second):
		t.Fatal("Submit did not return")
		return localroom.DeliveryResult{}
	}
}

func TestHooksUrgentOfferTakenByPreInvocationAtBothInvocationNumbers(t *testing.T) {
	for _, n := range []int{0, 1} {
		clock := &fakeClock{}
		p := hooksPort(clock)
		s := submitAsync(t, p, context.Background(), prompt(batchA), true)
		want := `{"injectSteps":[{"userMessage":"Teamup mail: 1 message · batch ` + batchA + `\nBody <&> of ` + batchA + `"}]}`
		if got := p.HandleHook(req("PreInvocation", inv(n))); got != want {
			t.Fatalf("n=%d answer = %s", n, got)
		}
		started, live, durations := clock.snapshot()
		if started != 1 || live != 1 || durations[0] != 60*time.Second {
			t.Fatalf("timer: %d %d %v", started, live, durations)
		}
		// Anything else leaves it taken.
		if got := p.HandleHook(req("PostToolUse")); got != "{}" {
			t.Fatal(got)
		}
		select {
		case <-s.done:
			t.Fatal("returned before an accepting request")
		default:
		}
		if got := p.HandleHook(req("PostInvocation", ids(batchA))); got != "{}" {
			t.Fatal(got)
		}
		if r := s.wait(t); r.Outcome != localroom.DeliveryAccepted {
			t.Fatalf("outcome = %+v", r)
		}
		if _, live, _ := clock.snapshot(); live != 0 {
			t.Fatal("the acceptance timer must stop")
		}
		if r := p.Lookup(context.Background(), connectorchat.LandingBatch{}); r.Outcome != localroom.DeliveryAccepted {
			t.Fatalf("lookup = %+v", r)
		}
	}
}

func TestHooksNormalOfferWaitsForStopWithFullyIdle(t *testing.T) {
	clock := &fakeClock{}
	p := hooksPort(clock)
	s := submitAsync(t, p, context.Background(), prompt(batchA), false)
	for _, r := range []HookRequest{
		req("PreInvocation", inv(0)), req("PreInvocation", inv(1)), req("SessionStart"), req("PostToolUse"),
		req("Stop", stop(false)),
	} {
		if got := p.HandleHook(r); got != "{}" {
			t.Fatalf("%s answered %s", r.Event, got)
		}
	}
	if started, _, _ := clock.snapshot(); started != 0 {
		t.Fatal("an untaken offer has no timeout")
	}
	want := `{"decision":"continue","reason":"Teamup mail: 1 message · batch ` + batchA + `\nBody <&> of ` + batchA + `"}`
	if got := p.HandleHook(req("Stop", stop(true))); got != want {
		t.Fatalf("answer = %s", got)
	}
	// Taken by Stop: the first later PreInvocation accepts.
	if got := p.HandleHook(req("PostToolUse")); got != "{}" {
		t.Fatal(got)
	}
	if got := p.HandleHook(req("PreInvocation", inv(1))); got != "{}" {
		t.Fatal(got)
	}
	if r := s.wait(t); r.Outcome != localroom.DeliveryAccepted {
		t.Fatalf("outcome = %+v", r)
	}
}

func TestHooksStopTwiceTakesAgainWithANewTimer(t *testing.T) {
	clock := &fakeClock{}
	p := hooksPort(clock)
	s := submitAsync(t, p, context.Background(), prompt(batchA), true)
	if got := p.HandleHook(req("Stop", stop(true))); !strings.HasPrefix(got, `{"decision":"continue"`) {
		t.Fatal(got)
	}
	if got := p.HandleHook(req("Stop", stop(false))); got != "{}" {
		t.Fatal(got)
	}
	if got := p.HandleHook(req("Stop", stop(true))); !strings.HasPrefix(got, `{"decision":"continue"`) {
		t.Fatalf("second Stop: %s", got)
	}
	if started, live, _ := clock.snapshot(); started != 2 || live != 1 {
		t.Fatalf("timers started %d live %d", started, live)
	}
	p.HandleHook(req("PreInvocation", inv(0)))
	if r := s.wait(t); r.Outcome != localroom.DeliveryAccepted {
		t.Fatalf("outcome = %+v", r)
	}
}

func TestHooksTakenOfferUncertainAfterSixtySecondsThenLateAcceptanceShowsInLookup(t *testing.T) {
	clock := &fakeClock{}
	p := hooksPort(clock)
	s := submitAsync(t, p, context.Background(), prompt(batchA), true)
	p.HandleHook(req("PreInvocation", inv(0)))
	clock.fireLast(t)
	if r := s.wait(t); r.Outcome != localroom.DeliveryUncertain {
		t.Fatalf("outcome = %+v", r)
	}
	if r := p.Lookup(context.Background(), connectorchat.LandingBatch{}); r.Outcome != localroom.DeliveryUncertain {
		t.Fatalf("lookup = %+v", r)
	}
	p.HandleHook(req("PostToolUse", ids(batchA)))
	if r := p.Lookup(context.Background(), connectorchat.LandingBatch{}); r.Outcome != localroom.DeliveryAccepted {
		t.Fatalf("lookup after late hook = %+v", r)
	}
}

func TestHooksReplayAcceptedByAnyHandOverOfTheBatch(t *testing.T) {
	clock := &fakeClock{}
	p := hooksPort(clock)
	s := submitAsync(t, p, context.Background(), prompt(batchA), true)
	p.HandleHook(req("PreInvocation", inv(0)))
	clock.fireLast(t)
	s.wait(t)
	p.Lookup(context.Background(), connectorchat.LandingBatch{}) // uncertain: the next Submit is a replay
	s2 := submitAsync(t, p, context.Background(), prompt(batchB), true)
	p.HandleHook(req("PreInvocation", inv(0)))
	// The first hand-over's header shows up: the batch landed.
	p.HandleHook(req("PostInvocation", ids(batchA)))
	if r := p.Lookup(context.Background(), connectorchat.LandingBatch{}); r.Outcome != localroom.DeliveryAccepted {
		t.Fatalf("lookup = %+v", r)
	}
	p.mu.Lock()
	o := p.offer
	p.mu.Unlock()
	if o != nil {
		p.mu.Lock()
		p.finishLocked(o, localroom.DeliveryAccepted)
		p.mu.Unlock()
	}
	s2.wait(t)
}

func TestHooksCancelledOfferIsRefusedWhenUntakenAndUncertainWhenTaken(t *testing.T) {
	clock := &fakeClock{}
	p := hooksPort(clock)
	ctx, cancel := context.WithCancel(context.Background())
	s := submitAsync(t, p, ctx, prompt(batchA), false)
	cancel()
	if r := s.wait(t); r.Outcome != localroom.DeliveryRefused {
		t.Fatalf("untaken = %+v", r)
	}
	p.mu.Lock()
	if p.offer != nil {
		t.Fatal("offer left behind")
	}
	p.mu.Unlock()
	if got := p.HandleHook(req("Stop", stop(true))); got != "{}" {
		t.Fatalf("no offer must answer {}: %s", got)
	}
	ctx, cancel = context.WithCancel(context.Background())
	s = submitAsync(t, p, ctx, prompt(batchB), false)
	p.HandleHook(req("Stop", stop(true)))
	cancel()
	if r := s.wait(t); r.Outcome != localroom.DeliveryUncertain {
		t.Fatalf("taken = %+v", r)
	}
}

func TestHooksFirstHandOverRunsTheIdleNoticeOncePerProcess(t *testing.T) {
	clock := &fakeClock{}
	p := hooksPort(clock)
	var count int
	var once sync.Once
	p.notice = func() { once.Do(func() { count++ }) }
	for _, id := range []string{batchA, batchB} {
		ctx, cancel := context.WithCancel(context.Background())
		s := submitAsync(t, p, ctx, prompt(id), false)
		cancel()
		s.wait(t)
	}
	if count != 1 {
		t.Fatalf("notice ran %d times", count)
	}
}

type fakeTmux struct {
	mu    sync.Mutex
	calls [][]string
	stdin []string
	fail  map[string]int
}

func (f *fakeTmux) run(_ context.Context, args []string, stdin string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, args)
	f.stdin = append(f.stdin, stdin)
	if code, bad := f.fail[args[0]]; bad {
		return code, errors.New("exit")
	}
	return 0, nil
}

func tmuxPort(clock *fakeClock, tmux *fakeTmux) *port {
	submitter := &tmuxSubmitter{run: tmux.run, pane: "%7", settle: time.Millisecond}
	p := newPort(routeTmux, submitter.submit)
	p.newTimer = clock.newTimer
	return p
}

func TestTmuxHandOverCommandsAndAcceptanceBySessionStartAndPreInvocation(t *testing.T) {
	for _, event := range []string{"SessionStart", "PreInvocation"} {
		clock, tmux := &fakeClock{}, &fakeTmux{}
		p := tmuxPort(clock, tmux)
		s := submitAsync(t, p, context.Background(), prompt(batchA), true)
		waitFor(t, "send-keys", func() bool {
			tmux.mu.Lock()
			defer tmux.mu.Unlock()
			return len(tmux.calls) == 3
		})
		if got := p.HandleHook(req(event, ids(batchA))); got != "{}" {
			t.Fatal(got)
		}
		if r := s.wait(t); r.Outcome != localroom.DeliveryAccepted {
			t.Fatalf("%s outcome = %+v", event, r)
		}
		wantCalls := [][]string{
			{"load-buffer", "-b", "teamup-" + strings.TrimPrefix(batchA, "bat_"), "-"},
			{"paste-buffer", "-p", "-r", "-d", "-b", "teamup-" + strings.TrimPrefix(batchA, "bat_"), "-t", "%7"},
			{"send-keys", "-t", "%7", "Enter"},
		}
		if !reflect.DeepEqual(tmux.calls, wantCalls) || tmux.stdin[0] != prompt(batchA).Text {
			t.Fatalf("calls = %v", tmux.calls)
		}
	}
}

func TestTmuxOtherEventsDoNotAccept(t *testing.T) {
	clock, tmux := &fakeClock{}, &fakeTmux{}
	p := tmuxPort(clock, tmux)
	s := submitAsync(t, p, context.Background(), prompt(batchA), false)
	waitFor(t, "hand-over", func() bool { tmux.mu.Lock(); defer tmux.mu.Unlock(); return len(tmux.calls) == 3 })
	for _, event := range []string{"PostInvocation", "PostToolUse", "Stop"} {
		p.HandleHook(req(event, ids(batchA)))
	}
	select {
	case <-s.done:
		t.Fatal("accepted by the wrong event")
	case <-time.After(20 * time.Millisecond):
	}
	p.HandleHook(req("PreInvocation", ids(batchB))) // another batch
	p.HandleHook(req("PreInvocation", ids(batchA)))
	s.wait(t)
}

func TestTmuxBusyConversationNeverTimesOutAndIsNotPastedAgain(t *testing.T) {
	clock, tmux := &fakeClock{}, &fakeTmux{}
	p := tmuxPort(clock, tmux)
	p.HandleHook(req("PreInvocation")) // busy
	s := submitAsync(t, p, context.Background(), prompt(batchA), true)
	waitFor(t, "hand-over", func() bool { tmux.mu.Lock(); defer tmux.mu.Unlock(); return len(tmux.calls) == 3 })
	time.Sleep(20 * time.Millisecond)
	if started, _, _ := clock.snapshot(); started != 0 {
		t.Fatal("no timer while the conversation is busy")
	}
	select {
	case <-s.done:
		t.Fatal("returned while busy")
	default:
	}
	p.HandleHook(req("PreInvocation", at("2026-11-30T10:00:05.000Z"), ids(batchA)))
	if r := s.wait(t); r.Outcome != localroom.DeliveryAccepted {
		t.Fatalf("outcome = %+v", r)
	}
	if len(tmux.calls) != 3 {
		t.Fatalf("pasted again: %v", tmux.calls)
	}
}

func TestTmuxIdleCountRunsSixtySecondsThenUncertain(t *testing.T) {
	clock, tmux := &fakeClock{}, &fakeTmux{}
	p := tmuxPort(clock, tmux)
	p.HandleHook(req("Stop", stop(true))) // idle
	s := submitAsync(t, p, context.Background(), prompt(batchA), false)
	waitFor(t, "timer", func() bool { started, _, _ := clock.snapshot(); return started == 1 })
	if _, _, d := clock.snapshot(); d[0] != 60*time.Second {
		t.Fatalf("timer = %v", d)
	}
	clock.fireLast(t)
	if r := s.wait(t); r.Outcome != localroom.DeliveryUncertain {
		t.Fatalf("outcome = %+v", r)
	}
}

func TestTmuxCountPausesWhenTheConversationBecomesBusy(t *testing.T) {
	clock, tmux := &fakeClock{}, &fakeTmux{}
	p := tmuxPort(clock, tmux)
	p.HandleHook(req("Stop", stop(true)))
	s := submitAsync(t, p, context.Background(), prompt(batchA), false)
	waitFor(t, "timer", func() bool { started, _, _ := clock.snapshot(); return started == 1 })
	p.HandleHook(req("PostToolUse", at("2026-11-30T10:00:01.000Z")))
	waitFor(t, "timer stopped", func() bool { _, live, _ := clock.snapshot(); return live == 0 })
	p.HandleHook(req("PreInvocation", at("2026-11-30T10:00:02.000Z"), ids(batchA)))
	s.wait(t)
}

func TestTmuxFailures(t *testing.T) {
	cases := []struct {
		command string
		outcome localroom.DeliveryOutcome
	}{
		{"load-buffer", localroom.DeliveryRefused},
		{"paste-buffer", localroom.DeliveryRefused},
		{"send-keys", localroom.DeliveryUncertain},
	}
	for _, c := range cases {
		clock, tmux := &fakeClock{}, &fakeTmux{fail: map[string]int{c.command: 1}}
		p := tmuxPort(clock, tmux)
		r := p.Submit(context.Background(), prompt(batchA), false)
		want := "Antigravity didn't take the mail: tmux " + c.command + " failed (exit 1)."
		if r.Outcome != c.outcome || r.Err == nil || r.Err.Error() != want {
			t.Fatalf("%s: %+v", c.command, r)
		}
		last := tmux.calls[len(tmux.calls)-1]
		if last[0] != "delete-buffer" {
			t.Fatalf("%s: buffer not cleaned: %v", c.command, tmux.calls)
		}
	}
}

func TestSubmitRefusesPromptWithoutBatchID(t *testing.T) {
	p := hooksPort(&fakeClock{})
	r := p.Submit(context.Background(), connectorchat.Prompt{Text: "no header"}, false)
	if r.Outcome != localroom.DeliveryRefused {
		t.Fatalf("%+v", r)
	}
}

type published struct {
	mu     sync.Mutex
	status []string
	traces []string
}

func (pub *published) statuses() []string {
	pub.mu.Lock()
	defer pub.mu.Unlock()
	return append([]string(nil), pub.status...)
}

func (pub *published) traceLines() []string {
	pub.mu.Lock()
	defer pub.mu.Unlock()
	return append([]string(nil), pub.traces...)
}

func (pub *published) attach(p *port) {
	p.publish = func(s localroom.AgentStatus) {
		pub.mu.Lock()
		pub.status = append(pub.status, s.Status)
		pub.mu.Unlock()
	}
	p.trace = func(line string) { pub.mu.Lock(); pub.traces = append(pub.traces, line); pub.mu.Unlock() }
}

func TestActivityFromEveryEventAndStopArm(t *testing.T) {
	p := hooksPort(&fakeClock{})
	pub := &published{}
	pub.attach(p)
	p.startTracing()
	if got := pub.traceLines(); !reflect.DeepEqual(got, []string{"activity unknown at start"}) {
		t.Fatalf("traces = %v", got)
	}
	step := func(n int, event string, opts ...func(*HookRequest)) {
		p.HandleHook(req(event, append([]func(*HookRequest){at("2026-11-30T10:00:0" + string(rune('0'+n)) + ".000Z")}, opts...)...))
	}
	step(1, "SessionStart")
	step(2, "PreInvocation")
	step(3, "Stop", stop(true)) // answered {}: idle
	step(4, "PostToolUse")
	step(5, "Stop", stop(false)) // an asynchronous command still runs: busy
	step(6, "Stop", stop(true))  // idle again
	step(7, "PostInvocation")
	want := []string{"busy", "busy", "idle", "busy", "busy", "idle", "busy"}
	waitFor(t, "published statuses", func() bool { return len(pub.statuses()) == len(want) && len(pub.traceLines()) == 6 })
	if got := pub.statuses(); !reflect.DeepEqual(got, want) {
		t.Fatalf("status = %v", got)
	}
	wantTraces := []string{
		"activity unknown at start",
		"activity busy from live SessionStart at 2026-11-30T10:00:01Z",
		"activity idle from live Stop at 2026-11-30T10:00:03Z",
		"activity busy from live PostToolUse at 2026-11-30T10:00:04Z",
		"activity idle from live Stop at 2026-11-30T10:00:06Z",
		"activity busy from live PostInvocation at 2026-11-30T10:00:07Z",
	}
	if got := pub.traceLines(); !reflect.DeepEqual(got, wantTraces) {
		t.Fatalf("traces = %v", got)
	}
}

func TestActivityStopAnsweredContinueIsBusyAndOlderObservationsAreIgnored(t *testing.T) {
	clock := &fakeClock{}
	p := hooksPort(clock)
	pub := &published{}
	pub.attach(p)
	submitAsync(t, p, context.Background(), prompt(batchA), false)
	p.HandleHook(req("Stop", stop(true), at("2026-11-30T10:00:05.000Z")))
	p.HandleHook(req("PreInvocation", at("2026-11-30T10:00:01.000Z"))) // older: ignored
	waitFor(t, "status", func() bool { return len(pub.statuses()) == 1 })
	time.Sleep(20 * time.Millisecond)
	if got := pub.statuses(); !reflect.DeepEqual(got, []string{"busy"}) {
		t.Fatalf("status = %v", got)
	}
}

func TestCapacityAndEncodedSizePerRoute(t *testing.T) {
	tm, hk := newPort(routeTmux, nil), newPort(routeHooks, nil)
	if tm.Capacity() != 191984 || hk.Capacity() != 48960 {
		t.Fatalf("capacities %d %d", tm.Capacity(), hk.Capacity())
	}
	text := strings.Repeat("é", 10)
	for _, p := range []*port{tm, hk} {
		if got := p.EncodedSize(connectorchat.Prompt{Text: text}); got != 20 {
			t.Fatalf("EncodedSize = %d", got)
		}
		if p.Name() != "Antigravity" || p.ReplayMode() != localroom.ReplayNewID || p.State() != (localroom.DeliveryAppState{}) {
			t.Fatal("port definition")
		}
	}
	if tm.RouteID() == hk.RouteID() || tm.RouteID() == newPort(routeTmux, nil).RouteID() {
		t.Fatal("route IDs must differ")
	}
	over := strings.Repeat("x", 48961)
	if int64(hk.EncodedSize(connectorchat.Prompt{Text: over})) <= hk.Capacity() ||
		int64(tm.EncodedSize(connectorchat.Prompt{Text: over})) > tm.Capacity() {
		t.Fatal("boundary")
	}
}

// Review finding 1: a slow room never delays a hook answer or the delivery side.
func TestSlowStatusPublishNeitherDelaysHookAnswersNorBlocksSubmit(t *testing.T) {
	clock := &fakeClock{}
	p := hooksPort(clock)
	release := make(chan struct{})
	var mu sync.Mutex
	var got []string
	p.publish = func(s localroom.AgentStatus) {
		<-release
		mu.Lock()
		got = append(got, s.Status)
		mu.Unlock()
	}
	p.HandleHook(req("SessionStart")) // the publisher is now stuck in publish
	s := submitAsync(t, p, context.Background(), prompt(batchA), true)
	start := time.Now()
	answer := p.HandleHook(req("PreInvocation", at("2026-11-30T10:00:01.000Z"), inv(0)))
	if !strings.HasPrefix(answer, `{"injectSteps"`) || time.Since(start) > 500*time.Millisecond {
		t.Fatalf("answer %q after %v", answer, time.Since(start))
	}
	p.HandleHook(req("PostInvocation", at("2026-11-30T10:00:02.000Z"), ids(batchA)))
	if r := s.wait(t); r.Outcome != localroom.DeliveryAccepted {
		t.Fatalf("outcome = %+v", r)
	}
	if r := p.Lookup(context.Background(), connectorchat.LandingBatch{}); r.Outcome != localroom.DeliveryAccepted {
		t.Fatalf("lookup = %+v", r)
	}
	close(release)
	waitFor(t, "ordered publication", func() bool { mu.Lock(); defer mu.Unlock(); return len(got) == 3 })
}

// Review finding 2: no goroutine outlives its offer.
func TestOffersLeaveNoGoroutineBehind(t *testing.T) {
	clock := &fakeClock{}
	p := hooksPort(clock)
	before := runtime.NumGoroutine()
	for i := 0; i < 40; i++ {
		id := "bat_" + strings.Repeat(string(rune('a'+i%26)), 25) + string(rune('a'+i/26))
		s := submitAsync(t, p, context.Background(), prompt(id), false)
		p.HandleHook(req("Stop", stop(true)))
		p.HandleHook(req("Stop", stop(true))) // a retake
		p.HandleHook(req("PreInvocation", inv(0)))
		if r := s.wait(t); r.Outcome != localroom.DeliveryAccepted {
			t.Fatalf("%d: %+v", i, r)
		}
	}
	waitFor(t, "goroutines to end", func() bool { return runtime.NumGoroutine() <= before+3 })
}

// Review finding 3 (Method "taken by PreInvocation"): only the hand-over's ID accepts.
func TestTakenByPreInvocationIsNotAcceptedWithoutTheHandOversID(t *testing.T) {
	for _, event := range []string{"PostInvocation", "PostToolUse", "PreInvocation", "SessionStart"} {
		p := hooksPort(&fakeClock{})
		s := submitAsync(t, p, context.Background(), prompt(batchA), true)
		p.HandleHook(req("PreInvocation", inv(0)))
		p.HandleHook(req(event, at("2026-11-30T10:00:01.000Z"), ids(batchB)))
		p.HandleHook(req(event, at("2026-11-30T10:00:02.000Z")))
		p.HandleHook(req("Stop", at("2026-11-30T10:00:03.000Z"), stop(true)))
		select {
		case <-s.done:
			t.Fatalf("%s without the ID accepted", event)
		case <-time.After(20 * time.Millisecond):
		}
		p.HandleHook(req("PostToolUse", at("2026-11-30T10:00:04.000Z"), ids(batchA)))
		if r := s.wait(t); r.Outcome != localroom.DeliveryAccepted {
			t.Fatalf("outcome = %+v", r)
		}
	}
}

// Review finding 4 (Method "taken by Stop"): only the next PreInvocation accepts.
func TestTakenByStopIsNotAcceptedByOtherEvents(t *testing.T) {
	p := hooksPort(&fakeClock{})
	s := submitAsync(t, p, context.Background(), prompt(batchA), false)
	if got := p.HandleHook(req("Stop", stop(true))); !strings.HasPrefix(got, `{"decision":"continue"`) {
		t.Fatal(got)
	}
	for i, event := range []string{"PostInvocation", "PostToolUse", "SessionStart", "Stop"} {
		opts := []func(*HookRequest){at("2026-11-30T10:00:0" + string(rune('1'+i)) + ".000Z")}
		if event == "Stop" {
			opts = append(opts, stop(false))
		}
		p.HandleHook(req(event, opts...))
	}
	select {
	case <-s.done:
		t.Fatal("accepted by an event other than PreInvocation")
	case <-time.After(20 * time.Millisecond):
	}
	p.HandleHook(req("PreInvocation", at("2026-11-30T10:00:09.000Z"), inv(1)))
	if r := s.wait(t); r.Outcome != localroom.DeliveryAccepted {
		t.Fatalf("outcome = %+v", r)
	}
}

// Hooks served on different connections run at once; a status must be queued
// in the order its observation was applied, so it is queued while the port's
// lock is still held.
func TestStatusIsQueuedUnderThePortLock(t *testing.T) {
	p := hooksPort(&fakeClock{})
	pub := &published{}
	pub.attach(p)
	queued := 0
	p.onEnqueue = func() {
		queued++
		if p.mu.TryLock() {
			p.mu.Unlock()
			t.Error("status queued after the port lock was released")
		}
	}
	p.HandleHook(req("PreInvocation", at("2026-11-30T10:00:01.000Z")))
	p.HandleHook(req("Stop", at("2026-11-30T10:00:02.000Z"), stop(true)))
	if queued != 2 {
		t.Fatalf("queued = %d", queued)
	}
	waitFor(t, "published", func() bool { return len(pub.statuses()) == 2 })
	if got := pub.statuses(); !reflect.DeepEqual(got, []string{"busy", "idle"}) {
		t.Fatalf("status = %v", got)
	}
}
