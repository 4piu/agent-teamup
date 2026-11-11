package codex

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/settings"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const secondRouterThread = "223e4567-e89b-12d3-a456-426614174000"

func routerReceipt(t *testing.T, result *mcp.CallToolResult) map[string]any {
	t.Helper()
	text := codexMailboxText(t, result)
	if strings.HasPrefix(text, "[oversized result:") {
		_, text, _ = strings.Cut(text, "\n")
	}
	line, _, _ := strings.Cut(text, "\n")
	var body map[string]any
	if err := json.Unmarshal([]byte(line), &body); err != nil {
		t.Fatal(err)
	}
	return body
}

func codexRouterMember(subject string) string {
	sum := sha256.Sum256([]byte(subject))
	id, err := identity.GenerateFrom("mem", bytes.NewReader(sum[:]))
	if err != nil {
		panic(err)
	}
	return id
}

type routerTestRoom struct {
	fakeRoom
	fenced       chan struct{}
	fenceOnce    sync.Once
	pushMu       sync.Mutex
	pushes       int
	pushStarted  chan struct{}
	closeEntered chan struct{}
	closeRelease chan struct{}
	closeErr     error
	sendEntered  chan struct{}
	sendRelease  chan struct{}
	sendErr      error
	terminal     error
}

func newRouterTestRoom(subject string) *routerTestRoom {
	return &routerTestRoom{fakeRoom: fakeRoom{attachment: Attachment{AuthorityEpoch: 1, NativeSubject: subject, MemberID: codexRouterMember(subject)}}, fenced: make(chan struct{}), pushStarted: make(chan struct{}, 1)}
}
func (room *routerTestRoom) startPush() error {
	room.pushMu.Lock()
	defer room.pushMu.Unlock()
	select {
	case <-room.fenced:
		return errLocalRoomClosed
	default:
	}
	room.pushes++
	select {
	case room.pushStarted <- struct{}{}:
	default:
	}
	return nil
}

func TestRouterSlowHandoffUsesItsOwnBound(t *testing.T) {
	a, b := newRouterTestRoom(testThreadID), newRouterTestRoom(secondRouterThread)
	a.closeEntered, a.closeRelease = make(chan struct{}, 1), make(chan struct{})
	router := newBYOCRouter(context.Background(), nil, func(_ context.Context, _ context.Context, subject string) (pushRoom, error) {
		if subject == testThreadID {
			return a, nil
		}
		return b, nil
	}, nil)
	routerTestCleanup(t, router)
	t.Cleanup(func() {
		select {
		case <-a.closeRelease:
		default:
			close(a.closeRelease)
		}
	})
	if _, _, err := router.status(context.Background(), routerRequest(testThreadID), statusInput{}); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		value, _, err := router.status(context.Background(), routerRequest(secondRouterThread), statusInput{})
		if err == nil && routerReceipt(t, value)["push"] != true {
			err = fmt.Errorf("normal slow handoff fell back: %+v", value)
		}
		done <- err
	}()
	routerAwait(t, a.closeEntered)
	select {
	case err := <-done:
		t.Fatalf("selection grace incorrectly ended retirement wait: %v", err)
	case <-time.After(2 * codexSelectionGrace):
	}
	close(a.closeRelease)
	if err := routerAwait(t, done); err != nil {
		t.Fatal(err)
	}
	if b.pushCount() != 1 {
		t.Fatal("B has no push after normal slow handoff")
	}
}

func TestRouterPromotesPullOnlyCallerWithoutAnotherCall(t *testing.T) {
	const unjoined = "323e4567-e89b-12d3-a456-426614174000"
	a, b, promoted := newRouterTestRoom(testThreadID), newRouterTestRoom(secondRouterThread), newRouterTestRoom(secondRouterThread)
	a.closeRelease = make(chan struct{})
	factoryCalls := 0 // B's gate serializes its foreground and promotion factories
	var passiveCalls []bool
	router := newBYOCRouter(context.Background(), nil, func(setup context.Context, _ context.Context, subject string) (pushRoom, error) {
		if subject == unjoined {
			return nil, localroom.ErrNotEnrolled
		}
		if subject == testThreadID {
			return a, nil
		}
		passiveCalls = append(passiveCalls, connectorchat.IsPassive(setup))
		factoryCalls++
		if factoryCalls == 1 {
			return b, nil
		}
		return promoted, nil
	}, nil)
	router.handoffWait = 2 * codexSelectionGrace
	routerTestCleanup(t, router)
	t.Cleanup(func() {
		select {
		case <-a.closeRelease:
		default:
			close(a.closeRelease)
		}
	})
	if _, _, err := router.status(context.Background(), routerRequest(testThreadID), statusInput{}); err != nil {
		t.Fatal(err)
	}
	value, _, err := router.send(context.Background(), routerRequest(secondRouterThread), sendRequest{IdempotencyKey: "one-b-send", ChannelID: "chn", RecipientMemberIDs: []string{"mem"}, Text: "one call"})
	if err != nil || routerReceipt(t, value)["push"] != false || b.closed != 1 || b.pushCount() != 0 {
		t.Fatalf("foreground fallback: %+v, %v", value, err)
	}
	router.mu.Lock()
	pending := router.promotion
	router.mu.Unlock()
	if pending == nil {
		t.Fatal("no pending handoff for the latest enrolled caller")
	}
	if _, _, err := router.status(context.Background(), routerRequest(unjoined), statusInput{}); !errors.Is(err, localroom.ErrNotEnrolled) || pending.ctx.Err() != nil {
		t.Fatalf("unenrolled caller displaced pending B: %v", err)
	}
	select {
	case <-promoted.pushStarted:
		t.Fatal("promotion started a pump before the previous retirement settled")
	case <-time.After(2 * codexSelectionGrace):
	}
	close(a.closeRelease)
	// No further B call, or replay of its send, occurs after this release.
	routerAwait(t, promoted.pushStarted)
	routerAwait(t, pending.result.done)
	router.mu.Lock()
	active := router.active
	router.mu.Unlock()
	if active == nil || active.room != promoted || factoryCalls != 2 || promoted.pushCount() != 1 {
		t.Fatal("single fresh promotion did not become B's push attachment")
	}
	if promoted.sendCalls != 0 || b.sendCalls != 1 {
		t.Fatal("promotion repeated the committed foreground effect")
	}
	// S1: the foreground call is a use; the promotion only probes.
	if len(passiveCalls) != 2 || passiveCalls[0] || !passiveCalls[1] {
		t.Fatalf("factory intents (passive?) = %v, want [false true]", passiveCalls)
	}
}

