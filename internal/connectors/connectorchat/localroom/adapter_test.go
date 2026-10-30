package localroom

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
)

func TestSetupCancellationDoesNotCancelRoomLifetime(t *testing.T) {
	core := newFakeCore(t)
	useConnect(t, core.connect)
	setup, cancel := context.WithCancel(connectorchat.Passive(context.Background()))
	room, err := NewWithSetup(context.Background(), setup, testOptions())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = room.Close(context.Background()) })
	cancel()
	if _, err := room.Snapshot(context.Background()); err != nil {
		t.Fatalf("setup cancellation retired the room: %v", err)
	}
	probes, ensures, _, _ := core.counts()
	if probes != 0 || ensures != 1 {
		t.Fatalf("setup intent: probes=%d ensures=%d", probes, ensures)
	}
}

func TestSetupAndLifetimeCancellationBothStopInitialAttachment(t *testing.T) {
	for _, cancelWhich := range []string{"setup", "lifetime"} {
		t.Run(cancelWhich, func(t *testing.T) {
			lifetime, cancelLifetime := context.WithCancel(context.Background())
			setup, cancelSetup := context.WithCancel(context.Background())
			defer cancelLifetime()
			defer cancelSetup()
			entered := make(chan struct{})
			useConnect(t, func(ctx context.Context, _ Options) (*http.Client, error) {
				close(entered)
				<-ctx.Done()
				return nil, ctx.Err()
			})
			result := make(chan error, 1)
			go func() {
				_, err := NewWithSetup(lifetime, setup, testOptions())
				result <- err
			}()
			<-entered
			if cancelWhich == "setup" {
				cancelSetup()
			} else {
				cancelLifetime()
			}
			select {
			case err := <-result:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("initial attachment error = %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("initial attachment ignored cancellation")
			}
		})
	}
}

func TestStartWorkerIsPassiveOutsideLocksAndJoinedByClose(t *testing.T) {
	core := newFakeCore(t)
	useConnect(t, core.connect)
	room, err := New(context.Background(), testOptions())
	if err != nil {
		t.Fatal(err)
	}
	entered, cancelled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(func() { unblock(); _ = room.Close(context.Background()) })
	if err := room.StartWorker(func(ctx context.Context) {
		// These take the room mutex; admission must not hold it around us.
		_ = room.Attachment()
		_ = room.SessionGeneration()
		if !connectorchat.IsPassive(ctx) {
			t.Error("adapter worker was not passive")
		}
		close(entered)
		<-ctx.Done()
		close(cancelled)
		<-release
	}); err != nil {
		t.Fatal(err)
	}
	<-entered
	bounded, cancel := context.WithCancel(context.Background())
	cancel()
	if err := room.Close(bounded); !errors.Is(err, context.Canceled) {
		t.Fatalf("Close did not wait for the worker: %v", err)
	}
	<-cancelled
	if err := room.StartWorker(func(context.Context) { t.Error("late worker ran") }); !errors.Is(err, errClosed) {
		t.Fatalf("worker admitted after fence: %v", err)
	}
	unblock()
	if err := room.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestProjectRootIsUsedForEveryDiscoveryAndDormantRead(t *testing.T) {
	root := t.TempDir()
	selected, err := runtimecore.Init(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	options := testOptions()
	options.ProjectRoot, options.ExpectedRoomID = root, selected.Binding.ProjectID
	if err := options.normalize(); err != nil {
		t.Fatal(err)
	}
	oldProbe, oldEnsure := probeRuntime, ensureRuntime
	t.Cleanup(func() { probeRuntime, ensureRuntime = oldProbe, oldEnsure })
	sentinel := errors.New("discovery reached")
	discover := func(ctx context.Context, start string) (runtimecore.Status, error) {
		if start != root {
			t.Errorf("discovery root = %q, want %q", start, root)
		}
		return runtimecore.Status{}, sentinel
	}
	probeRuntime, ensureRuntime = discover, discover
	// The cwd is deliberately not the selected project.
	t.Chdir(t.TempDir())
	for _, ctx := range []context.Context{context.Background(), connectorchat.Passive(context.Background())} {
		if _, err := connect(ctx, options); !errors.Is(err, sentinel) {
			t.Fatalf("expected-room check used cwd instead of ProjectRoot: %v", err)
		}
	}
	room := &Room{options: options}
	for _, interval := range []time.Duration{350 * time.Millisecond, 750 * time.Millisecond} {
		if _, err := runtimecore.SetDormantProbeInterval(context.Background(), root, interval); err != nil {
			t.Fatal(err)
		}
		if got := room.probeInterval(); got != interval {
			t.Fatalf("probe interval = %s, want reread %s", got, interval)
		}
	}
}

func TestInboxIsSelfMemberOnlyAndFollowsCallerIntent(t *testing.T) {
	room := testRoom(&http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.Method != http.MethodGet || request.URL.Path != "/v1/members/mem_test/inbox" ||
			request.Header.Get(connectorchat.IntentHeader) != connectorchat.IntentPassive {
			t.Errorf("summary request: %s %s, intent=%q", request.Method, request.URL.Path, request.Header.Get(connectorchat.IntentHeader))
		}
		return responseWith(http.StatusOK, `{"unseen_total":2,"unseen_urgent":1,"unread_notices":0,"senders":[],"priority_ids":[],"more":false}`), nil
	})})
	state, err := room.Mailbox(connectorchat.Passive(context.Background()), connectorchat.MailboxRequest{})
	if err != nil || state.UnseenTotal != 2 || state.UnseenUrgent != 1 {
		t.Fatalf("state=%+v err=%v", state, err)
	}
	if err := room.StartWorker(nil); err == nil || !strings.Contains(err.Error(), "required") {
		t.Fatalf("nil worker error = %v", err)
	}
}

