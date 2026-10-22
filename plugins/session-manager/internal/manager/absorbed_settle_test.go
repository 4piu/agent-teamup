package manager

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claude"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/history"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/turnlog"
)

// scanningFinder answers by native key, counts its scans, and can hold a scan open.
type scanningFinder struct {
	mu      sync.Mutex
	byKey   map[string]turnlog.Finding
	scans   int
	entered chan struct{}
	release chan struct{}
}

func (f *scanningFinder) Find(_ context.Context, turn turnlog.Turn) (turnlog.Finding, error) {
	return f.byKey[turn.NativeKey], nil
}

func (f *scanningFinder) FindMany(_ context.Context, turns []turnlog.Turn) (map[string]turnlog.FindResult, error) {
	f.mu.Lock()
	f.scans++
	f.mu.Unlock()
	if f.entered != nil {
		f.entered <- struct{}{}
		<-f.release
	}
	out := map[string]turnlog.FindResult{}
	for _, turn := range turns {
		out[turn.TurnID] = turnlog.FindResult{Finding: f.byKey[turn.NativeKey]}
	}
	return out, nil
}

func (f *scanningFinder) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.scans
}

var absorbedEnd = turnlog.Terminal{Disposition: turnlog.Unmapped, NativeTerminal: "ended_in_history", At: time.Now()}

func openRecord(t *testing.T, manager *NativeManager, bindingID string) (id, key string) {
	t.Helper()
	input, err := turnlog.NewID("inp")
	if err != nil {
		t.Fatal(err)
	}
	digest, size := turnlog.Digest("wake")
	id, err = manager.store.Submit(authorizedContext(), turnlog.Submission{BindingID: bindingID, NativeSessionID: nativeThread, Trigger: turnlog.TriggerWake,
		NativeInputID: input, NativeKey: input, TextSHA256: digest, TextBytes: size})
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.store.Admit(authorizedContext(), id, "", time.Now()); err != nil {
		t.Fatal(err)
	}
	return id, input
}

// C-4, C-5, C-6: the absorbing turn's end settles the absorbed record within the same call, with one scan; a record
// running in its own turn is left alone.
func TestTurnEndSettlesAbsorbedRecordsOfTheSession(t *testing.T) {
	manager, bindingID := spawnedCodex(t)
	absorbing, _ := openRecord(t, manager, bindingID)
	absorbed, absorbedKey := openRecord(t, manager, bindingID)
	running, runningKey := openRecord(t, manager, bindingID)
	finder := &scanningFinder{byKey: map[string]turnlog.Finding{
		absorbedKey: {Found: true, AbsorbedInto: "u-1", Terminal: &absorbedEnd},
		runningKey:  {Found: true},
	}}
	manager.SetTurnReaders(turnlog.Reconciliation{Finders: map[string]turnlog.Finder{"codex-app-server": finder}})
	recorder := settlingRecorder{Recorder: manager.store, settle: manager.SettleClaudeSession, bindingID: bindingID, nativeSessionID: nativeThread}
	if err := recorder.End(authorizedContext(), absorbing, turnlog.Terminal{Disposition: turnlog.Completed, NativeTerminal: "success", At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if got, _ := manager.store.GetTurn(authorizedContext(), absorbed); got.State != turnlog.StateEnded || got.SteeredInto != "u-1" || got.Disposition != turnlog.Unmapped {
		t.Fatalf("absorbed record = %+v", got)
	}
	if got, _ := manager.store.GetTurn(authorizedContext(), running); got.State != turnlog.StateSubmitted || got.SteeredInto != "" {
		t.Fatalf("a record running in its own turn changed: %+v", got)
	}
	if finder.count() != 1 {
		t.Fatalf("scans = %d", finder.count())
	}
}

type endRecorder struct {
	turnlog.Recorder
	err error
}

func (r endRecorder) End(context.Context, string, turnlog.Terminal) error { return r.err }

// C-7: nothing is scanned for a failed End or a lost connection.
func TestNoSettlementForAFailedEndOrALostConnection(t *testing.T) {
	var calls int
	settle := func(string, string) { calls++ }
	failed := settlingRecorder{Recorder: endRecorder{err: errors.New("store unavailable")}, settle: settle, bindingID: "bnd", nativeSessionID: "s"}
	if err := failed.End(context.Background(), "trn", turnlog.Terminal{Disposition: turnlog.Completed}); err == nil || calls != 0 {
		t.Fatalf("failed end: err=%v calls=%d", err, calls)
	}
	lost := settlingRecorder{Recorder: endRecorder{}, settle: settle, bindingID: "bnd", nativeSessionID: "s"}
	if err := lost.End(context.Background(), "trn", turnlog.Terminal{Disposition: turnlog.ConnectionLost}); err != nil || calls != 0 {
		t.Fatalf("lost connection: err=%v calls=%d", err, calls)
	}
	ok := settlingRecorder{Recorder: endRecorder{}, settle: settle, bindingID: "bnd", nativeSessionID: "s"}
	if err := ok.End(context.Background(), "trn", turnlog.Terminal{Disposition: turnlog.Completed}); err != nil || calls != 1 {
		t.Fatalf("successful end: err=%v calls=%d", err, calls)
	}
}

// C-7: concurrent turn-end callbacks for one session make one pass, plus at most one follow-up for the calls that arrived
// during it.
func TestConcurrentTurnEndsOfOneSessionAreCoalesced(t *testing.T) {
	manager, bindingID := spawnedCodex(t)
	// The spawn started its own background reconcile; let it finish before this test's finder is installed, so only the
	// settle passes under test can scan through it.
	manager.waitBackground()
	_, key := openRecord(t, manager, bindingID)
	finder := &scanningFinder{byKey: map[string]turnlog.Finding{key: {Found: true}}, entered: make(chan struct{}, 8), release: make(chan struct{})}
	manager.SetTurnReaders(turnlog.Reconciliation{Finders: map[string]turnlog.Finder{"codex-app-server": finder}})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); manager.SettleClaudeSession(bindingID, nativeThread) }()
	<-finder.entered // the first pass is scanning
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); manager.SettleClaudeSession(bindingID, nativeThread) }()
	}
	time.Sleep(50 * time.Millisecond) // let the four arrive during the pass
	// Every scan that starts is let go, so a missing coalescing shows as extra scans rather than a hang.
	done := make(chan struct{})
	go func() {
		for {
			select {
			case finder.release <- struct{}{}:
			case <-done:
				return
			}
		}
	}()
	wg.Wait()
	close(done)
	if finder.count() != 2 {
		t.Fatalf("scans = %d, want one pass and one follow-up", finder.count())
	}
}