func TestRouterNewerCallerAndCloseCancelPendingPromotion(t *testing.T) {
	for _, mode := range []string{"newer", "close"} {
		t.Run(mode, func(t *testing.T) {
			const cID = "323e4567-e89b-12d3-a456-426614174000"
			a, b, c, promotedC := newRouterTestRoom(testThreadID), newRouterTestRoom(secondRouterThread), newRouterTestRoom(cID), newRouterTestRoom(cID)
			a.closeRelease = make(chan struct{})
			var factoryMu sync.Mutex
			calls := map[string]int{}
			router := newBYOCRouter(context.Background(), nil, func(_ context.Context, _ context.Context, subject string) (pushRoom, error) {
				factoryMu.Lock()
				defer factoryMu.Unlock()
				calls[subject]++
				switch subject {
				case testThreadID:
					return a, nil
				case secondRouterThread:
					return b, nil
				default:
					if calls[subject] == 1 {
						return c, nil
					}
					return promotedC, nil
				}
			}, nil)
			router.handoffWait = 2 * codexSelectionGrace
			routerTestCleanup(t, router)
			t.Cleanup(func() {
				select {
				case <-a.closeRelease:
				default:
					close(a.closeRelease)
				}
			})
			if _, _, err := router.status(context.Background(), routerRequest(testThreadID), statusInput{}); err != nil {
				t.Fatal(err)
			}
			if _, _, err := router.status(context.Background(), routerRequest(secondRouterThread), statusInput{}); err != nil {
				t.Fatal(err)
			}
			router.mu.Lock()
			pending := router.promotion
			router.mu.Unlock()
			if pending == nil {
				t.Fatal("B promotion missing")
			}
			if mode == "newer" {
				if _, _, err := router.status(context.Background(), routerRequest(cID), statusInput{}); err != nil {
					t.Fatal(err)
				}
			} else {
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
				defer cancel()
				if err := router.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("Close forgot A's unfinished retirement: %v", err)
				}
			}
			routerAwait(t, pending.ctx.Done())
			routerAwait(t, pending.result.done)
			close(a.closeRelease)
			if mode == "newer" {
				routerAwait(t, promotedC.pushStarted)
			}
			if err := router.Close(context.Background()); err != nil {
				t.Fatal(err)
			}
			factoryMu.Lock()
			bCalls := calls[secondRouterThread]
			factoryMu.Unlock()
			if bCalls != 1 || b.pushCount() != 0 {
				t.Fatal("cancelled B promotion ran or pushed")
			}
		})
	}
}

func TestRouterPromotionFailureIsOnceOnlyAndStableAtClose(t *testing.T) {
	a, b := newRouterTestRoom(testThreadID), newRouterTestRoom(secondRouterThread)
	a.closeRelease = make(chan struct{})
	factoryCalls := 0
	router := newBYOCRouter(context.Background(), nil, func(_ context.Context, _ context.Context, subject string) (pushRoom, error) {
		if subject == testThreadID {
			return a, nil
		}
		factoryCalls++
		if factoryCalls == 1 {
			return b, nil
		}
		return nil, errors.New("promotion setup unavailable")
	}, nil)
	router.handoffWait = 2 * codexSelectionGrace
	routerTestCleanup(t, router)
	t.Cleanup(func() {
		select {
		case <-a.closeRelease:
		default:
			close(a.closeRelease)
		}
	})
	if _, _, err := router.status(context.Background(), routerRequest(testThreadID), statusInput{}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := router.status(context.Background(), routerRequest(secondRouterThread), statusInput{}); err != nil {
		t.Fatal(err)
	}
	router.mu.Lock()
	pending := router.promotion
	router.mu.Unlock()
	if pending == nil {
		t.Fatal("B promotion missing")
	}
	close(a.closeRelease)
	routerAwait(t, pending.result.done)
	if factoryCalls != 2 || pending.result.err == nil || !strings.Contains(pending.result.err.Error(), "promotion setup unavailable") {
		t.Fatalf("promotion failure not retained: calls=%d err=%v", factoryCalls, pending.result.err)
	}
	for i := range 2 {
		if got := router.cleanupOutcome(); (i == 0) != (got != nil) {
			t.Fatalf("promotion diagnostic iteration %d: %v", i, got)
		}
		if err := router.Close(context.Background()); err == nil || !strings.Contains(err.Error(), "promotion setup unavailable") {
			t.Fatalf("Close lost promotion outcome: %v", err)
		}
	}
}

func TestRouterPromotionSetupCancellationDeletesLateRoomWithoutPush(t *testing.T) {
	for _, mode := range []string{"newer", "close"} {
		t.Run(mode, func(t *testing.T) {
			const cID = "323e4567-e89b-12d3-a456-426614174000"
			a, b, late, c := newRouterTestRoom(testThreadID), newRouterTestRoom(secondRouterThread), newRouterTestRoom(secondRouterThread), newRouterTestRoom(cID)
			a.closeRelease = make(chan struct{})
			setupEntered, setupCancelled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
			bCalls := 0
			router := newBYOCRouter(context.Background(), nil, func(setup context.Context, _ context.Context, subject string) (pushRoom, error) {
				if subject == testThreadID {
					return a, nil
				}
				if subject == cID {
					return c, nil
				}
				bCalls++
				if bCalls == 1 {
					return b, nil
				}
				close(setupEntered)
				select {
				case <-setup.Done():
					close(setupCancelled)
				case <-release: // fixture cleanup also drains cancellation mutants
				}
				return late, nil // a known late handle must still be closed once
			}, nil)
			router.handoffWait = 2 * codexSelectionGrace
			routerTestCleanup(t, router)
			t.Cleanup(func() {
				close(release)
				select {
				case <-a.closeRelease:
				default:
					close(a.closeRelease)
				}
			})
			if _, _, err := router.status(context.Background(), routerRequest(testThreadID), statusInput{}); err != nil {
				t.Fatal(err)
			}
			if _, _, err := router.status(context.Background(), routerRequest(secondRouterThread), statusInput{}); err != nil {
				t.Fatal(err)
			}
			router.mu.Lock()
			pending := router.promotion
			router.mu.Unlock()
			if pending == nil {
				t.Fatal("B promotion missing")
			}
			close(a.closeRelease)
			routerAwait(t, setupEntered)
			done := make(chan error, 1)
			go func() {
				if mode == "newer" {
					_, _, err := router.status(context.Background(), routerRequest(cID), statusInput{})
					done <- err
				} else {
					ctx, cancel := context.WithTimeout(context.Background(), time.Second)
					defer cancel()
					done <- router.Close(ctx)
				}
			}()
			routerAwait(t, setupCancelled)
			if err := routerAwait(t, done); err != nil {
				t.Fatal(err)
			}
			routerAwait(t, pending.result.done)
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if err := router.Close(ctx); err != nil {
				t.Fatal(err)
			}
			if late.pushCount() != 0 || late.closed != 1 || pending.result.err != nil {
				t.Fatalf("cancelled late promotion room: pushes=%d closes=%d result=%v", late.pushCount(), late.closed, pending.result.err)
			}
		})
	}
}

func TestRouterPromotionCannotChangeItsCapturedIdentity(t *testing.T) {
	for _, mismatch := range []string{"subject", "member"} {
		t.Run(mismatch, func(t *testing.T) {
			a, b, wrong := newRouterTestRoom(testThreadID), newRouterTestRoom(secondRouterThread), newRouterTestRoom(secondRouterThread)
			a.closeRelease = make(chan struct{})
			if mismatch == "subject" {
				wrong.attachment.NativeSubject = testThreadID
			} else {
				wrong.attachment.MemberID = "mem_other"
			}
			bCalls := 0
			router := newBYOCRouter(context.Background(), nil, func(_ context.Context, _ context.Context, subject string) (pushRoom, error) {
				if subject == testThreadID {
					return a, nil
				}
				bCalls++
				if bCalls == 1 {
					return b, nil
				}
				return wrong, nil
			}, nil)
			router.handoffWait = 2 * codexSelectionGrace
			routerTestCleanup(t, router)
			t.Cleanup(func() {
				select {
				case <-a.closeRelease:
				default:
					close(a.closeRelease)
				}
			})
			if _, _, err := router.status(context.Background(), routerRequest(testThreadID), statusInput{}); err != nil {
				t.Fatal(err)
			}
			if _, _, err := router.status(context.Background(), routerRequest(secondRouterThread), statusInput{}); err != nil {
				t.Fatal(err)
			}
			router.mu.Lock()
			pending := router.promotion
			router.mu.Unlock()
			if pending == nil {
				t.Fatal("B promotion missing")
			}
			close(a.closeRelease)
			routerAwait(t, pending.result.done)
			if err := router.Close(context.Background()); err == nil || !strings.Contains(err.Error(), "identity changed") {
				t.Fatalf("promotion identity error lost: %v", err)
			}
			if wrong.pushCount() != 0 || wrong.closed != 1 || router.active != nil {
				t.Fatal("promotion installed a different identity or leaked its room")
			}
		})
	}
}
func (room *routerTestRoom) pushCount() int {
	room.pushMu.Lock()
	defer room.pushMu.Unlock()
	return room.pushes
}
func (room *routerTestRoom) Fenced() <-chan struct{} { return room.fenced }
func (room *routerTestRoom) TerminalCause() error    { return room.terminal }
func (room *routerTestRoom) Close(ctx context.Context) error {
	room.fenceOnce.Do(func() { close(room.fenced) })
	if room.closeEntered != nil {
		select {
		case room.closeEntered <- struct{}{}:
		default:
		}
	}
	if room.closeRelease != nil {
		<-room.closeRelease
	}
	_ = room.fakeRoom.Close(ctx)
	return room.closeErr
}
func (room *routerTestRoom) send(ctx context.Context, input sendRequest) (map[string]any, error) {
	if room.sendEntered != nil {
		room.sendEntered <- struct{}{}
	}
	if room.sendRelease != nil {
		<-room.sendRelease
	} // deliberately ignores cancellation
	if room.sendErr != nil {
		return nil, room.sendErr
	}
	return room.fakeRoom.send(ctx, input)
}

func routerRequest(subject string) *mcp.CallToolRequest {
	return &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Meta: mcp.Meta{threadIDMetaKey: subject}}}
}
func routerAwait[T any](t *testing.T, channel <-chan T) T {
	t.Helper()
	select {
	case value := <-channel:
		return value
	case <-time.After(5 * time.Second):
		t.Fatal("bounded wait did not finish")
		var zero T
		return zero
	}
}
func routerTestCleanup(t *testing.T, router *byocRouter) {
	t.Helper()
	if router.settings == nil {
		router.settings = func(context.Context) (settings.Settings, error) { return settings.Defaults(), nil }
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := router.Close(ctx); errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("fixture cleanup did not drain: %v", err)
		}
	})
}
func connectRouterMCP(t *testing.T, router *byocRouter) *mcp.ClientSession {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	a, b := mcp.NewInMemoryTransports()
	server, err := router.NewServer().Connect(ctx, a, nil)
	if err != nil {
		t.Fatal(err)
	}
	client, err := mcp.NewClient(&mcp.Implementation{Name: "router-test", Version: "1"}, nil).Connect(ctx, b, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close(); server.Close(); cancel() })
	return client
}

