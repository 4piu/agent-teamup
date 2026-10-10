package claude

import (
	"context"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
)

// reattachFixture wraps the router fixture: it records each build's intent and
// can report the server as down for the first downFor builds of a subject.
type reattachFixture struct {
	*routerFixture
	mu      sync.Mutex
	passive []bool
	downFor map[string]int
}

func newReattachRouter(t *testing.T, enrolled ...string) (*Router, *reattachFixture) {
	t.Helper()
	router, base := newRouterFixture(t, enrolled...)
	router.reattachInterval = func() time.Duration { return 5 * time.Millisecond }
	fixture := &reattachFixture{routerFixture: base, downFor: map[string]int{}}
	router.factory = fixture.build
	return router, fixture
}

func (fixture *reattachFixture) build(ctx context.Context, subject string) (Room, error) {
	fixture.mu.Lock()
	fixture.passive = append(fixture.passive, connectorchat.IsPassive(ctx))
	down := fixture.downFor[subject] > 0
	if down {
		fixture.downFor[subject]--
	}
	fixture.mu.Unlock()
	if down {
		fixture.routerFixture.mu.Lock()
		fixture.routerFixture.builds[subject]++
		fixture.routerFixture.mu.Unlock()
		return nil, runtimecore.ErrNotRunning
	}
	return fixture.routerFixture.build(ctx, subject)
}

func (fixture *reattachFixture) intents() []bool {
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	return append([]bool(nil), fixture.passive...)
}

func activeSubject(router *Router) string {
	router.mu.Lock()
	defer router.mu.Unlock()
	if router.active == nil || !router.active.hasRoom() {
		return ""
	}
	return router.active.expectedSubject
}

// startProcess runs the router as the MCP process does, with an idle stdin.
func startProcess(t *testing.T, router *Router) {
	t.Helper()
	input, writer := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); _ = writer.Close() })
	go func() { _ = router.Run(ctx, input, io.Discard) }()
}

func assertAllPassive(t *testing.T, fixture *reattachFixture) {
	t.Helper()
	for index, passive := range fixture.intents() {
		if !passive {
			t.Fatalf("reattach build %d was a use", index)
		}
	}
}

// The startup conversation's joined member comes back when the MCP process
// starts, with no room call, and the attachment only looks for a running server.
func TestRouterReattachesTheStartupConversationWhenTheProcessStarts(t *testing.T) {
	router, fixture := newReattachRouter(t, testSessionID)
	startProcess(t, router)
	eventually(t, "startup reattach", func() bool { return activeSubject(router) == testSessionID })
	assertAllPassive(t, fixture)
	if fixture.enrollCount() != 0 {
		t.Fatal("reattach joined the conversation")
	}
}

// A conversation Claude switches to is reattached as soon as the SessionStart
// report arrives.
func TestRouterReattachesAfterASwitch(t *testing.T) {
	router, fixture := newReattachRouter(t, routerOtherSession)
	switchTo(t, router, routerOtherSession)
	eventually(t, "switch reattach", func() bool { return activeSubject(router) == routerOtherSession })
	assertAllPassive(t, fixture)
}

// A conversation that never joined is looked up once and refused; the
// reattach neither joins it nor retries.
func TestRouterReattachNeverJoinsAndStopsOnRefusal(t *testing.T) {
	router, fixture := newReattachRouter(t)
	startProcess(t, router)
	eventually(t, "lookup", func() bool { builds, _ := fixture.state(testSessionID); return builds == 1 })
	time.Sleep(50 * time.Millisecond)
	if builds, _ := fixture.state(testSessionID); builds != 1 || fixture.enrollCount() != 0 || activeSubject(router) != "" {
		t.Fatalf("refused reattach: builds=%d enrolls=%d active=%q", builds, fixture.enrollCount(), activeSubject(router))
	}
	router.mu.Lock()
	running := router.reattaching[testSessionID] != nil
	router.mu.Unlock()
	if running {
		t.Fatal("a refused reattach kept running")
	}
	assertAllPassive(t, fixture)
}

// While the server is down the reattach keeps looking, passively, and attaches
// once the server is back.
func TestRouterReattachWaitsForTheServer(t *testing.T) {
	router, fixture := newReattachRouter(t, testSessionID)
	fixture.mu.Lock()
	fixture.downFor[testSessionID] = 3
	fixture.mu.Unlock()
	startProcess(t, router)
	eventually(t, "reattach after the server returns", func() bool { return activeSubject(router) == testSessionID })
	if builds, _ := fixture.state(testSessionID); builds != 4 {
		t.Fatalf("builds = %d, want 3 refused + 1", builds)
	}
	assertAllPassive(t, fixture)
}

// A reattach for a conversation Claude has switched away from stops; it never
// brings the old member back.
func TestRouterReattachStopsWhenTheConversationChanges(t *testing.T) {
	router, fixture := newReattachRouter(t, testSessionID)
	fixture.mu.Lock()
	fixture.downFor[testSessionID] = 1 << 30
	fixture.mu.Unlock()
	startProcess(t, router)
	eventually(t, "a waiting reattach", func() bool { builds, _ := fixture.state(testSessionID); return builds >= 2 })
	switchTo(t, router, routerOtherSession)
	time.Sleep(30 * time.Millisecond)
	before, _ := fixture.state(testSessionID)
	time.Sleep(50 * time.Millisecond)
	if after, _ := fixture.state(testSessionID); after != before {
		t.Fatalf("switched-away reattach kept looking: %d -> %d", before, after)
	}
	if activeSubject(router) == testSessionID {
		t.Fatal("switched-away conversation came back")
	}
}

