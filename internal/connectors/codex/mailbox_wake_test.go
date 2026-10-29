package codex

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/roomtest"
)

type codexWakeCall struct{ method, id, text string }

type codexOwnMemberFunc func() connectorchat.Member

func (fn codexOwnMemberFunc) OwnMember() connectorchat.Member { return fn() }

func TestCodexRetiredDuringOwnMemberPauseReadNeverSubmits(t *testing.T) {
	calls := 0
	driver := codexWakeDriver{execute: func(context.Context, string, string, string) (ManagedDriverResponse, error) {
		calls++
		return ManagedDriverResponse{}, nil
	}}
	wire := newCodexWire()
	setCodexUnread(wire, codexOneUnread)
	room := testSharedCodexRoom(t, wire, driver)
	room.nativeActivity.Status = "idle"
	read := false
	member := codexOwnMemberFunc(func() connectorchat.Member {
		read = true
		room.Fence()
		return connectorchat.Member{Membership: "active"}
	})
	room.submitMailboxWakeFrom(context.Background(), codexTestWake(room.SessionGeneration(), "normal"), member)
	if !read || calls != 0 {
		t.Fatalf("pause read=%v native calls=%d", read, calls)
	}
}

type codexWakeDriver struct {
	fakeManagedDriver
	execute func(context.Context, string, string, string) (ManagedDriverResponse, error)
}

func (driver codexWakeDriver) Execute(ctx context.Context, method, id, text string) (ManagedDriverResponse, error) {
	return driver.execute(ctx, method, id, text)
}

func codexTestWake(generation uint64, kind string) *pendingCodexWake {
	wake := connectorchat.MailboxWake{Type: "mailbox.wake", Kind: kind, Generation: generation,
		MailboxSummary: connectorchat.MailboxSummary{UnreadTotal: 1,
			Senders: []connectorchat.MailboxSender{{MemberID: "mem_sender", Label: "Sender"}}}}
	if kind == "priority" {
		wake.UnreadPriority = 1
		wake.PriorityIDs = []string{"msg_priority"}
	}
	return &pendingCodexWake{wake: wake}
}

// setCodexUnread answers the passive summary each hint re-reads before it
// enters native.
func setCodexUnread(wire *roomtest.Wire, body string) {
	wire.Set("room", "GET", "/v1/members/"+codexFixtureMember+"/inbox/summary", roomtest.Reply{Status: http.StatusOK, Body: body})
	wire.Set("room", "GET", "/v1/members/"+codexFixtureMember+"/inbox", roomtest.Reply{Status: http.StatusOK, Body: `{"messages":[],"notices":[],"has_more":false,"next_after_sequence":0,"unread_total":1,"unread_priority":0,"unread_notices":0}`})
	wire.Set("room", "GET", "/v1/members/"+codexFixtureMember+"/delivery-fence", roomtest.Reply{Status: http.StatusOK, Body: `{"fence":{"state":"released"}}`})
}

const codexOneUnread = `{"unread_total":1,"unread_priority":0,"unread_notices":0,"senders":[{"member_id":"mem_sender","label":"Sender"}],"priority_ids":[],"more":false}`