func TestRouterHookIsPresentationOnlyAndJoinIsExplicit(t *testing.T) {
	room := newRouterTestRoom(testThreadID)
	initial := []Instruction{{ChannelID: codexMailboxChannel, Text: "precise", Revision: 1}}
	room.attachment.Instructions, room.updates = initial, initial
	factories, joins := 0, 0
	enrolled := false
	router := newBYOCRouter(context.Background(), nil, func(context.Context, context.Context, string) (pushRoom, error) {
		factories++
		if !enrolled {
			return nil, localroom.ErrNotEnrolled
		}
		return room, nil
	}, func(context.Context, string, string) (localroom.JoinResult, error) {
		joins++
		enrolled = true
		return localroom.JoinResult{AuthorityEpoch: 1, Outcome: localroom.JoinEnrolled, MemberID: room.attachment.MemberID, EnrollmentRevision: 1, RoomInstructions: codexTestPolicy(1, "initial room policy")}, nil
	})
	routerTestCleanup(t, router)
	client := connectRouterMCP(t, router)
	call := func(name string, args map[string]any) *mcp.CallToolResult {
		result, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Meta: mcp.Meta{threadIDMetaKey: testThreadID}, Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	// The hook looks the unjoined thread up once and neither enrolls nor
	// attaches it.
	hook := call("attach", map[string]any{"native_subject": testThreadID, "source": "startup"})
	if hook.IsError || factories != 1 || joins != 0 || router.active != nil {
		t.Fatalf("hook attached/enrolled: %+v factories=%d joins=%d", hook, factories, joins)
	}
	value, ok := hook.StructuredContent.(map[string]any)
	if !ok {
		t.Fatalf("hook output=%T", hook.StructuredContent)
	}
	specific, ok := value["hookSpecificOutput"].(map[string]any)
	if !ok || specific["hookEventName"] != "SessionStart" || specific["additionalContext"] == "" || len(value) != 1 {
		t.Fatalf("not native SessionStart JSON: %+v", value)
	}
	if result := call("status", map[string]any{}); !result.IsError || !strings.Contains(result.Content[0].(*mcp.TextContent).Text, "call join") || joins != 0 {
		t.Fatalf("unenrolled=%+v joins=%d", result, joins)
	}
	if result := call("join", map[string]any{"idempotency_key": "join-1"}); result.IsError {
		t.Fatalf("join: %+v", result)
	}
	result := call("send", map[string]any{"idempotency_key": "send-1", "channel_id": "chn_global", "recipient_member_ids": []string{"mem_other"}, "text": "hello"})
	if result.IsError || !reflect.DeepEqual(instructionUpdates(t, result), initial) {
		t.Fatalf("first send=%+v", result)
	}
	if updates := instructionUpdates(t, call("status", map[string]any{})); len(updates) != 0 {
		t.Fatalf("repeated instructions=%+v", updates)
	}
	if joins != 1 || room.pushCount() != 1 {
		t.Fatalf("joins=%d pushes=%d", joins, room.pushCount())
	}
}

func TestRouterUnenrolledAndInvalidCallsCannotDisplacePush(t *testing.T) {
	a := newRouterTestRoom(testThreadID)
	created, enrolls := 0, 0
	router := newBYOCRouter(context.Background(), func(subject string) error {
		if subject == "323e4567-e89b-12d3-a456-426614174000" {
			return errors.New("subagent")
		}
		return nil
	}, func(_ context.Context, _ context.Context, subject string) (pushRoom, error) {
		created++
		if subject != testThreadID {
			return nil, localroom.ErrNotEnrolled
		}
		return a, nil
	}, func(context.Context, string, string) (localroom.JoinResult, error) {
		enrolls++
		return localroom.JoinResult{}, errors.New("unexpected")
	})
	routerTestCleanup(t, router)
	if _, _, err := router.status(context.Background(), routerRequest(testThreadID), statusInput{}); err != nil {
		t.Fatal(err)
	}
	for _, run := range []func() error{
		func() error {
			_, _, err := router.status(context.Background(), routerRequest(secondRouterThread), statusInput{})
			return err
		},
		func() error {
			_, _, err := router.send(context.Background(), routerRequest(secondRouterThread), sendRequest{})
			return err
		},
		func() error {
			mismatch := testThreadID
			_, _, err := router.join(context.Background(), routerRequest(secondRouterThread), connectorchat.JoinRequest{IdempotencyKey: "join", SessionID: &mismatch})
			return err
		},
		func() error {
			_, _, err := router.status(context.Background(), routerRequest("323e4567-e89b-12d3-a456-426614174000"), statusInput{})
			return err
		},
		func() error {
			_, _, err := router.status(context.Background(), &mcp.CallToolRequest{}, statusInput{})
			return err
		},
	} {
		if err := run(); err == nil {
			t.Fatal("invalid/unjoined call succeeded")
		}
	}
	if router.active == nil || router.active.room != a || a.pushCount() != 1 || created != 2 || enrolls != 0 {
		t.Fatalf("unjoined/invalid call changed push: active=%+v created=%d enrolls=%d", router.active, created, enrolls)
	}
}

func TestRouterRetirementSettlesCleanupAndAllowsPushAfterFailure(t *testing.T) {
	a, b := newRouterTestRoom(testThreadID), newRouterTestRoom(secondRouterThread)
	a.closeEntered, a.closeRelease = make(chan struct{}, 1), make(chan struct{})
	a.closeErr = errors.New("delete unavailable")
	prepared := make(chan struct{}, 1)
	router := newBYOCRouter(context.Background(), nil, func(_ context.Context, _ context.Context, subject string) (pushRoom, error) {
		if subject == testThreadID {
			return a, nil
		}
		prepared <- struct{}{}
		return b, nil
	}, nil)
	routerTestCleanup(t, router)
	t.Cleanup(func() {
		select {
		case <-a.closeRelease:
		default:
			close(a.closeRelease)
		}
	})
	if _, _, err := router.status(context.Background(), routerRequest(testThreadID), statusInput{}); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		_, _, err := router.status(context.Background(), routerRequest(secondRouterThread), statusInput{})
		result <- err
	}()
	routerAwait(t, prepared)
	routerAwait(t, a.closeEntered)
	if err := routerAwait(t, result); err != nil {
		t.Fatalf("prepared pull-only B failed: %v", err)
	}
	if b.pushCount() != 0 {
		t.Fatal("B pushed before A cleanup completed")
	}
	short, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if err := router.Close(short); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Close did not report pending cleanup: %v", err)
	}
	close(a.closeRelease)
	for range 2 {
		if err := router.Close(context.Background()); err == nil || !strings.Contains(err.Error(), "delete unavailable") {
			t.Fatalf("cleanup error not retained: %v", err)
		}
	}
}