// RefreshContext follows the caller's intent and records instruction changes
// for this member like an event-driven refresh.
func TestRefreshContextFollowsIntentAndRecordsChanges(t *testing.T) {
	var intents []string
	room := testRoom(&http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.Method != http.MethodGet || request.URL.Path != "/v1/snapshot" {
			t.Errorf("refresh request: %s %s", request.Method, request.URL.Path)
		}
		intents = append(intents, request.Header.Get(connectorchat.IntentHeader))
		return responseWith(http.StatusOK, `{"room_instructions":`+roomPolicyFixtureJSON+`,"through_sequence":3,"members":[],"channels":[],"cohorts":[{"channel_id":"chn_a","member_ids":["mem_test"]}],"instructions":[{"channel_id":"chn_a","revision":2,"text":"new"}]}`), nil
	})})
	for _, ctx := range []context.Context{context.Background(), connectorchat.Passive(context.Background())} {
		if err := room.RefreshContext(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if len(intents) != 2 || intents[0] != connectorchat.IntentUse || intents[1] != connectorchat.IntentPassive {
		t.Fatalf("refresh intents = %v", intents)
	}
	attachment := room.Attachment()
	if len(attachment.ChannelIDs) != 1 || attachment.ChannelIDs[0] != "chn_a" || len(attachment.Instructions) != 1 || attachment.Instructions[0].Text != "new" {
		t.Fatalf("attachment after refresh = %+v", attachment)
	}
	if updates := room.TakeInstructionUpdates(); len(updates) != 1 || updates[0].Revision != 2 {
		t.Fatalf("recorded updates = %+v", updates)
	}
}

// IsCurrentSession is false once the room is closed or on another session.
func TestIsCurrentSession(t *testing.T) {
	room := testRoom(&http.Client{})
	if !room.IsCurrentSession(1) || room.IsCurrentSession(2) {
		t.Fatal("generation check")
	}
	room.Fence()
	if room.IsCurrentSession(1) {
		t.Fatal("a fenced room is still current")
	}
	select {
	case <-room.Fenced():
	default:
		t.Fatal("Fence did not signal Fenced")
	}
}

// A response from an old session that overlaps a reattach never overwrites
// the replacement session's context. (Review regression by Codex.)
func TestRefreshContextRejectsAnOldSessionResponse(t *testing.T) {
	var room *Room
	room = testRoom(&http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		room.mu.Lock()
		room.session.generation++
		room.session.handle = "ses_replacement"
		room.attachment.Instructions = []connectorchat.Instruction{{ChannelID: "chn_a", Revision: 9, Text: "current"}}
		room.mu.Unlock()
		return responseWith(http.StatusOK, `{"room_instructions":`+roomPolicyFixtureJSON+`,"cohorts":[{"channel_id":"chn_a","member_ids":["mem_test"]}],"instructions":[{"channel_id":"chn_a","revision":2,"text":"old"}]}`), nil
	})})
	if err := room.RefreshContext(connectorchat.Passive(context.Background())); !errors.Is(err, errSessionRetired) {
		t.Fatalf("stale response=%v", err)
	}
	if got := room.Attachment().Instructions; len(got) != 1 || got[0].Text != "current" {
		t.Fatalf("an old-session response overwrote the replacement: %+v", got)
	}
	if updates := room.TakeInstructionUpdates(); len(updates) != 0 {
		t.Fatalf("an old response queued updates: %+v", updates)
	}
}