func TestCodexManagedMailboxWakeRoutesAndFreshNativeIDs(t *testing.T) {
	var calls []codexWakeCall
	refuseSteer, uncertainSteer := false, false
	driver := codexWakeDriver{execute: func(_ context.Context, method, id, text string) (ManagedDriverResponse, error) {
		calls = append(calls, codexWakeCall{method, id, text})
		if method == SteerMethodID && refuseSteer {
			return ManagedDriverResponse{}, &ManagedDriverError{DefiniteNoEffect: true}
		}
		if method == SteerMethodID && uncertainSteer {
			return ManagedDriverResponse{}, &ManagedDriverError{OutcomeUnknown: true}
		}
		state := "turn_started"
		if method == SteerMethodID {
			state = "steered"
		}
		return ManagedDriverResponse{Outcome: "succeeded", ReceiptState: state,
			NativeThreadID: testThreadID, ActiveTurnID: testTurnID}, nil
	}}
	wire := newCodexWire()
	setCodexUnread(wire, codexOneUnread)
	room := testSharedCodexRoom(t, wire, driver)
	generation := room.SessionGeneration()
	ctx := connectorchat.Passive(context.Background())
	room.nativeActivity.Status = "busy"
	normal := codexTestWake(generation, "normal")
	if room.submitMailboxWake(ctx, normal) || len(calls) != 0 {
		t.Fatal("busy managed conversation started a normal wake")
	}
	priority := codexTestWake(generation, "priority")
	if !room.submitMailboxWake(ctx, priority) || len(calls) != 1 || calls[0].method != SteerMethodID {
		t.Fatalf("priority did not overtake waiting normal: %+v", calls)
	}
	room.nativeActivity.Status = "idle"
	if !room.submitMailboxWake(ctx, normal) || len(calls) != 2 || calls[1].method != StartTurnMethodID {
		t.Fatalf("normal did not start when idle: %+v", calls)
	}
	// Identical repeatable hints get fresh private native IDs, not a content
	// dedupe ledger. Neither successful call produces a core receipt.
	if !room.submitMailboxWake(ctx, codexTestWake(generation, "normal")) || len(calls) != 3 || calls[1].id == calls[2].id {
		t.Fatalf("repeat wake reused a native ID: %+v", calls)
	}
	for _, call := range calls {
		if !strings.HasPrefix(call.id, "inp_") || !strings.HasPrefix(call.text, "Teamup: 1 unread") || !strings.HasSuffix(call.text, ". Read inbox.") {
			t.Fatalf("native call is not a wake-up: %+v", call)
		}
	}
	room.nativeActivity.Status = "busy"
	refuseSteer = true
	fallback := codexTestWake(generation, "priority")
	reportsBeforeRefusal := countWakeReportRequests(wire.Requests())
	if room.submitMailboxWake(ctx, fallback) || !fallback.steerTried || len(calls) != 4 {
		t.Fatal("definite refused steer did not wait for idle")
	}
	if got := countWakeReportRequests(wire.Requests()); got != reportsBeforeRefusal {
		t.Fatalf("retryable refused steer reported a terminal result: reports=%d want=%d", got, reportsBeforeRefusal)
	}
	if room.submitMailboxWake(ctx, fallback) || len(calls) != 4 {
		t.Fatal("waiting wake repeatedly steered the busy turn")
	}
	room.nativeActivity.Status = "idle"
	if !room.submitMailboxWake(ctx, fallback) || len(calls) != 5 || calls[4].method != StartTurnMethodID {
		t.Fatalf("refused steer did not fall back to idle start: %+v", calls)
	}
	if got := countWakeReportRequests(wire.Requests()); got != reportsBeforeRefusal+1 {
		t.Fatalf("successful idle fallback reports=%d want=%d", got, reportsBeforeRefusal+1)
	}
	room.nativeActivity.Status = "busy"
	refuseSteer, uncertainSteer = false, true
	if !room.submitMailboxWake(ctx, codexTestWake(generation, "priority")) || len(calls) != 6 {
		t.Fatal("uncertain steer retained a recovery obligation")
	}
	for _, request := range wire.Requests() {
		if strings.Contains(request.Path, "deliver") && !strings.HasSuffix(request.Path, "/delivery-fence") || strings.Contains(request.Path, "acknowledge") || strings.Contains(request.Path, "seen") || request.Path == "/v1/evidence" {
			t.Fatalf("native hint fetched, claimed or acknowledged content: %+v", request)
		}
	}
}

func countWakeReportRequests(requests []roomtest.Request) int {
	count := 0
	for _, request := range requests {
		if request.Method == http.MethodPost && request.Path == "/v1/session/wake-reports" {
			count++
		}
	}
	return count
}