func TestRouterCompletedCleanupFailureDoesNotGateNewPush(t *testing.T) {
	a, b := newRouterTestRoom(testThreadID), newRouterTestRoom(secondRouterThread)
	a.closeErr = errors.New("retained cleanup failure")
	router := newBYOCRouter(context.Background(), nil, func(_ context.Context, _ context.Context, subject string) (pushRoom, error) {
		if subject == testThreadID {
			return a, nil
		}
		return b, nil
	}, nil)
	routerTestCleanup(t, router)
	if _, _, err := router.status(context.Background(), routerRequest(testThreadID), statusInput{}); err != nil {
		t.Fatal(err)
	}
	value, _, err := router.status(context.Background(), routerRequest(secondRouterThread), statusInput{})
	if err != nil {
		t.Fatalf("completed failed cleanup blocked B: %v", err)
	}
	if diagnostic, _ := routerReceipt(t, value)["attachment_cleanup"].(string); !strings.Contains(diagnostic, "retained cleanup failure") {
		t.Fatalf("completed cleanup failure not reported alongside success: %+v", value)
	}
	if b.pushCount() != 1 {
		t.Fatal("B pump not started")
	}
	for range 2 {
		later, _, err := router.status(context.Background(), routerRequest(secondRouterThread), statusInput{})
		if err != nil || routerReceipt(t, later)["attachment_cleanup"] != nil {
			t.Fatalf("cleanup repeated on ordinary result: %+v, %v", later, err)
		}
	}
	router.enroll = func(context.Context, string, string) (localroom.JoinResult, error) {
		return localroom.JoinResult{AuthorityEpoch: 1, Outcome: localroom.JoinEnrolled, MemberID: b.Attachment().MemberID, RoomInstructions: codexTestPolicy(1, "initial room policy")}, nil
	}
	_, joined, err := router.join(context.Background(), routerRequest(secondRouterThread), connectorchat.JoinRequest{IdempotencyKey: "repeat"})
	if err != nil || joined.AttachmentCleanup != "" {
		t.Fatalf("cleanup repeated on join: %+v, %v", joined, err)
	}
	for range 2 {
		if err := router.Close(context.Background()); err == nil || !strings.Contains(err.Error(), "retained cleanup failure") {
			t.Fatalf("cleanup not retained: %v", err)
		}
	}
}

func TestRouterDelayedCleanupIsReportedOnceByJoin(t *testing.T) {
	a, b, b2 := newRouterTestRoom(testThreadID), newRouterTestRoom(secondRouterThread), newRouterTestRoom(secondRouterThread)
	a.closeRelease = make(chan struct{})
	a.closeErr = errors.New("delayed delete failure")
	bCalls := 0
	router := newBYOCRouter(context.Background(), nil, func(_ context.Context, _ context.Context, subject string) (pushRoom, error) {
		if subject == testThreadID {
			return a, nil
		}
		bCalls++
		if bCalls == 1 {
			return b, nil
		}
		return b2, nil
	}, func(context.Context, string, string) (localroom.JoinResult, error) {
		return localroom.JoinResult{AuthorityEpoch: 1, Outcome: localroom.JoinEnrolled, MemberID: b.Attachment().MemberID, RoomInstructions: codexTestPolicy(1, "initial room policy")}, nil
	})
	routerTestCleanup(t, router)
	t.Cleanup(func() {
		select {
		case <-a.closeRelease:
		default:
			close(a.closeRelease)
		}
	})
	if _, _, err := router.status(context.Background(), routerRequest(testThreadID), statusInput{}); err != nil {
		t.Fatal(err)
	}
	before, _, err := router.status(context.Background(), routerRequest(secondRouterThread), statusInput{})
	if err != nil || routerReceipt(t, before)["attachment_cleanup"] != nil || routerReceipt(t, before)["push"] != false {
		t.Fatalf("unfinished cleanup incorrectly reported or gated ordinary access: %+v, %v", before, err)
	}
	router.mu.Lock()
	record := router.retirements[0]
	router.mu.Unlock()
	close(a.closeRelease)
	routerAwait(t, record.done)
	for i := range 2 {
		_, joined, err := router.join(context.Background(), routerRequest(secondRouterThread), connectorchat.JoinRequest{IdempotencyKey: "ready"})
		if err != nil || joined.Outcome != "joined_ready" || joined.Access != "push" {
			t.Fatalf("join readiness: %+v, %v", joined, err)
		}
		if (i == 0) != strings.Contains(joined.AttachmentCleanup, "delayed delete failure") {
			t.Fatalf("cleanup not presented exactly once: iteration %d: %+v", i, joined)
		}
	}
	after, _, err := router.status(context.Background(), routerRequest(secondRouterThread), statusInput{})
	if err != nil || routerReceipt(t, after)["attachment_cleanup"] != nil {
		t.Fatalf("join consumed cleanup was repeated: %+v, %v", after, err)
	}
	for range 2 {
		if err := router.Close(context.Background()); err == nil || !strings.Contains(err.Error(), "delayed delete failure") {
			t.Fatalf("reported cleanup not retained for Close: %v", err)
		}
	}
}

func TestRouterPullOnlyJoinAndSendKeepTheirOutcomeDespiteCleanupFailure(t *testing.T) {
	a, b, b2 := newRouterTestRoom(testThreadID), newRouterTestRoom(secondRouterThread), newRouterTestRoom(secondRouterThread)
	a.closeRelease = make(chan struct{})
	b.closeErr, b2.closeErr = errors.New("join cleanup failure"), errors.New("send cleanup failure")
	bCalls := 0
	router := newBYOCRouter(context.Background(), nil, func(_ context.Context, _ context.Context, subject string) (pushRoom, error) {
		if subject == testThreadID {
			return a, nil
		}
		bCalls++
		if bCalls == 1 {
			return b, nil
		}
		return b2, nil
	}, func(context.Context, string, string) (localroom.JoinResult, error) {
		return localroom.JoinResult{AuthorityEpoch: 1, Outcome: localroom.JoinEnrolled, MemberID: b.Attachment().MemberID, RoomInstructions: codexTestPolicy(1, "initial room policy")}, nil
	})
	routerTestCleanup(t, router)
	t.Cleanup(func() {
		select {
		case <-a.closeRelease:
		default:
			close(a.closeRelease)
		}
	})
	if _, _, err := router.status(context.Background(), routerRequest(testThreadID), statusInput{}); err != nil {
		t.Fatal(err)
	}
	_, joined, err := router.join(context.Background(), routerRequest(secondRouterThread), connectorchat.JoinRequest{IdempotencyKey: "b"})
	if err != nil || joined.Outcome != "joined_ready" || joined.Access != "pull_only" || joined.PresenceScope != "tool_call" || !strings.Contains(joined.AttachmentCleanup, "join cleanup failure") {
		t.Fatalf("pull-only join changed outcome: %+v, %v", joined, err)
	}
	sent, _, err := router.send(context.Background(), routerRequest(secondRouterThread), sendRequest{IdempotencyKey: "b-send", ChannelID: "chn", RecipientMemberIDs: []string{"mem"}, Text: "hello"})
	if err != nil {
		t.Fatalf("committed pull-only send failed: %v", err)
	}
	value := routerReceipt(t, sent)
	diagnostic, _ := value["attachment_cleanup"].(string)
	if value["push"] != false || !strings.Contains(diagnostic, "send cleanup failure") || strings.Contains(diagnostic, "join cleanup failure") {
		t.Fatalf("send cleanup context: %+v", value)
	}
	if b.pushCount() != 0 || b2.pushCount() != 0 || b.closed != 1 || b2.closed != 1 {
		t.Fatal("pull-only operation retained a room or started a pump")
	}
	close(a.closeRelease)
	for range 2 {
		if err := router.Close(context.Background()); err == nil || !strings.Contains(err.Error(), "join cleanup failure") || !strings.Contains(err.Error(), "send cleanup failure") {
			t.Fatalf("cleanup outcomes not stable: %v", err)
		}
	}
}