// A response that lands after the room was fenced changes nothing.
// (Review regression by Codex.)
func TestRefreshContextCannotMutateAfterFence(t *testing.T) {
	var room *Room
	room = testRoom(&http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		room.Fence()
		return responseWith(http.StatusOK, `{"room_instructions":`+roomPolicyFixtureJSON+`,"cohorts":[{"channel_id":"chn_a","member_ids":["mem_test"]}],"instructions":[{"channel_id":"chn_a","revision":2,"text":"late"}]}`), nil
	})})
	_ = room.RefreshContext(connectorchat.Passive(context.Background()))
	if updates := room.TakeInstructionUpdates(); len(updates) != 0 {
		t.Fatalf("a response after the fence queued updates: %+v", updates)
	}
}

// The positive control for the generation check: a request that raced a
// session replacement is discarded; the next independent request on the
// replacement is current and applies.
func TestRefreshContextAppliesTheRetryingSessionResponse(t *testing.T) {
	var room *Room
	calls := 0
	room = testRoom(&http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			room.mu.Lock()
			room.session.generation++
			room.session.handle = "ses_replacement"
			room.mu.Unlock()
			return responseWith(http.StatusUnauthorized, `{"error":{"code":"unauthorized"}}`), nil
		}
		if got := request.Header.Get("Authorization"); got != "TeamupSession ses_replacement" {
			t.Errorf("retry used session %q", got)
		}
		return responseWith(http.StatusOK, `{"room_instructions":`+roomPolicyFixtureJSON+`,"cohorts":[{"channel_id":"chn_a","member_ids":["mem_test"]}],"instructions":[{"channel_id":"chn_a","revision":9,"text":"replacement"}]}`), nil
	})})
	if err := room.RefreshContext(context.Background()); !errors.Is(err, errSessionRetired) {
		t.Fatalf("retired response=%v", err)
	}
	if calls != 1 {
		t.Fatal("old request was replayed")
	}
	if err := room.RefreshContext(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := room.Attachment().Instructions
	if calls != 2 || len(got) != 1 || got[0].Text != "replacement" {
		t.Fatalf("the replacement session's response was dropped: calls=%d instructions=%+v", calls, got)
	}
}

// Unread updates are coalesced on arrival, before any adapter reads them.
func TestInstructionUpdatesCoalescePerChannelOnArrival(t *testing.T) {
	room := testRoom(&http.Client{})
	room.mu.Lock()
	room.attachment.Instructions = []connectorchat.Instruction{{ChannelID: "chn_a", Revision: 1, Text: "first"}, {ChannelID: "chn_b", Revision: 1, Text: "b"}}
	for revision := int64(2); revision <= 30; revision++ {
		current := []connectorchat.Instruction{{ChannelID: "chn_a", Revision: revision, Text: "latest"}, {ChannelID: "chn_b", Revision: 1, Text: "b"}}
		room.recordInstructionChangesLocked(current)
		room.attachment.Instructions = current
	}
	if len(room.pendingInstructions) != 1 || room.pendingInstructions[0].Revision != 30 {
		room.mu.Unlock()
		t.Fatalf("29 unread revisions were retained: %+v", room.pendingInstructions)
	}
	room.recordInstructionChangesLocked([]connectorchat.Instruction{{ChannelID: "chn_a", Revision: 30, Text: "latest"}})
	room.attachment.Instructions = []connectorchat.Instruction{{ChannelID: "chn_a", Revision: 30, Text: "latest"}}
	room.recordInstructionChangesLocked(nil)
	room.mu.Unlock()
	updates := room.TakeInstructionUpdates()
	if len(updates) != 2 || updates[0].ChannelID != "chn_a" || !updates[0].Removed || updates[1].ChannelID != "chn_b" || !updates[1].Removed {
		t.Fatalf("unread updates were not one per channel: %+v", updates)
	}
}
