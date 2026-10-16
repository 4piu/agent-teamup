package opencode

import (
	"context"
	"errors"
	"io"
	"sync/atomic"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"testing"
)

type policyHintSignalFixture struct {
	values        []*connectorchat.PresentedRoomInstructions
	last          int64
	member        *connectorchat.Member
	snapshotCalls int
	onSnapshot    func()
	snapshotErr   error
	stale         bool
	pending       *connectorchat.PresentedRoomInstructions
	t             *testing.T
}

func (f *policyHintSignalFixture) WaitRoomInstructionsChange(ctx context.Context) (*connectorchat.PresentedRoomInstructions, error) {
	if len(f.values) == 0 {
		return nil, context.Canceled
	}
	v := f.values[0]
	f.values = f.values[1:]
	f.last = v.Instructions.Revision
	f.pending = v
	return v, nil
}
func (f *policyHintSignalFixture) IsCurrentRoomInstructions(v *connectorchat.PresentedRoomInstructions) bool {
	return !f.stale && v.Instructions.Revision != 2 && v.Instructions.Revision != 3
}
func (f *policyHintSignalFixture) Attachment() connectorchat.Attachment {
	return connectorchat.Attachment{MemberID: "mem_self", AuthorityEpoch: 3}
}
func eligiblePolicyHintMember() *connectorchat.Member {
	observed := time.Date(2026, 10, 16, 8, 0, 0, 0, time.UTC)
	return &connectorchat.Member{ID: "mem_self", AuthorityEpoch: 3, Membership: "active", Presence: "online", Activity: &connectorchat.MemberActivity{Status: "idle", ObservedAt: &observed}}
}
func (f *policyHintSignalFixture) Snapshot(ctx context.Context) (map[string]any, error) {
	f.snapshotCalls++
	if !connectorchat.IsPassive(ctx) {
		f.t.Fatal("hint snapshot is not passive")
	}
	if f.onSnapshot != nil {
		f.onSnapshot()
	}
	member := f.member
	if member == nil {
		member = eligiblePolicyHintMember()
	}
	return map[string]any{"members": []connectorchat.Member{*member}}, f.snapshotErr
}

func TestRoomPolicyHintsCoalesceSessionAndSkipBusyOfflineStale(t *testing.T) {
	f := &policyHintSignalFixture{t: t}
	for _, entry := range []struct {
		revision   int64
		generation uint64
	}{{1, 1}, {1, 1}, {2, 1}, {3, 1}, {4, 1}, {5, 1}, {5, 1}, {5, 2}} {
		body := "private room policy"
		if entry.revision == 5 {
			body = ""
		}
		f.values = append(f.values, &connectorchat.PresentedRoomInstructions{Instructions: testRoomPolicy(entry.revision, body).Clone(), SessionGeneration: entry.generation})
	}
	var prompts []string
	runRoomPolicyHints(context.Background(), f, func() bool { return f.last != 4 }, func(prompt string) { prompts = append(prompts, prompt) })
	if len(prompts) != 3 {
		t.Fatalf("hint count=%d, want rev1/rev5/rev5 new session", len(prompts))
	}
	for _, prompt := range prompts {
		if prompt != roomPolicyHint {
			t.Fatalf("policy body in hint: %q", prompt)
		}
	}
}

// Both native paths use this exact shared-within-adapter eligibility check;
// a skipped hint retains the selected policy for ordinary tool presentation.
func TestRoomPolicyHintsPauseRosterAndInFlightFences(t *testing.T) {
	for _, mode := range []string{"candidate"} {
		for _, scenario := range []string{"paused", "offline", "dismissed", "wrong_member", "wrong_epoch", "historical", "unknown", "busy", "missing_observation", "zero_observation", "snapshot_failure", "fenced_during_snapshot", "replacement_during_snapshot", "busy_during_snapshot", "eligible"} {
			t.Run(mode+"/"+scenario, func(t *testing.T) {
				f := &policyHintSignalFixture{t: t, member: eligiblePolicyHintMember(), values: []*connectorchat.PresentedRoomInstructions{{Instructions: testRoomPolicy(7, "retained private policy").Clone(), SessionGeneration: 1}}}
				idle := true
				switch scenario {
				case "paused":
					f.member.DeliveryPaused = true
				case "offline":
					f.member.Presence = "offline"
				case "dismissed":
					f.member.Membership = "dismissed"
				case "wrong_member":
					f.member.ID = "mem_other"
				case "wrong_epoch":
					f.member.AuthorityEpoch++
				case "historical":
					f.member.Activity.Historical = true
				case "unknown":
					f.member.Activity = nil
				case "busy":
					f.member.Activity.Status = "busy"
				case "missing_observation":
					f.member.Activity.ObservedAt = nil
				case "zero_observation":
					f.member.Activity.ObservedAt = &time.Time{}
				case "snapshot_failure":
					f.snapshotErr = errors.New("passive snapshot unavailable")
				case "fenced_during_snapshot":
					f.onSnapshot = func() { f.stale = true }
				case "replacement_during_snapshot":
					f.onSnapshot = func() { idle = false }
				case "busy_during_snapshot":
					f.onSnapshot = func() { idle = false }
				}
				hints := 0
				runRoomPolicyHints(context.Background(), f, func() bool { return idle }, func(string) { hints++ })
				want := 0
				if scenario == "eligible" {
					want = 1
				}
				if hints != want || f.snapshotCalls != 1 || f.pending == nil || f.pending.Instructions.Text != "retained private policy" {
					t.Fatalf("hints=%d want=%d snapshotCalls=%d pending=%+v", hints, want, f.snapshotCalls, f.pending)
				}
			})
		}
	}
}