func TestRouterStuckRetirementAllowsPullOnlySendThenLaterPush(t *testing.T) {
	a, b, b2 := newRouterTestRoom(testThreadID), newRouterTestRoom(secondRouterThread), newRouterTestRoom(secondRouterThread)
	a.sendEntered, a.sendRelease = make(chan struct{}, 1), make(chan struct{})
	prepared := make(chan struct{}, 1)
	bCalls := 0
	router := newBYOCRouter(context.Background(), nil, func(_ context.Context, _ context.Context, subject string) (pushRoom, error) {
		if subject == testThreadID {
			return a, nil
		}
		bCalls++
		if bCalls == 1 {
			prepared <- struct{}{}
			return b, nil
		}
		return b2, nil
	}, nil)
	routerTestCleanup(t, router)
	t.Cleanup(func() {
		select {
		case <-a.sendRelease:
		default:
			close(a.sendRelease)
		}
	})
	if _, _, err := router.status(context.Background(), routerRequest(testThreadID), statusInput{}); err != nil {
		t.Fatal(err)
	}
	sendDone, switchDone := make(chan error, 1), make(chan error, 1)
	go func() {
		_, _, err := router.send(context.Background(), routerRequest(testThreadID), sendRequest{IdempotencyKey: "s", ChannelID: "chn", RecipientMemberIDs: []string{"mem"}, Text: "hello"})
		sendDone <- err
	}()
	routerAwait(t, a.sendEntered)
	go func() {
		value, _, err := router.send(context.Background(), routerRequest(secondRouterThread), sendRequest{IdempotencyKey: "b", ChannelID: "chn", RecipientMemberIDs: []string{"mem"}, Text: "hello B"})
		if err == nil && (routerReceipt(t, value)["push"] != false || routerReceipt(t, value)["access"] != "pull_only") {
			err = fmt.Errorf("B did not report pull-only access: %+v", value)
		}
		switchDone <- err
	}()
	routerAwait(t, prepared)
	routerAwait(t, a.fenced)
	if err := routerAwait(t, switchDone); err != nil {
		t.Fatalf("B send failed while old tool drained: %v", err)
	}
	if b.pushCount() != 0 || b.closed != 1 {
		t.Fatal("new pump overlapped old tool owner")
	}
	close(a.sendRelease)
	if err := routerAwait(t, sendDone); err != nil {
		t.Fatalf("committed send turned into failure: %v", err)
	}
	if _, _, err := router.status(context.Background(), routerRequest(secondRouterThread), statusInput{}); err != nil {
		t.Fatal(err)
	}
	if b2.pushCount() != 1 {
		t.Fatal("B not pumping after settlement")
	}
}

func TestRouterCloseCancelsActualSetupAndRejectsLateRoom(t *testing.T) {
	entered, cancelled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	a := newRouterTestRoom(testThreadID)
	router := newBYOCRouter(context.Background(), nil, func(setup, _ context.Context, _ string) (pushRoom, error) {
		close(entered)
		select {
		case <-setup.Done():
			close(cancelled)
			<-release
		case <-release: // fixture teardown cannot leak under cancellation mutants
		}
		return a, nil
	}, nil)
	routerTestCleanup(t, router)
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	done := make(chan error, 1)
	go func() {
		_, _, err := router.status(context.Background(), routerRequest(testThreadID), statusInput{})
		done <- err
	}()
	routerAwait(t, entered)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if err := router.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("unfinished setup not reported: %v", err)
	}
	routerAwait(t, cancelled)
	close(release)
	if err := routerAwait(t, done); err == nil {
		t.Fatal("late room accepted")
	}
	if err := router.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if a.pushCount() != 0 || a.closed != 1 {
		t.Fatalf("late room pushes=%d closes=%d", a.pushCount(), a.closed)
	}
}

func TestRouterCloseCancelsJoinAndPreservesCommittedEnrollment(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	router := newBYOCRouter(context.Background(), nil, func(context.Context, context.Context, string) (pushRoom, error) {
		return nil, errors.New("no attachment")
	}, func(ctx context.Context, _, _ string) (localroom.JoinResult, error) {
		close(entered)
		select {
		case <-ctx.Done():
		case <-release:
		}
		return localroom.JoinResult{AuthorityEpoch: 1, Outcome: localroom.JoinEnrolled, MemberID: codexRouterMember(testThreadID), EnrollmentRevision: 1, RoomInstructions: codexTestPolicy(1, "initial room policy")}, nil
	})
	routerTestCleanup(t, router)
	t.Cleanup(func() { close(release) })
	done := make(chan codexJoinOutput, 1)
	go func() {
		_, value, err := router.join(context.Background(), routerRequest(testThreadID), connectorchat.JoinRequest{IdempotencyKey: "join"})
		if err != nil {
			value.Reason = err.Error()
		}
		done <- value
	}()
	routerAwait(t, entered)
	closeCtx, cancelClose := context.WithTimeout(context.Background(), time.Second)
	defer cancelClose()
	if err := router.Close(closeCtx); err != nil {
		t.Fatal(err)
	}
	if value := routerAwait(t, done); value.Outcome != "joined_offline" || value.MemberID != codexRouterMember(testThreadID) {
		t.Fatalf("committed join misreported: %+v", value)
	}
	if _, _, err := router.join(context.Background(), routerRequest(testThreadID), connectorchat.JoinRequest{IdempotencyKey: "other"}); !errors.Is(err, errCodexRouterClosed) {
		t.Fatalf("join after Close: %v", err)
	}
	expired, cancel := context.WithCancel(context.Background())
	cancel()
	for range 20 {
		if err := router.Close(expired); err != nil {
			t.Fatalf("completed Close lost to expired context: %v", err)
		}
	}
}