// Close stops a reattach that is waiting for the server.
func TestRouterCloseStopsAWaitingReattach(t *testing.T) {
	router, fixture := newReattachRouter(t, testSessionID)
	fixture.mu.Lock()
	fixture.downFor[testSessionID] = 1 << 30
	fixture.mu.Unlock()
	router.reattach(testSessionID)
	eventually(t, "a waiting reattach", func() bool { builds, _ := fixture.state(testSessionID); return builds >= 2 })
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := router.Close(ctx); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("close = %v", err)
	}
}

// An activation that arrives exactly as the previous loop ends is not lost:
// switching away ends A's loop, and switching straight back to A at that
// moment reattaches A.
func TestRouterReattachIsNotLostWhenTheConversationReturnsAsItsLoopEnds(t *testing.T) {
	router, fixture := newReattachRouter(t, testSessionID, routerOtherSession)
	fixture.mu.Lock()
	fixture.downFor[testSessionID] = 1 << 30
	fixture.mu.Unlock()
	var once sync.Once
	switchedBack := make(chan struct{})
	router.reattachEnded = func(subject string) {
		if subject != testSessionID {
			return
		}
		once.Do(func() {
			fixture.mu.Lock()
			fixture.downFor[testSessionID] = 0
			fixture.mu.Unlock()
			if _, _, err := router.sessionCheck(context.Background(), nil, sessionCheckInput{NativeSubject: testSessionID}); err != nil {
				t.Errorf("switch back: %v", err)
			}
			close(switchedBack)
		})
	}
	router.reattach(testSessionID)
	eventually(t, "a waiting reattach", func() bool { builds, _ := fixture.state(testSessionID); return builds >= 2 })
	switchTo(t, router, routerOtherSession)
	waitReattachSettled(t, router, switchedBack)
}

// pendingRefusal is a not_enrolled refusal whose classification blocks once,
// so a test can activate the conversation again while the old attempt's
// refusal is still being decided.
type pendingRefusal struct {
	calls            atomic.Int32
	entered, release chan struct{}
}

func (refusal *pendingRefusal) Error() string { return "old attachment refused" }

func (refusal *pendingRefusal) Is(target error) bool {
	if target != localroom.ErrNotEnrolled {
		return false
	}
	if refusal.calls.Add(1) == 2 {
		close(refusal.entered)
		<-refusal.release
	}
	return true
}

// An activation that arrives while an old attempt's refusal is still being
// decided outranks that refusal: the loop retries with the current connector
// instead of ending. (Review regression by Codex.)
func TestRouterReattachActivationOutranksAnOldRefusal(t *testing.T) {
	router, fixture := newReattachRouter(t, testSessionID, routerOtherSession)
	refusal := &pendingRefusal{entered: make(chan struct{}), release: make(chan struct{})}
	var released sync.Once
	t.Cleanup(func() { released.Do(func() { close(refusal.release) }) })
	var first atomic.Bool
	router.factory = func(ctx context.Context, subject string) (Room, error) {
		if subject == testSessionID && first.CompareAndSwap(false, true) {
			return nil, refusal
		}
		return fixture.build(ctx, subject)
	}
	router.reattach(testSessionID)
	select {
	case <-refusal.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the old refusal was never classified")
	}
	switchTo(t, router, routerOtherSession)
	switchTo(t, router, testSessionID)
	released.Do(func() { close(refusal.release) })
	eventually(t, "the old loop ended", func() bool {
		router.mu.Lock()
		defer router.mu.Unlock()
		return router.reattaching[testSessionID] == nil
	})
	if activeSubject(router) != testSessionID {
		t.Fatalf("the switch back was discarded with the old refusal; active=%q", activeSubject(router))
	}
}

// An activation that arrives after an attempt attached, but before the loop
// ends, makes the loop run again: the attachment it made was retired by the
// switch, and the conversation must not stay offline.
func TestRouterReattachRerunsAfterASuccessThatASwitchRetired(t *testing.T) {
	router, _ := newReattachRouter(t, testSessionID, routerOtherSession)
	var once sync.Once
	switched := make(chan struct{})
	router.reattachAttached = func(subject string) {
		if subject != testSessionID {
			return
		}
		once.Do(func() {
			for _, next := range []string{routerOtherSession, testSessionID} {
				if _, _, err := router.sessionCheck(context.Background(), nil, sessionCheckInput{NativeSubject: next}); err != nil {
					t.Errorf("switch to %s: %v", next, err)
				}
			}
			close(switched)
		})
	}
	router.reattach(testSessionID)
	waitReattachSettled(t, router, switched)
}

// waitReattachSettled waits for the test's switch-back to have happened, then
// for every reattach loop to end, and only then checks that A is attached:
// the initial attachment, made before the switch, cannot satisfy it.
func waitReattachSettled(t *testing.T, router *Router, switched <-chan struct{}) {
	t.Helper()
	select {
	case <-switched:
	case <-time.After(5 * time.Second):
		t.Fatal("the switch back never happened")
	}
	eventually(t, "every reattach loop ended", func() bool {
		router.mu.Lock()
		defer router.mu.Unlock()
		return len(router.reattaching) == 0
	})
	if activeSubject(router) != testSessionID {
		t.Fatalf("A is not attached after the switch back; active=%q", activeSubject(router))
	}
}