func TestCodexMailboxWakeRefusesRetiredGenerationAndCancellation(t *testing.T) {
	calls := 0
	driver := codexWakeDriver{execute: func(context.Context, string, string, string) (ManagedDriverResponse, error) {
		calls++
		return ManagedDriverResponse{}, nil
	}}
	wire := newCodexWire()
	wire.Set("room", "GET", "/v1/events", codexStreamWakeReply())
	room := testSharedCodexRoom(t, wire, driver)
	awaitCodexInitialStream(t, room)
	original := room.SessionGeneration()
	wire.Set("room", "GET", "/v1/members/"+codexFixtureMember+"/inbox/summary", roomtest.Reply{Status: http.StatusUnauthorized})
	if _, err := room.MailboxSummary(context.Background()); err == nil {
		t.Fatal("authorization loss succeeded")
	}
	waitCodex(t, func() bool { return room.SessionGeneration() > original }, "replacement did not attach")
	room.nativeActivity.Status = "idle"
	if !room.submitMailboxWake(context.Background(), codexTestWake(original, "normal")) || calls != 0 {
		t.Fatal("retired generation entered native")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if !room.submitMailboxWake(ctx, codexTestWake(room.SessionGeneration(), "normal")) || calls != 0 {
		t.Fatal("canceled wake entered native")
	}
	if err := room.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !room.submitMailboxWake(context.Background(), codexTestWake(room.SessionGeneration(), "normal")) || calls != 0 {
		t.Fatal("closed room entered native")
	}
}

func TestCodexBYOCQueuesOnlyTheMailboxSummary(t *testing.T) {
	root := t.TempDir()
	log := filepath.Join(root, "native-arguments")
	binary := filepath.Join(root, "codex")
	// Preserve each native argument, including whitespace, without using an
	// external runtime or a model. The queue receipt is only a local result.
	// This binary has no app-server, so a tracked item cannot be listed and the
	// second wake adds again.
	script := "#!/bin/sh\n[ \"$1\" = queue ] || exit 1\nprintf '%s\\n' \"$@\" >> '" + log + "'\nprintf 'Queued message test-submission for thread %s.\\n' \"$3\"\n"
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	wire := newCodexWire()
	setCodexUnread(wire, codexOneUnread)
	room := testSharedCodexRoom(t, wire, nil)
	room.codexBinary = binary
	for _, kind := range []string{"normal", "priority"} {
		pending := codexTestWake(room.SessionGeneration(), kind)
		if !room.submitMailboxWake(context.Background(), pending) {
			t.Fatal("BYOC unexpectedly waits for idle")
		}
	}
	arguments, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	// Both lines render the current summary, not the admission-time hint.
	line := "queue\n--thread\n" + testThreadID + "\n--message\nTeamup: 1 unread; from Sender. Read inbox.\n"
	if string(arguments) != line+line {
		t.Fatalf("native arguments = %q, want %q", arguments, line+line)
	}
	for _, request := range wire.Requests() {
		if strings.Contains(request.Path, "deliver") || (strings.Contains(request.Path, "inbox") && !strings.HasSuffix(request.Path, "/inbox/summary")) {
			t.Fatalf("queue hint touched content: %+v", request)
		}
	}
}

// A BYOC queue submission runs only after the active turn, so hints wait for
// the turn to end and are dropped when that turn read the mail.
func TestCodexBYOCWakeWaitsForTurnAndDropsReadMail(t *testing.T) {
	root := t.TempDir()
	log := filepath.Join(root, "native-arguments")
	binary := filepath.Join(root, "codex")
	script := "#!/bin/sh\nprintf '%s\\n' \"$5\" >> '" + log + "'\nprintf 'Queued message test-submission for thread %s.\\n' \"$3\"\n"
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	wire := newCodexWire()
	setCodexUnread(wire, codexOneUnread)
	room := testSharedCodexRoom(t, wire, nil)
	room.codexBinary = binary
	pending := codexTestWake(room.SessionGeneration(), "normal")
	room.nativeActivity.Status = "busy"
	if room.submitMailboxWake(context.Background(), pending) {
		t.Fatal("busy BYOC thread queued a hint behind its turn")
	}
	room.nativeActivity.Status = "idle"
	setCodexUnread(wire, `{"unread_total":0,"unread_priority":0,"unread_notices":0,"senders":[],"priority_ids":[],"more":false}`)
	if !room.submitMailboxWake(context.Background(), pending) {
		t.Fatal("idle BYOC thread kept a hint for read mail")
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Fatalf("a hint for read mail entered native: %v", err)
	}
	// An unknown activity (no rollout observed) does not withhold hints.
	room.nativeActivity.Status = "unknown"
	setCodexUnread(wire, codexOneUnread)
	if !room.submitMailboxWake(context.Background(), codexTestWake(room.SessionGeneration(), "normal")) {
		t.Fatal("unknown activity withheld a hint")
	}
	if text, err := os.ReadFile(log); err != nil || string(text) != "Teamup: 1 unread; from Sender. Read inbox.\n" {
		t.Fatalf("queued = %q %v", text, err)
	}
}

func TestCodexSSEWakeWaitsForPushAdmission(t *testing.T) {
	root := t.TempDir()
	log := filepath.Join(root, "wake")
	binary := filepath.Join(root, "codex")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nprintf '%s' \"$5\" > '"+log+"'\nprintf 'Queued message wake for thread %s.\\n' \"$3\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	wire := newCodexWire()
	reply := codexStreamWakeReply()
	// The following context event provides a server-visible barrier after
	// the client has processed the wake. It must still be buffered, not sent.
	reply.Body += "event: durable.event\ndata: {\"event_type\":\"channel.updated\"}\n\n"
	wire.Set("room", "GET", "/v1/events", reply)
	setCodexUnread(wire, `{"unread_total":1,"unread_priority":0,"unread_notices":0,"senders":[],"priority_ids":[],"more":false}`)
	room := testSharedCodexRoom(t, wire, nil)
	room.codexBinary = binary
	waitCodex(t, func() bool { return wire.Count("room", "GET", "/v1/snapshot") > 1 }, "wake stream barrier")
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Fatalf("wake entered native before promotion: %v", err)
	}
	if err := room.startPush(); err != nil {
		t.Fatal(err)
	}
	waitCodex(t, func() bool {
		text, err := os.ReadFile(log)
		return err == nil && string(text) == "Teamup: 1 unread. Read inbox."
	}, "buffered SSE wake did not enter queue after promotion")
	for _, request := range wire.Requests() {
		if strings.Contains(request.Path, "deliver") || (strings.Contains(request.Path, "inbox") && !strings.HasSuffix(request.Path, "/inbox/summary")) {
			t.Fatalf("wake pump fetched or acknowledged content: %+v", request)
		}
	}
}