func TestRouterInstructionCacheSurvivesSwitchAndFailedResult(t *testing.T) {
	a1, a2, b := newRouterTestRoom(testThreadID), newRouterTestRoom(testThreadID), newRouterTestRoom(secondRouterThread)
	initial := []Instruction{{ChannelID: codexMailboxChannel, Revision: 1, Text: "initial"}}
	a1.attachment.Instructions, a1.updates = initial, initial
	a2.attachment.Instructions, a2.updates = initial, initial
	calls := 0
	router := newBYOCRouter(context.Background(), nil, func(_ context.Context, _ context.Context, subject string) (pushRoom, error) {
		if subject == secondRouterThread {
			return b, nil
		}
		calls++
		if calls == 1 {
			return a1, nil
		}
		return a2, nil
	}, nil)
	routerTestCleanup(t, router)
	a1.sendErr = errors.New("definite failure")
	if _, _, err := router.send(context.Background(), routerRequest(testThreadID), sendRequest{IdempotencyKey: "s", ChannelID: "chn", RecipientMemberIDs: []string{"mem"}, Text: "hello"}); err == nil {
		t.Fatal("failed effect succeeded")
	}
	value, _, err := router.status(context.Background(), routerRequest(testThreadID), statusInput{})
	if err != nil || !reflect.DeepEqual(instructionUpdates(t, value), initial) {
		t.Fatalf("failure consumed context: %+v %v", value, err)
	}
	if _, _, err := router.status(context.Background(), routerRequest(secondRouterThread), statusInput{}); err != nil {
		t.Fatal(err)
	}
	value, _, err = router.status(context.Background(), routerRequest(testThreadID), statusInput{})
	if err != nil || len(instructionUpdates(t, value)) != 0 {
		t.Fatalf("unchanged initial repeated after switch: %+v %v", value, err)
	}
	a2.attachment.Instructions = []Instruction{{ChannelID: codexMailboxChannel, Revision: 2, Text: "new"}}
	value, _, err = router.status(context.Background(), routerRequest(testThreadID), statusInput{})
	if err != nil || !reflect.DeepEqual(instructionUpdates(t, value), a2.attachment.Instructions) {
		t.Fatalf("change lost: %+v %v", value, err)
	}
	a2.attachment.Instructions = nil
	value, _, err = router.status(context.Background(), routerRequest(testThreadID), statusInput{})
	if err != nil || !reflect.DeepEqual(instructionUpdates(t, value), []Instruction{{ChannelID: codexMailboxChannel, Revision: 2, Removed: true}}) {
		t.Fatalf("removal lost: %+v %v", value, err)
	}
}

func TestRouterConcurrentClosesShareUnfinishedRetirement(t *testing.T) {
	a := newRouterTestRoom(testThreadID)
	a.closeEntered, a.closeRelease = make(chan struct{}, 1), make(chan struct{})
	router := newBYOCRouter(context.Background(), nil, func(context.Context, context.Context, string) (pushRoom, error) { return a, nil }, nil)
	routerTestCleanup(t, router)
	t.Cleanup(func() {
		select {
		case <-a.closeRelease:
		default:
			close(a.closeRelease)
		}
	})
	if _, _, err := router.status(context.Background(), routerRequest(testThreadID), statusInput{}); err != nil {
		t.Fatal(err)
	}
	results := make(chan error, 2)
	for range 2 {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			results <- router.Close(ctx)
		}()
	}
	routerAwait(t, a.closeEntered)
	select {
	case err := <-results:
		t.Fatalf("Close returned before cleanup: %v", err)
	case <-time.After(30 * time.Millisecond):
	}
	close(a.closeRelease)
	for range 2 {
		if err := routerAwait(t, results); err != nil {
			t.Fatal(err)
		}
	}
	if a.closed != 1 {
		t.Fatalf("cleanup repeated %d times", a.closed)
	}
}

func TestRouterSwitchBackCannotBypassEarlierRetirement(t *testing.T) {
	a1, a2, b := newRouterTestRoom(testThreadID), newRouterTestRoom(testThreadID), newRouterTestRoom(secondRouterThread)
	a1.closeEntered, a1.closeRelease = make(chan struct{}, 1), make(chan struct{})
	preparedB, preparedA := make(chan struct{}, 1), make(chan struct{}, 1)
	calls := 0
	router := newBYOCRouter(context.Background(), nil, func(_ context.Context, _ context.Context, subject string) (pushRoom, error) {
		if subject == secondRouterThread {
			preparedB <- struct{}{}
			return b, nil
		}
		calls++
		if calls == 1 {
			return a1, nil
		}
		preparedA <- struct{}{}
		return a2, nil
	}, nil)
	routerTestCleanup(t, router)
	t.Cleanup(func() {
		select {
		case <-a1.closeRelease:
		default:
			close(a1.closeRelease)
		}
	})
	if _, _, err := router.status(context.Background(), routerRequest(testThreadID), statusInput{}); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 2)
	go func() {
		_, _, err := router.status(context.Background(), routerRequest(secondRouterThread), statusInput{})
		done <- err
	}()
	routerAwait(t, preparedB)
	routerAwait(t, a1.closeEntered)
	go func() {
		_, _, err := router.status(context.Background(), routerRequest(testThreadID), statusInput{})
		done <- err
	}()
	routerAwait(t, preparedA)
	if b.pushCount() != 0 || a2.pushCount() != 0 {
		t.Fatal("switch-back bypassed unfinished ownership")
	}
	for range 2 {
		if err := routerAwait(t, done); err != nil {
			t.Fatal(err)
		}
	}
	if a1.pushCount() != 1 || a2.pushCount() != 0 || b.pushCount() != 0 {
		t.Fatalf("pump starts=%d/%d/%d", a1.pushCount(), a2.pushCount(), b.pushCount())
	}
	if a2.closed != 1 || b.closed != 1 {
		t.Fatal("pull-only fallback rooms were not cleaned up")
	}
	close(a1.closeRelease)
}

func TestRouterTerminalFenceStopsAttachmentAndIsNotReused(t *testing.T) {
	a := newRouterTestRoom(testThreadID)
	a.terminal = localroom.ErrMemberDismissed
	calls := 0
	router := newBYOCRouter(context.Background(), nil, func(context.Context, context.Context, string) (pushRoom, error) {
		calls++
		if calls > 1 {
			return nil, localroom.ErrMemberDismissed
		}
		return a, nil
	}, nil)
	routerTestCleanup(t, router)
	if _, _, err := router.status(context.Background(), routerRequest(testThreadID), statusInput{}); err != nil {
		t.Fatal(err)
	}
	a.fenceOnce.Do(func() { close(a.fenced) })
	deadline := time.Now().Add(5 * time.Second)
	for {
		router.mu.Lock()
		retired := router.active == nil
		router.mu.Unlock()
		if retired {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("fenced attachment stayed active")
		}
		time.Sleep(time.Millisecond)
	}
	if _, _, err := router.status(context.Background(), routerRequest(testThreadID), statusInput{}); !errors.Is(err, localroom.ErrMemberDismissed) || !strings.Contains(err.Error(), connectorchat.DismissedMembershipHint) {
		t.Fatalf("terminal cause/hint lost: %v", err)
	}
	if err := router.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if a.closed != 1 || a.pushCount() != 1 {
		t.Fatalf("fenced attachment reused: closes=%d pushes=%d", a.closed, a.pushCount())
	}
}

