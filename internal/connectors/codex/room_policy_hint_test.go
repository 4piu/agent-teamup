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