type codexChannelWakes chan connectorchat.MailboxWake

func (source codexChannelWakes) NextMailboxWake(ctx context.Context) (connectorchat.MailboxWake, error) {
	select {
	case wake := <-source:
		return wake, nil
	case <-ctx.Done():
		return connectorchat.MailboxWake{}, ctx.Err()
	}
}

func sendCodexWake(t *testing.T, source codexChannelWakes, wake connectorchat.MailboxWake) {
	t.Helper()
	select {
	case source <- wake:
	case <-time.After(5 * time.Second):
		t.Fatal("wake reader did not accept frame")
	}
}

func receiveCodexWakeCall(t *testing.T, calls <-chan codexWakeCall) codexWakeCall {
	t.Helper()
	select {
	case call := <-calls:
		return call
	case <-time.After(5 * time.Second):
		t.Fatal("native wake did not arrive")
		return codexWakeCall{}
	}
}

// Priority steers a busy turn ahead of the waiting normal hint. The steer
// does not cover the normal hint: it still starts on idle with the mailbox
// as it is then.
func TestCodexMailboxWorkerPriorityOvertakesPendingNormal(t *testing.T) {
	calls := make(chan codexWakeCall, 2)
	var room *localRoom
	driver := codexWakeDriver{execute: func(_ context.Context, method, id, text string) (ManagedDriverResponse, error) {
		calls <- codexWakeCall{method, id, text}
		state := "turn_started"
		if method == SteerMethodID {
			state = "steered"
			// The worker owns status and this callback runs in that worker.
			// Moving idle here tests the retained normal slot deterministically.
			room.nativeActivity.Status = "idle"
		}
		return ManagedDriverResponse{Outcome: "succeeded", ReceiptState: state,
			NativeThreadID: testThreadID, ActiveTurnID: testTurnID}, nil
	}}
	wire := newCodexWire()
	setCodexUnread(wire, `{"unread_total":2,"unread_priority":1,"unread_notices":0,"senders":[],"priority_ids":["msg_priority"],"more":false}`)
	room = testSharedCodexRoom(t, wire, driver)
	room.nativeActivity.Status = "busy"
	room.lastStatusRefresh = time.Now()
	source := make(codexChannelWakes)
	done := make(chan struct{})
	if err := room.StartWorker(func(ctx context.Context) {
		defer close(done)
		room.mailboxWakes(ctx, source)
	}); err != nil {
		t.Fatal(err)
	}
	sendCodexWake(t, source, codexTestWake(room.SessionGeneration(), "normal").wake)
	sendCodexWake(t, source, codexTestWake(room.SessionGeneration(), "priority").wake)
	priority := receiveCodexWakeCall(t, calls)
	normal := receiveCodexWakeCall(t, calls)
	if priority.method != SteerMethodID || normal.method != StartTurnMethodID || priority.id == normal.id ||
		priority.text != "Teamup: 2 unread (1 priority); priority IDs: msg_priority. Read inbox." {
		t.Fatalf("native call order = %+v, %+v", priority, normal)
	}
	if err := room.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	roomtest.Await(t, done, "mailbox worker and reader exit")
}