type pausedPolicyBridgeRoom struct {
	*ownerRoom
	*policyTestSource
	signals   chan *connectorchat.PresentedRoomInstructions
	waiting   chan struct{}
	snapshots atomic.Int32
	t         *testing.T
}

func (r *pausedPolicyBridgeRoom) WaitRoomInstructionsChange(ctx context.Context) (*connectorchat.PresentedRoomInstructions, error) {
	select {
	case r.waiting <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	select {
	case shown := <-r.signals:
		return shown, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
func (r *pausedPolicyBridgeRoom) IsCurrentRoomInstructions(shown *connectorchat.PresentedRoomInstructions) bool {
	pending := r.PendingRoomInstructions()
	return !roomFenced(r.ownerRoom) && pending != nil && pending.SessionGeneration == shown.SessionGeneration && pending.Instructions.Equal(shown.Instructions)
}
func (r *pausedPolicyBridgeRoom) Snapshot(ctx context.Context) (map[string]any, error) {
	r.snapshots.Add(1)
	if !connectorchat.IsPassive(ctx) {
		r.t.Error("policy snapshot must be passive")
	}
	member := eligiblePolicyHintMember()
	member.ID = r.Attachment().MemberID
	member.AuthorityEpoch = r.Attachment().AuthorityEpoch
	member.DeliveryPaused = true
	return map[string]any{"members": []connectorchat.Member{*member}}, nil
}

func TestOpenCodePausedPolicyDoesNotEmitHintThroughBYOCOrManagedBridge(t *testing.T) {
	for _, managed := range []bool{false, true} {
		name := "BYOC"
		if managed {
			name = "managed"
		}
		t.Run(name, func(t *testing.T) {
			room := &pausedPolicyBridgeRoom{ownerRoom: newOwnerRoom("mem_00000000000000000000000004", nil), policyTestSource: &policyTestSource{}, signals: make(chan *connectorchat.PresentedRoomInstructions, 1), waiting: make(chan struct{}, 1), t: t}
			input, requests := io.Pipe()
			responses, output := io.Pipe()
			defer requests.Close()
			defer responses.Close()
			done := make(chan error, 1)
			go func() {
				var err error
				if managed {
					err = runBridge(context.Background(), input, output, func(context.Context, string, string) (persistentRoom, error) { return room, nil }, false)
				} else {
					err = runBYOCBridge(context.Background(), input, output, false, func(ctx context.Context, hello bridgeHello) *byocOwner {
						return newBYOCOwner(ctx, hello.SessionID, func(context.Context, context.Context) (ownedRoom, error) { return room, nil }, nil)
					})
				}
				output.Close()
				done <- err
			}()
			frames := make(chan bridgeFrame, 8)
			go func() {
				defer close(frames)
				decoder := newBridgeDecoder(responses)
				for {
					var frame bridgeFrame
					if decoder.decode(&frame) != nil {
						return
					}
					frames <- frame
				}
			}()
			if _, err := io.WriteString(requests, byocHello(t)+"\n"); err != nil {
				t.Fatal(err)
			}
			waitFrame := func(id string) {
				t.Helper()
				for {
					select {
					case frame := <-frames:
						if frame.Error != nil {
							t.Fatal(frame.Error)
						}
						if frame.ID == id || frame.Method == id {
							return
						}
					case <-time.After(5 * time.Second):
						t.Fatal("bridge frame timeout", id)
					}
				}
			}
			waitFrame("bridge.ready")
			select {
			case <-room.waiting:
			case <-time.After(5 * time.Second):
				t.Fatal("policy worker not started")
			}
			if _, err := io.WriteString(requests, request("idle", "session.signal", `{"kind":"idle"}`)+"\n"); err != nil {
				t.Fatal(err)
			}
			waitFrame("idle")
			room.set(testRoomPolicy(7, "must remain pending while paused"), 1)
			room.signals <- room.PendingRoomInstructions()
			// A second wait proves the candidate check completed; no sleeps or
			// timing assertion is needed to establish absence of a hint.
			select {
			case <-room.waiting:
			case <-time.After(5 * time.Second):
				t.Fatal("policy candidate not evaluated")
			}
			if _, err := io.WriteString(requests, `{"version":1,"kind":"goodbye"}`+"\n"); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("bridge did not stop")
			}
			for frame := range frames {
				if frame.Method == "room.instructions.changed" {
					t.Fatalf("paused native hint: %+v", frame)
				}
			}
			if room.snapshots.Load() != 1 || room.PendingRoomInstructions() == nil {
				t.Fatalf("snapshots=%d pending=%+v", room.snapshots.Load(), room.PendingRoomInstructions())
			}
		})
	}
}
