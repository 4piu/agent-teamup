package codex

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/roomtest"
)

func observeCodexPolicy(t *testing.T, room *localRoom, wire *roomtest.Wire, revision int64, text string) *connectorchat.PresentedRoomInstructions {
	t.Helper()
	policy := codexTestPolicy(revision, text)
	policy.RoomID = room.CurrentRoomInstructions().RoomID
	wire.Set("room", "GET", "/v1/room/instructions", codexMailboxReply(t, policy))
	wire.Set("room", "GET", "/v1/snapshot", codexMailboxReply(t, codexPolicyAdmissionSnapshot(room, policy)))
	shown, err := room.ReadRoomInstructions(connectorchat.Passive(context.Background()))
	if err != nil {
		t.Fatal(err)
	}
	return shown
}
func TestCodexRoomPolicyHintManagedIdleOnceClearAndUncertainty(t *testing.T) {
	var calls []codexWakeCall
	driver := codexWakeDriver{execute: func(_ context.Context, method, id, text string) (ManagedDriverResponse, error) {
		calls = append(calls, codexWakeCall{method, id, text})
		return ManagedDriverResponse{}, &ManagedDriverError{OutcomeUnknown: true}
	}}
	wire := newCodexWire()
	room := testSharedCodexRoom(t, wire, driver)
	shown := observeCodexPolicy(t, room, wire, 1, "private room policy body")
	room.nativeActivity.Status = "busy"
	room.submitRoomPolicyHint(context.Background(), shown)
	room.nativeActivity.Status = "idle"
	room.submitRoomPolicyHint(context.Background(), shown)
	if len(calls) != 0 || room.PendingRoomInstructions() == nil {
		t.Fatal("busy hint retried or consumed policy")
	}
	shown = observeCodexPolicy(t, room, wire, 2, "private newer body")
	room.nativeActivity.Status = "idle"
	room.submitRoomPolicyHint(context.Background(), shown)
	room.nativeActivity.Status = "idle"
	room.submitRoomPolicyHint(context.Background(), shown)
	stale := shown.Clone()
	stale.SessionGeneration--
	room.submitRoomPolicyHint(context.Background(), stale)
	room.submitRoomPolicyHint(context.Background(), shown)
	if len(calls) != 1 || calls[0].method != StartTurnMethodID || calls[0].text != roomPolicyHintText || !strings.HasPrefix(calls[0].id, "inp_") || room.PendingRoomInstructions() == nil {
		t.Fatalf("idle hint %+v", calls)
	}
	clear := observeCodexPolicy(t, room, wire, 3, "")
	room.nativeActivity.Status = "idle"
	room.submitRoomPolicyHint(context.Background(), clear)
	if len(calls) != 2 || calls[1].text != roomPolicyHintText || calls[0].id == calls[1].id {
		t.Fatalf("clear hint %+v", calls)
	}
	if room.nativeActivity.Status != "unknown" {
		t.Fatal("start uncertainty retained stale idle observation")
	}
	for _, request := range wire.Requests() {
		if strings.Contains(request.Path, "inbox") || strings.Contains(request.Path, "deliver") || request.Path == "/v1/evidence" {
			t.Fatalf("policy hint fabricated mailbox work: %+v", request)
		}
	}
}
func TestCodexRoomPolicyHintGatesGenerationPresentationAndFence(t *testing.T) {
	for _, gate := range []string{"unknown", "canceled", "presented", "stale", "fenced"} {
		t.Run(gate, func(t *testing.T) {
			calls := 0
			driver := codexWakeDriver{execute: func(context.Context, string, string, string) (ManagedDriverResponse, error) {
				calls++
				return ManagedDriverResponse{}, errors.New("unexpected native call")
			}}
			wire := newCodexWire()
			room := testSharedCodexRoom(t, wire, driver)
			shown := observeCodexPolicy(t, room, wire, 1, "keep pending")
			room.nativeActivity.Status = "idle"
			ctx := context.Background()
			switch gate {
			case "unknown":
				room.nativeActivity.Status = "unknown"
			case "canceled":
				c, stop := context.WithCancel(ctx)
				stop()
				ctx = c
			case "presented":
				room.ConsumePresentedRoomInstructions(shown)
			case "stale":
				shown.SessionGeneration--
			case "fenced":
				room.Fence()
			}
			room.submitRoomPolicyHint(ctx, shown)
			if calls != 0 {
				t.Fatal("ineligible policy entered native")
			}
		})
	}
}
func TestCodexRoomPolicyHintBYOCOnlyQueuesContentFreeText(t *testing.T) {
	root := t.TempDir()
	log := filepath.Join(root, "queue")
	binary := filepath.Join(root, "codex")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" >> '"+log+"'\nprintf 'Queued message hint for thread %s.\\n' \"$3\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	wire := newCodexWire()
	room := testSharedCodexRoom(t, wire, nil)
	room.codexBinary = binary
	shown := observeCodexPolicy(t, room, wire, 1, "never enter native")
	room.nativeActivity.Status = "idle"
	room.submitRoomPolicyHint(context.Background(), shown)
	room.submitRoomPolicyHint(context.Background(), shown)
	data, err := os.ReadFile(log)
	want := "queue\n--thread\n" + testThreadID + "\n--message\n" + roomPolicyHintText + "\n"
	if err != nil || string(data) != want || room.PendingRoomInstructions() == nil {
		t.Fatalf("BYOC queue=%q %v", data, err)
	}
}
func TestCodexRoomPolicyHintWorkerCloseCancelsNativeAndJoinsReaders(t *testing.T) {
	entered := make(chan struct{})
	exited := make(chan struct{})
	driver := codexWakeDriver{execute: func(ctx context.Context, method, id, text string) (ManagedDriverResponse, error) {
		if method != StartTurnMethodID || text != roomPolicyHintText {
			return ManagedDriverResponse{}, errors.New("unexpected native call")
		}
		close(entered)
		<-ctx.Done()
		close(exited)
		return ManagedDriverResponse{}, ctx.Err()
	}}
	wire := newCodexWire()
	room := testSharedCodexRoom(t, wire, driver)
	room.nativeActivity.Status = "idle"
	room.lastStatusRefresh = time.Now()
	observeCodexPolicy(t, room, wire, 1, "unpresented background change")
	if err := room.startPush(); err != nil {
		t.Fatal(err)
	}
	roomtest.Await(t, entered, "policy hint entered native")
	observeCodexPolicy(t, room, wire, 2, "second coalesced change")
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := room.Close(ctx); err != nil {
		t.Fatal(err)
	}
	roomtest.Await(t, exited, "policy native cancellation")
}