func TestCodexMailboxWorkerCloseCancelsCallAndJoinsReader(t *testing.T) {
	entered := make(chan struct{})
	calls := make(chan codexWakeCall, 2)
	driver := codexWakeDriver{execute: func(ctx context.Context, method, id, text string) (ManagedDriverResponse, error) {
		calls <- codexWakeCall{method, id, text}
		close(entered)
		<-ctx.Done()
		return ManagedDriverResponse{}, ctx.Err()
	}}
	wire := newCodexWire()
	setCodexUnread(wire, codexOneUnread)
	room := testSharedCodexRoom(t, wire, driver)
	room.nativeActivity.Status = "idle"
	room.lastStatusRefresh = time.Now()
	source := make(codexChannelWakes)
	done := make(chan struct{})
	if err := room.StartWorker(func(ctx context.Context) {
		defer close(done)
		room.mailboxWakes(ctx, source)
	}); err != nil {
		t.Fatal(err)
	}
	sendCodexWake(t, source, codexTestWake(room.SessionGeneration(), "normal").wake)
	roomtest.Await(t, entered, "native wake entered")
	// The reader now holds a second frame while the single native boundary
	// is blocked. Close must cancel both, not enter this pending wake.
	sendCodexWake(t, source, codexTestWake(room.SessionGeneration(), "priority").wake)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := room.Close(ctx); err != nil {
		t.Fatal(err)
	}
	roomtest.Await(t, done, "canceled worker and reader")
	if len(calls) != 1 {
		t.Fatalf("close admitted another native call: %d", len(calls))
	}
}

// A room fenced while the passive content read is in flight never enters native.
func TestCodexWakeRetiredDuringSummaryNeverSubmits(t *testing.T) {
	calls := make(chan string, 1)
	driver := codexWakeDriver{execute: func(_ context.Context, _, _, text string) (ManagedDriverResponse, error) {
		calls <- text
		return ManagedDriverResponse{}, nil
	}}
	wire := newCodexWire()
	gate := wire.Gate()
	wire.Set("room", "GET", "/v1/members/"+codexFixtureMember+"/inbox", roomtest.Reply{Status: http.StatusOK, Body: `{"messages":[],"notices":[],"has_more":false,"next_after_sequence":0,"unread_total":1,"unread_priority":0,"unread_notices":0}`, Gate: gate})
	room := testSharedCodexRoom(t, wire, driver)
	room.nativeActivity.Status = "idle"
	pending := codexTestWake(room.SessionGeneration(), "normal")
	done := make(chan struct{})
	go func() { defer close(done); room.submitMailboxWake(context.Background(), pending) }()
	roomtest.Await(t, gate.Entered, "content requested")
	room.Fence()
	gate.Release()
	roomtest.Await(t, done, "submit returned")
	select {
	case text := <-calls:
		t.Fatalf("retired room submitted a wake-up: %q", text)
	default:
	}
}

func TestCodexPausedOwnMemberNeverReadsLegacyFenceOrSubmits(t *testing.T) {
	calls := make(chan string, 1)
	driver := codexWakeDriver{execute: func(_ context.Context, _, _, text string) (ManagedDriverResponse, error) {
		calls <- text
		return ManagedDriverResponse{}, nil
	}}
	wire := newCodexWire()
	room := testSharedCodexRoom(t, wire, driver)
	setCodexMailPaused(t, room, wire, true)
	room.nativeActivity.Status = "idle"
	room.submitMailboxWake(context.Background(), codexTestWake(room.SessionGeneration(), "normal"))
	select {
	case text := <-calls:
		t.Fatalf("paused member submitted: %q", text)
	default:
	}
	if count := wire.Count("room", "GET", "/v1/members/"+codexFixtureMember+"/delivery-fence"); count != 0 {
		t.Fatalf("legacy fence requests: %d", count)
	}
}
