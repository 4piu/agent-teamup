package copilot

import (
	"context"
	"errors"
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

// Exercise the production localroom signal and pending cache in Copilot BYOC;
// only the roster response is a paused fixture projection.
type pausedCopilotPolicyRoom struct {
	*copilotRoom
	waiting   chan struct{}
	snapshots int
	t         *testing.T
}

func (r *pausedCopilotPolicyRoom) WaitRoomInstructionsChange(ctx context.Context) (*connectorchat.PresentedRoomInstructions, error) {
	select {
	case r.waiting <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return r.copilotRoom.WaitRoomInstructionsChange(ctx)
}
func (r *pausedCopilotPolicyRoom) Snapshot(ctx context.Context) (map[string]any, error) {
	r.snapshots++
	if !connectorchat.IsPassive(ctx) {
		r.t.Error("policy snapshot must be passive")
	}
	snapshot, err := r.copilotRoom.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	member := eligiblePolicyHintMember()
	member.ID = r.Attachment().MemberID
	member.AuthorityEpoch = r.Attachment().AuthorityEpoch
	member.DeliveryPaused = true
	snapshot["members"] = []connectorchat.Member{*member}
	return snapshot, err
}
func TestCopilotPausedBYOCPolicyRemainsPendingWithoutNativeHint(t *testing.T) {
	_, room, wire, _ := ownerWithRoom(t)
	policy := testRoomPolicy(7, "pending while paused")
	policy.RoomID = room.CurrentRoomInstructions().RoomID
	wire.mu.Lock()
	wire.policy = policy
	wire.mu.Unlock()
	if _, err := room.ReadRoomInstructions(context.Background()); err != nil {
		t.Fatal(err)
	}
	r := &pausedCopilotPolicyRoom{copilotRoom: room, waiting: make(chan struct{}, 1), t: t}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	hints := 0
	go func() {
		defer close(done)
		runRoomPolicyHints(ctx, r, func() bool { return true }, func(string) { hints++ })
	}()
	for i := 0; i < 2; i++ {
		select {
		case <-r.waiting:
		case <-time.After(5 * time.Second):
			t.Fatal("policy candidate not checked")
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("policy worker not stopped")
	}
	if hints != 0 || r.snapshots != 1 || room.PendingRoomInstructions() == nil {
		t.Fatalf("hints=%d snapshots=%d pending=%+v", hints, r.snapshots, room.PendingRoomInstructions())
	}
}