func TestRouterJoinRefusalNeverAttachesAndFirstAckHasContext(t *testing.T) {
	for _, outcome := range []localroom.JoinOutcome{localroom.JoinDismissed, localroom.JoinRefusedDismissed, localroom.JoinManagedOwned} {
		t.Run(string(outcome), func(t *testing.T) {
			factories := 0
			router := newBYOCRouter(context.Background(), nil, func(context.Context, context.Context, string) (pushRoom, error) {
				factories++
				return nil, errors.New("unexpected")
			}, func(context.Context, string, string) (localroom.JoinResult, error) {
				return localroom.JoinResult{Outcome: outcome, Replayed: true, MemberID: "mem", EnrollmentRevision: 4}, nil
			})
			routerTestCleanup(t, router)
			_, value, err := router.join(context.Background(), routerRequest(testThreadID), connectorchat.JoinRequest{IdempotencyKey: "join"})
			if err != nil || value.Outcome != string(outcome) || factories != 0 || value.EnrollmentRevision != 4 {
				t.Fatalf("refusal=%+v %v calls=%d", value, err, factories)
			}
		})
	}
	a := newRouterTestRoom(testThreadID)
	initial := []Instruction{{ChannelID: codexMailboxChannel, Text: "first ack", Revision: 1}}
	a.attachment.Instructions, a.updates = initial, initial
	router := newBYOCRouter(context.Background(), nil, func(context.Context, context.Context, string) (pushRoom, error) { return a, nil }, func(context.Context, string, string) (localroom.JoinResult, error) {
		return localroom.JoinResult{AuthorityEpoch: 1, Outcome: localroom.JoinEnrolled, MemberID: a.attachment.MemberID, RoomInstructions: codexTestPolicy(1, "initial room policy")}, nil
	})
	routerTestCleanup(t, router)
	if _, _, err := router.join(context.Background(), routerRequest(testThreadID), connectorchat.JoinRequest{IdempotencyKey: "join"}); err != nil {
		t.Fatal(err)
	}
	value, _, err := router.inbox(context.Background(), routerRequest(testThreadID), connectorchat.MailboxRequest{})
	if err != nil || !reflect.DeepEqual(instructionUpdates(t, value), initial) {
		t.Fatalf("first ack lost context: %+v %v", value, err)
	}
}

func TestRouterWrongJoinMemberCannotSelectOrPush(t *testing.T) {
	a, b := newRouterTestRoom(testThreadID), newRouterTestRoom(secondRouterThread)
	router := newBYOCRouter(context.Background(), nil, func(_ context.Context, _ context.Context, subject string) (pushRoom, error) {
		if subject == testThreadID {
			return a, nil
		}
		return b, nil
	}, func(context.Context, string, string) (localroom.JoinResult, error) {
		return localroom.JoinResult{AuthorityEpoch: 1, Outcome: localroom.JoinEnrolled, MemberID: codexRouterMember("wrong"), EnrollmentRevision: 1, RoomInstructions: codexTestPolicy(1, "initial room policy")}, nil
	})
	routerTestCleanup(t, router)
	if _, _, err := router.status(context.Background(), routerRequest(testThreadID), statusInput{}); err != nil {
		t.Fatal(err)
	}
	_, value, err := router.join(context.Background(), routerRequest(secondRouterThread), connectorchat.JoinRequest{IdempotencyKey: "join-B"})
	if err != nil || value.Outcome != "joined_offline" || !strings.Contains(value.Reason, "different") {
		t.Fatalf("mismatched setup outcome: %+v %v", value, err)
	}
	if router.active.room != a || b.pushCount() != 0 {
		t.Fatal("wrong member displaced A or pushed")
	}
	if err := router.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if b.closed != 1 {
		t.Fatalf("bad candidate cleanup=%d", b.closed)
	}
}

func TestRouterJoinSchemaAndNullSubjectCrossCheck(t *testing.T) {
	a := newRouterTestRoom(testThreadID)
	router := newBYOCRouter(context.Background(), nil, func(context.Context, context.Context, string) (pushRoom, error) { return a, nil }, func(context.Context, string, string) (localroom.JoinResult, error) {
		return localroom.JoinResult{AuthorityEpoch: 1, Outcome: localroom.JoinEnrolled, MemberID: a.attachment.MemberID, RoomInstructions: codexTestPolicy(1, "initial room policy")}, nil
	})
	routerTestCleanup(t, router)
	client := connectRouterMCP(t, router)
	list, err := client.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"attach": true, "join": true, "session_event": true, "status": true, "room_snapshot": true, "read_instructions": true, "history": true, "inbox": true, "message": true, "send": true, "leave": true}
	for _, name := range slices.Concat(connectorchat.RoomAdminTools, connectorchat.ReactionTools, connectorchat.QuestionBatchTools) {
		want[name] = true
	}
	if len(list.Tools) != len(want) {
		t.Fatalf("tool count %d, want %d", len(list.Tools), len(want))
	}
	for _, tool := range list.Tools {
		if !want[tool.Name] {
			t.Fatalf("undeclared tool %q", tool.Name)
		}
		delete(want, tool.Name)
	}
	for _, tool := range list.Tools {
		schema := tool.InputSchema.(map[string]any)
		properties, _ := schema["properties"].(map[string]any) // empty-input tools omit properties
		if tool.Name == "join" {
			if properties["session_id"] == nil || properties["idempotency_key"] == nil {
				t.Fatalf("join schema=%+v", schema)
			}
			for _, field := range schema["required"].([]any) {
				if field == "session_id" {
					t.Fatal("optional session_id made required")
				}
			}
		} else if properties["session_id"] != nil {
			t.Fatalf("ordinary tool %s exposes identity argument", tool.Name)
		}
	}
	for _, supplied := range []any{nil, testThreadID} {
		value, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: "join", Meta: mcp.Meta{threadIDMetaKey: testThreadID}, Arguments: map[string]any{"idempotency_key": "join", "session_id": supplied}})
		if err != nil || value.IsError {
			t.Fatalf("cross-check=%v: %+v %v", supplied, value, err)
		}
	}
}

func TestRouterLateOlderSetupCannotDisplaceNewerSelectedThread(t *testing.T) {
	a, b := newRouterTestRoom(testThreadID), newRouterTestRoom(secondRouterThread)
	entered, release := make(chan struct{}), make(chan struct{})
	router := newBYOCRouter(context.Background(), nil, func(_ context.Context, _ context.Context, subject string) (pushRoom, error) {
		if subject == testThreadID {
			close(entered)
			<-release
			return a, nil
		}
		return b, nil
	}, nil)
	routerTestCleanup(t, router)
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	oldResult := make(chan error, 1)
	go func() {
		value, _, err := router.status(context.Background(), routerRequest(testThreadID), statusInput{})
		if err == nil && routerReceipt(t, value)["push"] != false {
			err = fmt.Errorf("older setup did not remain pull-only: %+v", value)
		}
		oldResult <- err
	}()
	routerAwait(t, entered)
	if _, _, err := router.status(context.Background(), routerRequest(secondRouterThread), statusInput{}); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := routerAwait(t, oldResult); err != nil {
		t.Fatalf("older enrolled call failed instead of using pull-only access: %v", err)
	}
	if router.active == nil || router.active.room != b || a.pushCount() != 0 || b.pushCount() != 1 {
		t.Fatal("older setup displaced B")
	}
	if err := router.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if a.closed != 1 {
		t.Fatalf("discarded old setup cleanup=%d", a.closed)
	}
}