func codexPolicyAdmissionSnapshot(room *localRoom, policy *connectorchat.RoomInstructions) map[string]any {
	stamp := time.Date(2026, 10, 16, 0, 0, 0, 0, time.UTC)
	attachment := room.Attachment()
	return map[string]any{"room_instructions": policy, "members": []connectorchat.Member{{ID: attachment.MemberID, AuthorityEpoch: attachment.AuthorityEpoch, Kind: "agent", Membership: "active", Presence: "online", Activity: &connectorchat.MemberActivity{Status: "idle", ObservedAt: &stamp}}}}
}

func codexHintAdmissionFixture(t *testing.T, managed bool) (*localRoom, *roomtest.Wire, func()) {
	t.Helper()
	calls := 0
	var driver ManagedDriver
	if managed {
		driver = codexWakeDriver{execute: func(context.Context, string, string, string) (ManagedDriverResponse, error) {
			calls++
			return ManagedDriverResponse{}, errors.New("unexpected native hint")
		}}
	}
	wire := newCodexWire()
	room := testSharedCodexRoom(t, wire, driver)
	// Initial SSE registration is background work. Include it in this fixture's
	// baseline before asserting that admission adds exactly one passive read.
	waitCodex(t, func() bool { return wire.Count("room", "GET", "/v1/events") == 1 }, "initial policy fixture event stream registration")
	log := filepath.Join(t.TempDir(), "queue")
	binary := filepath.Join(t.TempDir(), "codex")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" >> '"+log+"'\nprintf 'Queued message hint for thread %s.\\n' \"$3\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	room.codexBinary = binary
	return room, wire, func() {
		t.Helper()
		if calls != 0 {
			t.Fatal("core-fenced policy entered managed native")
		}
		if _, err := os.Stat(log); !os.IsNotExist(err) {
			t.Fatalf("core-fenced policy entered BYOC queue: %v", err)
		}
	}
}
func TestCodexRoomPolicyHintPassiveCorePauseAndCurrentMemberGate(t *testing.T) {
	for _, managed := range []bool{false, true} {
		route := map[bool]string{false: "BYOC", true: "managed"}[managed]
		for _, gate := range []string{"paused", "historical", "offline", "dismissed", "wrong_epoch", "missing_activity", "unobserved", "core_busy", "missing_self", "duplicate_self", "malformed", "read_error"} {
			t.Run(route+"/"+gate, func(t *testing.T) {
				room, wire, noNative := codexHintAdmissionFixture(t, managed)
				shown := observeCodexPolicy(t, room, wire, 1, "retain whole policy")
				snapshot := codexPolicyAdmissionSnapshot(room, &shown.Instructions)
				members := snapshot["members"].([]connectorchat.Member)
				switch gate {
				case "paused":
					members[0].DeliveryPaused = true
				case "historical":
					members[0].Activity.Historical = true
				case "offline":
					members[0].Presence = "offline"
				case "dismissed":
					members[0].Membership = "dismissed"
				case "wrong_epoch":
					members[0].AuthorityEpoch++
				case "missing_activity":
					members[0].Activity = nil
				case "unobserved":
					members[0].Activity.ObservedAt = nil
				case "core_busy":
					members[0].Activity.Status = "busy"
				case "missing_self":
					members = nil
				case "duplicate_self":
					members = append(members, members[0])
				}
				snapshot["members"] = members
				if gate == "malformed" {
					snapshot["members"] = "invalid member list"
				}
				reply := codexMailboxReply(t, snapshot)
				if gate == "read_error" {
					reply.Status = 503
					reply.Body = `{"error":{"code":"unavailable"}}`
				}
				wire.Set("room", "GET", "/v1/snapshot", reply)
				before := len(wire.Requests())
				room.nativeActivity.Status = "idle"
				room.submitRoomPolicyHint(context.Background(), shown)
				noNative()
				if pending := room.PendingRoomInstructions(); pending == nil || !pending.Instructions.Equal(shown.Instructions) {
					t.Fatal("core-fenced policy was consumed")
				}
				requests := wire.Requests()[before:]
				if len(requests) != 1 || requests[0].Path != "/v1/snapshot" || requests[0].Method != "GET" || requests[0].Intent != connectorchat.IntentPassive {
					t.Fatalf("admission was not one passive existing-context read: %+v", requests)
				}
				// Unpause does not replay an already spent opportunity for this revision.
				wire.Set("room", "GET", "/v1/snapshot", codexMailboxReply(t, codexPolicyAdmissionSnapshot(room, &shown.Instructions)))
				room.submitRoomPolicyHint(context.Background(), shown)
				noNative()
			})
		}
	}
}
func TestCodexRoomPolicyHintRechecksFenceAndPolicyAfterPassiveRead(t *testing.T) {
	for _, managed := range []bool{false, true} {
		route := map[bool]string{false: "BYOC", true: "managed"}[managed]
		for _, race := range []string{"local_fence", "new_policy", "pause_response"} {
			t.Run(route+"/"+race, func(t *testing.T) {
				room, wire, noNative := codexHintAdmissionFixture(t, managed)
				shown := observeCodexPolicy(t, room, wire, 1, "original policy")
				snapshot := codexPolicyAdmissionSnapshot(room, &shown.Instructions)
				if race == "pause_response" {
					snapshot["members"].([]connectorchat.Member)[0].DeliveryPaused = true
				}
				gate := wire.Gate()
				reply := codexMailboxReply(t, snapshot)
				reply.Gate = gate
				wire.Set("room", "GET", "/v1/snapshot", reply)
				room.nativeActivity.Status = "idle"
				done := make(chan struct{})
				go func() { defer close(done); room.submitRoomPolicyHint(context.Background(), shown) }()
				roomtest.Await(t, gate.Entered, "policy passive Pause read entered")
				switch race {
				case "local_fence":
					room.Fence()
				case "new_policy":
					observeCodexPolicy(t, room, wire, 2, "newer during read")
				}
				gate.Release()
				roomtest.Await(t, done, "policy admission returned")
				noNative()
				if race != "local_fence" && room.PendingRoomInstructions() == nil {
					t.Fatal("racing pause/edit consumed policy")
				}
			})
		}
	}
}