// The Claude runtime wraps the recorder only when both a recorder and a settler are set.
func TestClaudeRuntimeWrapsTheRecorderOnlyWithASettler(t *testing.T) {
	runtime := &LocalClaudeRuntime{}
	if runtime.recorderFor("bnd", "s") != nil {
		t.Fatal("a runtime without a recorder produced one")
	}
	runtime.SetTurnRecorder(endRecorder{})
	if _, wrapped := runtime.recorderFor("bnd", "s").(settlingRecorder); wrapped {
		t.Fatal("the recorder was wrapped without a settler")
	}
	runtime.SetTurnSettler(func(string, string) {})
	if wrapped, ok := runtime.recorderFor("bnd", "s").(settlingRecorder); !ok || wrapped.bindingID != "bnd" || wrapped.nativeSessionID != "s" {
		t.Fatalf("recorder = %#v", runtime.recorderFor("bnd", "s"))
	}
}

type manyReader struct {
	history.Reader
	found map[string]history.Finding
	scans int
}

func (r *manyReader) FindMany(_ context.Context, _ history.Target, keys []string, _ time.Time) (map[string]history.Finding, error) {
	r.scans++
	out := map[string]history.Finding{}
	for _, key := range keys {
		out[key] = r.found[key]
	}
	return out, nil
}

// The adapter turns a reader's absorbed answer into the turn log's, with the existing unmapped / ended_in_history end for
// Claude, and asks for a whole session in one call of the reader.
func TestReaderFinderPassesAbsorbedFindingsThroughInOneCall(t *testing.T) {
	ended := time.Date(2026, 10, 21, 7, 0, 0, 0, time.UTC)
	reader := &manyReader{found: map[string]history.Finding{
		"k1": {Found: true, Ended: true, EndedAt: &ended, AbsorbedInto: "u-1"},
		"k2": {Found: true, AbsorbedInto: "u-2"},
		"k3": {Found: true, Ended: true, EndedAt: &ended},
	}}
	finder := readerFinder{adapter: claude.AdapterID, reader: reader}
	turns := []turnlog.Turn{{TurnID: "t1", NativeKey: "k1"}, {TurnID: "t2", NativeKey: "k2"}, {TurnID: "t3", NativeKey: "k3"}, {TurnID: "t4"}}
	results, err := finder.FindMany(context.Background(), turns)
	if err != nil || reader.scans != 1 {
		t.Fatalf("scans = %d err = %v", reader.scans, err)
	}
	one := results["t1"].Finding
	if !one.Found || one.AbsorbedInto != "u-1" || one.Terminal == nil || one.Terminal.Disposition != turnlog.Unmapped || one.Terminal.NativeTerminal != "ended_in_history" || !one.Terminal.At.Equal(ended) {
		t.Fatalf("absorbed into an ended turn = %+v", one)
	}
	if two := results["t2"].Finding; !two.Found || two.AbsorbedInto != "u-2" || two.Terminal != nil {
		t.Fatalf("absorbed into a running turn = %+v", two)
	}
	if three := results["t3"].Finding; three.AbsorbedInto != "" || three.Terminal == nil {
		t.Fatalf("a record with its own turn = %+v", three)
	}
	if results["t4"].Err == nil {
		t.Fatal("a record with no native key was answered")
	}
}