// The SessionStart hook reattaches an enrolled thread with push, passively,
// and presents nothing: instructions stay for the first room-tool result.
func TestRouterHookReattachesAnEnrolledThreadPassively(t *testing.T) {
	room := newRouterTestRoom(testThreadID)
	initial := []Instruction{{ChannelID: codexMailboxChannel, Text: "precise", Revision: 1}}
	room.attachment.Instructions, room.updates = initial, initial
	var passive []bool
	router := newBYOCRouter(context.Background(), nil, func(setup context.Context, _ context.Context, _ string) (pushRoom, error) {
		passive = append(passive, connectorchat.IsPassive(setup))
		return room, nil
	}, func(context.Context, string, string) (localroom.JoinResult, error) {
		t.Fatal("the hook joined")
		return localroom.JoinResult{}, nil
	})
	routerTestCleanup(t, router)
	client := connectRouterMCP(t, router)
	call := func(name string, args map[string]any) *mcp.CallToolResult {
		result, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Meta: mcp.Meta{threadIDMetaKey: testThreadID}, Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	if hook := call("attach", map[string]any{"native_subject": testThreadID, "source": "resume"}); hook.IsError {
		t.Fatalf("hook=%+v", hook)
	}
	router.mu.Lock()
	active := router.active
	router.mu.Unlock()
	if active == nil || active.room != room || room.pushCount() != 1 || len(passive) != 1 || !passive[0] {
		t.Fatalf("hook reattach: active=%v pushes=%d passive=%v", active != nil, room.pushCount(), passive)
	}
	if updates := instructionUpdates(t, call("status", map[string]any{})); !reflect.DeepEqual(updates, initial) {
		t.Fatalf("the hook consumed instructions: first status updates=%+v", updates)
	}
}

// Compaction can run inside an older ongoing turn: it never takes push from
// the thread of a newer room call, and it never reattaches on its own.
func TestRouterCompactNeverReattachesOrDisplaces(t *testing.T) {
	var buildMu sync.Mutex
	builds := map[string]int{}
	router := newBYOCRouter(context.Background(), nil, func(_ context.Context, _ context.Context, subject string) (pushRoom, error) {
		buildMu.Lock()
		builds[subject]++
		buildMu.Unlock()
		return newRouterTestRoom(subject), nil
	}, nil)
	routerTestCleanup(t, router)
	activeThread := func() string {
		router.mu.Lock()
		defer router.mu.Unlock()
		if router.active == nil {
			return ""
		}
		return router.active.slot.subject
	}
	compact := func(subject string) {
		t.Helper()
		if _, _, err := router.attach(context.Background(), routerRequest(subject), attachInput{NativeSubject: subject, Source: "compact"}); err != nil {
			t.Fatal(err)
		}
	}
	// compact(A) with nothing attached does not attach A.
	compact(testThreadID)
	if activeThread() != "" || builds[testThreadID] != 0 {
		t.Fatalf("compact attached: active=%q builds=%v", activeThread(), builds)
	}
	// A, then B: a late compact(A) leaves B selected.
	if _, _, err := router.status(context.Background(), routerRequest(testThreadID), statusInput{}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := router.status(context.Background(), routerRequest(secondRouterThread), statusInput{}); err != nil {
		t.Fatal(err)
	}
	compact(testThreadID)
	if activeThread() != secondRouterThread {
		t.Fatalf("background compact displaced the newer thread: active=%q", activeThread())
	}
	// compact(B) while B is active changes nothing.
	compact(secondRouterThread)
	if activeThread() != secondRouterThread || builds[secondRouterThread] != 1 {
		t.Fatalf("compact of the active thread: active=%q builds=%v", activeThread(), builds)
	}
	// An activation source does select: resume(A) takes push.
	if _, _, err := router.attach(context.Background(), routerRequest(testThreadID), attachInput{NativeSubject: testThreadID, Source: "resume"}); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); activeThread() != testThreadID; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("resume did not select A: active=%q", activeThread())
		}
	}
}

func (room *routerTestRoom) RoomAdmin(_ context.Context, call connectorchat.RoomAdminCall) (connectorchat.RoomAdminResponse, error) {
	return connectorchat.RoomAdminResponse{Status: 200, Body: map[string]any{"id": call.ChannelID, "revision": json.Number("2")}}, nil
}

func (room *routerTestRoom) React(context.Context, bool, string, string, string) (map[string]any, error) {
	return nil, errors.New("reactions are not wired in this fake room")
}

func (room *routerTestRoom) Reactions(context.Context, string, string, string, int) (map[string]any, error) {
	return nil, errors.New("reactions are not wired in this fake room")
}

func (room *routerTestRoom) SubmitQuestionBatch(_ context.Context, messageID string, _ []connectorchat.QuestionAnswerInput, _ string) (map[string]any, error) {
	return map[string]any{"message_id": messageID, "state": "answered", "sequence": 9, "reply_status": "sent", "reply_message_id": "msg_reply"}, nil
}

func (room *routerTestRoom) WithdrawQuestionBatch(_ context.Context, messageID, _ string) (map[string]any, error) {
	return map[string]any{"message_id": messageID, "state": "withdrawn", "sequence": 9}, nil
}

func (room *routerTestRoom) QuestionBatches(context.Context, connectorchat.QuestionBatchesRequest) (map[string]any, error) {
	return map[string]any{"items": []any{}, "next_after_sequence": 0, "has_more": false, "total": 0}, nil
}

// A connector serves any number of threads: no call is refused for capacity,
// idle state beyond codexIdleThreads is dropped least recently used first, and
// a dropped thread's next call starts as after a connector start.
func TestRouterServesAnyNumberOfThreadsAndEvictsIdleState(t *testing.T) {
	created := map[string]int{}
	router := newBYOCRouter(context.Background(), nil, func(_ context.Context, _ context.Context, subject string) (pushRoom, error) {
		created[subject]++
		return newRouterTestRoom(subject), nil
	}, nil)
	routerTestCleanup(t, router)
	thread := func(n int) string { return fmt.Sprintf("%08x-e89b-12d3-a456-426614174000", n+1) }
	const threads = 1000
	for n := 0; n < threads; n++ {
		if _, _, err := router.status(context.Background(), routerRequest(thread(n)), statusInput{}); err != nil {
			t.Fatalf("thread %d refused: %v", n, err)
		}
	}
	router.mu.Lock()
	kept, first := len(router.slots), router.slots[thread(0)]
	router.mu.Unlock()
	if kept > codexIdleThreads+1 {
		t.Fatalf("router keeps %d slots after %d threads", kept, threads)
	}
	if first != nil {
		t.Fatal("the least recently used thread kept its state")
	}
	if _, _, err := router.status(context.Background(), routerRequest(thread(0)), statusInput{}); err != nil {
		t.Fatalf("first thread's second call: %v", err)
	}
	if created[thread(0)] != 2 {
		t.Fatalf("first thread's room was created %d times, want 2 (once after eviction)", created[thread(0)])
	}
}

// A thread with a call in flight, and the thread of the active attachment, keep
// their state however long ago they were last used; once idle they age out like
// the rest (R-5).
func TestRouterNeverEvictsABusyOrActiveThread(t *testing.T) {
	// Only testThreadID is joined; the others are refused but still take a slot.
	room := newRouterTestRoom(testThreadID)
	router := newBYOCRouter(context.Background(), nil, func(_ context.Context, _ context.Context, subject string) (pushRoom, error) {
		if subject != testThreadID {
			return nil, localroom.ErrNotEnrolled
		}
		return room, nil
	}, nil)
	routerTestCleanup(t, router)
	thread := func(n int) string { return fmt.Sprintf("%08x-e89b-12d3-a456-426614174000", n+1) }
	has := func(subject string) bool {
		router.mu.Lock()
		defer router.mu.Unlock()
		return router.slots[subject] != nil
	}
	pass := func(from, to int) {
		t.Helper()
		for n := from; n < to; n++ {
			_, _, _ = router.status(context.Background(), routerRequest(thread(n)), statusInput{})
		}
	}
	if _, _, err := router.status(context.Background(), routerRequest(testThreadID), statusInput{}); err != nil {
		t.Fatal(err)
	}
	// Thread 0 stays inside a call.
	_, _, done, err := router.begin(context.Background(), routerRequest(thread(0)))
	if err != nil {
		t.Fatal(err)
	}
	pass(1, 1+3*codexIdleThreads)
	router.mu.Lock()
	active := router.active != nil && router.active.slot == router.slots[testThreadID]
	router.mu.Unlock()
	if !active || !has(testThreadID) || !has(thread(0)) {
		t.Fatalf("active attachment %v, active thread kept %v, busy thread kept %v", active, has(testThreadID), has(thread(0)))
	}
	router.mu.Lock()
	kept := len(router.slots)
	router.mu.Unlock()
	if kept > codexIdleThreads+2 {
		t.Fatalf("idle state beyond the bound was kept: %d slots", kept)
	}
	// Once idle, the busy thread ages out like the rest.
	done()
	pass(1+3*codexIdleThreads, 1+5*codexIdleThreads)
	if has(thread(0)) {
		t.Fatal("an idle thread kept its state")
	}
}
