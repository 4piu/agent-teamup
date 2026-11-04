package managedlink

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

const testSubjectID = "00000000-0000-4000-8000-000000000001"
const testManagedMember = "mem_00000000000000000000000000"

func TestFromEnvironment(t *testing.T) {
	valid := map[string]string{
		"TEAMUP_MANAGED_LINK":    "/var/tmp/link.sock",
		"TEAMUP_MANAGED_MEMBER":  testManagedMember,
		"TEAMUP_MANAGED_NONCE":   strings.Repeat("a", 64),
		"TEAMUP_MANAGED_SUBJECT": "example:" + testSubjectID,
	}
	parse := func(env map[string]string) (*Launch, error) {
		return FromEnvironment(func(k string) string { return env[k] }, "example", func(v string) bool { return v == testSubjectID })
	}
	if got, err := parse(nil); got != nil || err != nil {
		t.Fatalf("unmanaged: %v, %v", got, err)
	}
	if got, err := parse(valid); err != nil || got.Namespace != "example" || got.Subject != testSubjectID {
		t.Fatalf("valid: %v, %v", got, err)
	}
	for key := range valid {
		if key == "TEAMUP_MANAGED_LINK" {
			continue
		}
		t.Run(key, func(t *testing.T) {
			env := make(map[string]string)
			for k, v := range valid {
				env[k] = v
			}
			delete(env, key)
			if _, err := parse(env); err == nil || err.Error() != "Managed start is missing "+key+"." {
				t.Fatalf("missing: %v", err)
			}
		})
	}
	for key, value := range map[string]string{
		"TEAMUP_MANAGED_LINK":    "/var/tmp/../link.sock",
		"TEAMUP_MANAGED_MEMBER":  "invalid",
		"TEAMUP_MANAGED_NONCE":   strings.Repeat("A", 64),
		"TEAMUP_MANAGED_SUBJECT": "other:" + testSubjectID,
	} {
		env := make(map[string]string)
		for k, v := range valid {
			env[k] = v
		}
		env[key] = value
		if _, err := parse(env); err == nil || err.Error() != "Managed start has invalid launch variables." {
			t.Fatalf("invalid %s: %v", key, err)
		}
	}
}

func managedLinkServer(t *testing.T, serve func(*net.UnixConn)) Launch {
	t.Helper()
	dir, err := os.MkdirTemp(os.TempDir(), "ml-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "link.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var conn *net.UnixConn
	done := make(chan struct{})
	go func() {
		defer close(done)
		c, err := listener.AcceptUnix()
		if err != nil {
			return
		}
		mu.Lock()
		conn = c
		mu.Unlock()
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(5 * time.Second))
		serve(c)
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		mu.Lock()
		if conn != nil {
			_ = conn.Close()
		}
		mu.Unlock()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("managed link fixture did not stop")
		}
	})
	return Launch{Socket: path, Member: testManagedMember, Nonce: strings.Repeat("a", 64), Subject: testSubjectID}
}

func acceptManagedHello(t *testing.T, c net.Conn, welcome string) (*json.Decoder, *json.Encoder) {
	t.Helper()
	decoder, encoder := json.NewDecoder(c), json.NewEncoder(c)
	var hello map[string]any
	if err := decoder.Decode(&hello); err != nil {
		t.Errorf("hello: %v", err)
		return nil, nil
	}
	want := map[string]any{"type": "hello", "protocol": float64(1), "member_id": testManagedMember, "launch_nonce": strings.Repeat("a", 64)}
	if !reflect.DeepEqual(hello, want) {
		t.Errorf("hello=%v", hello)
	}
	if _, err := io.WriteString(c, welcome+"\n"); err != nil {
		t.Errorf("welcome: %v", err)
		return nil, nil
	}
	return decoder, encoder
}

func TestManagedLinkProtocolAndLandingReceipt(t *testing.T) {
	prompt := connectorchat.Prompt{BatchID: "bat_00000000000000000000000000", Text: strings.Repeat("mail \"内容\"\n", 30000)}
	frames := make(chan map[string]any, 5)
	launch := managedLinkServer(t, func(c *net.UnixConn) {
		decoder, encoder := acceptManagedHello(t, c, `{"type":"welcome","protocol":1}`)
		if decoder == nil {
			return
		}
		for {
			var frame map[string]any
			if decoder.Decode(&frame) != nil {
				return
			}
			frames <- frame
			if frame["type"] == "land" {
				_ = encoder.Encode(map[string]any{"type": "land_result", "request_id": frame["request_id"], "receipt_state": "queued"})
				_ = encoder.Encode(map[string]any{"type": "land_started", "request_id": frame["request_id"]})
				return // closing immediately must not discard the complete receipt or take-in
			}
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	link, err := Open(ctx, launch)
	if err != nil {
		t.Fatal(err)
	}
	defer link.Close()
	if err = link.Joined(ctx); err != nil {
		t.Fatal(err)
	}
	if err = link.Status(ctx, "connected"); err != nil {
		t.Fatal(err)
	}
	if err = link.Status(ctx, "lost"); err != nil {
		t.Fatal(err)
	}
	port := &managedDeliveryPort{link: link}
	if port.EncodedSize(prompt) > int(port.Capacity()) || len(prompt.Text) < 320<<10 {
		t.Fatal("fixture does not exercise the documented capacity")
	}
	if result := port.Submit(ctx, prompt, true); result.Outcome != localroom.DeliveryAccepted {
		t.Fatalf("receipt=%+v", result)
	}
	for _, want := range []map[string]any{{"type": "joined"}, {"type": "status", "room": "connected"}, {"type": "status", "room": "lost"}} {
		if got := <-frames; !reflect.DeepEqual(got, want) {
			t.Fatalf("frame=%v want=%v", got, want)
		}
	}
	land := <-frames
	if len(land) != 5 || land["type"] != "land" || land["priority"] != "urgent" || land["batch_id"] != prompt.BatchID || land["prompt"] != prompt.Text {
		t.Fatal("landing changed prompt, batch or protocol envelope")
	}
	if id, ok := land["request_id"].(string); !ok || len(id) != 36 {
		t.Fatalf("request ID=%v", land["request_id"])
	}
	if port.Lookup(ctx, connectorchat.LandingBatch{}).Outcome != localroom.DeliveryRefused {
		t.Fatal("invented restart evidence")
	}
}

func TestManagedLinkRefusalsAndUncertainty(t *testing.T) {
	for _, test := range []struct {
		name, reply string
		want        localroom.DeliveryOutcome
	}{
		{"refused", `{"type":"land_result","request_id":"MATCH","receipt_state":"refused","reason":"input closed"}`, localroom.DeliveryRefused},
		{"wrong correlation", `{"type":"land_result","request_id":"00000000-0000-4000-8000-000000000000","receipt_state":"queued"}`, localroom.DeliveryUncertain},
		{"unknown type", `{"type":"status","room":"connected"}`, localroom.DeliveryUncertain},
		{"queued with reason", `{"type":"land_result","request_id":"MATCH","receipt_state":"queued","reason":"invalid"}`, localroom.DeliveryUncertain},
		{"lost receipt", "", localroom.DeliveryUncertain},
	} {
		t.Run(test.name, func(t *testing.T) {
			attempts := make(chan struct{}, 1)
			launch := managedLinkServer(t, func(c *net.UnixConn) {
				d, _ := acceptManagedHello(t, c, `{"type":"welcome","protocol":1}`)
				if d == nil {
					return
				}
				var land map[string]any
				if d.Decode(&land) != nil {
					return
				}
				attempts <- struct{}{}
				_, _ = io.WriteString(c, strings.ReplaceAll(test.reply, "MATCH", land["request_id"].(string))+"\n")
			})
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			link, err := Open(ctx, launch)
			if err != nil {
				t.Fatal(err)
			}
			result := link.land(ctx, connectorchat.Prompt{BatchID: "bat_one", Text: "mail"}, false, "Example")
			link.Close()
			<-attempts
			if result.Outcome != test.want || result.Err == nil {
				t.Fatalf("result=%+v", result)
			}
		})
	}
}

func TestManagedLinkRefusedHelloNeverAttaches(t *testing.T) {
	launch := managedLinkServer(t, func(c *net.UnixConn) { _, _ = acceptManagedHello(t, c, `{"type":"refused","reason":"stale_launch"}`) })
	if link, err := Open(context.Background(), launch); link != nil || err == nil || strings.Contains(err.Error(), launch.Nonce) {
		t.Fatalf("link=%v err=%v", link, err)
	}
}

func TestManagedLinkUnknownFrameClosesWhileIdle(t *testing.T) {
	launch := managedLinkServer(t, func(c *net.UnixConn) {
		d, _ := acceptManagedHello(t, c, `{"type":"welcome","protocol":1}`)
		if d == nil {
			return
		}
		_, _ = io.WriteString(c, "{\"type\":\"unknown\"}\n")
		var frame any
		_ = d.Decode(&frame)
	})
	link, err := Open(context.Background(), launch)
	if err != nil {
		t.Fatal(err)
	}
	defer link.Close()
	select {
	case <-link.done:
	case <-time.After(time.Second):
		t.Fatal("unknown frame left link open")
	}
}

func TestManagedLinkLandingCancellationClosesWithoutRetry(t *testing.T) {
	seen := make(chan struct{})
	closed := make(chan struct{})
	launch := managedLinkServer(t, func(c *net.UnixConn) {
		d, _ := acceptManagedHello(t, c, `{"type":"welcome","protocol":1}`)
		if d == nil {
			return
		}
		var frame any
		if d.Decode(&frame) != nil {
			return
		}
		close(seen)
		if err := d.Decode(&frame); !errors.Is(err, io.EOF) {
			t.Errorf("cancelled link remained open: %v", err)
		}
		close(closed)
	})
	link, err := Open(context.Background(), launch)
	if err != nil {
		t.Fatal(err)
	}
	defer link.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan localroom.DeliveryResult, 1)
	go func() {
		done <- link.land(ctx, connectorchat.Prompt{BatchID: "bat_one", Text: "mail"}, false, "Example")
	}()
	<-seen
	cancel()
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("client did not close the cancelled landing")
	}
	select {
	case result := <-done:
		if result.Outcome != localroom.DeliveryUncertain {
			t.Fatalf("result=%+v", result)
		}
	case <-time.After(time.Second):
		t.Fatal("cancel did not stop landing")
	}
}

func TestManagedLinkFrameBoundsAndUTF8(t *testing.T) {
	for _, raw := range []string{
		`{"type":"welcome","protocol":1,"extra":true}` + "\n",
		`{"type":"welcome","protocol":1} {}` + "\n",
		"{\"type\":\"\xff\"}\n",
		strings.Repeat(" ", managedLinkMaximumFrame) + "{}\n",
	} {
		if _, err := readManagedLinkFrame(bufio.NewReaderSize(strings.NewReader(raw), managedLinkMaximumFrame+2)); err == nil {
			t.Fatal("invalid frame accepted")
		}
	}
}

type managedMemberRoom struct{ member connectorchat.Member }

func (r *managedMemberRoom) OwnMember() connectorchat.Member { return r.member }
func TestManagedDeliveryGateUsesHostWorkerState(t *testing.T) {
	idle, busy := "idle", "busy"
	room := &managedMemberRoom{}
	port := &managedDeliveryPort{room: room}
	for _, test := range []struct {
		worker *connectorchat.MemberWorker
		busy   bool
	}{
		{nil, true}, {&connectorchat.MemberWorker{State: "starting"}, true},
		{&connectorchat.MemberWorker{State: "running", SubState: &busy}, true},
		{&connectorchat.MemberWorker{State: "running", SubState: &idle}, false},
	} {
		room.member.Worker = test.worker
		if state := port.State(); state.Busy != test.busy || state.CanSteer {
			t.Fatalf("state=%+v", state)
		}
	}
}

// takeInServer answers each landing with `queued`, then runs after(c, encoder,
// requestID) so a test chooses what the host does next.
func takeInServer(t *testing.T, after func(c *net.UnixConn, enc *json.Encoder, d *json.Decoder, id string)) Launch {
	return managedLinkServer(t, func(c *net.UnixConn) {
		d, enc := acceptManagedHello(t, c, `{"type":"welcome","protocol":1}`)
		if d == nil {
			return
		}
		var land map[string]any
		if d.Decode(&land) != nil {
			return
		}
		id := land["request_id"].(string)
		_ = enc.Encode(map[string]any{"type": "land_result", "request_id": id, "receipt_state": "queued"})
		after(c, enc, d, id)
	})
}

func submitAsync(t *testing.T, launch Launch) (*Link, <-chan localroom.DeliveryResult, context.CancelFunc) {
	t.Helper()
	link, err := Open(context.Background(), launch)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { link.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	done := make(chan localroom.DeliveryResult, 1)
	go func() {
		done <- link.land(ctx, connectorchat.Prompt{BatchID: "bat_one", Text: "mail"}, false, "Example")
	}()
	return link, done, cancel
}

// host.md §8 / SEENSTART B-1, B-4: `queued` only says the app has the prompt;
// the landing is accepted when the host reports it taken into a turn.
func TestManagedLandingIsAcceptedOnlyWhenTheAppTakesItIn(t *testing.T) {
	release := make(chan struct{})
	launch := takeInServer(t, func(c *net.UnixConn, enc *json.Encoder, d *json.Decoder, id string) {
		<-release
		// A start for another request is ignored; the right one settles.
		_ = enc.Encode(map[string]any{"type": "land_started", "request_id": "00000000-0000-4000-8000-000000000000"})
		_ = enc.Encode(map[string]any{"type": "land_started", "request_id": id})
		_ = enc.Encode(map[string]any{"type": "land_dropped", "request_id": id, "reason": "late and ignored"})
		time.Sleep(200 * time.Millisecond)
	})
	_, done, _ := submitAsync(t, launch)
	select {
	case r := <-done:
		t.Fatalf("settled on queued alone: %+v", r)
	case <-time.After(300 * time.Millisecond):
	}
	close(release)
	select {
	case r := <-done:
		if r.Outcome != localroom.DeliveryAccepted || r.Err != nil {
			t.Fatalf("result=%+v", r)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("land_started did not settle the landing")
	}
}

// B-5: a drop or a closed link leaves the batch unaccepted, to be landed again.
// A drop is a definite "not taken"; a lost link is uncertain (SCALECONN R-6).
func TestManagedLandingDroppedOrLostLinkIsNeverAccepted(t *testing.T) {
	for _, tc := range []struct {
		name   string
		after  func(c *net.UnixConn, enc *json.Encoder, d *json.Decoder, id string)
		reason string
		want   localroom.DeliveryOutcome
	}{
		{"dropped", func(c *net.UnixConn, enc *json.Encoder, d *json.Decoder, id string) {
			_ = enc.Encode(map[string]any{"type": "land_dropped", "request_id": id, "reason": "Example needs you."})
			time.Sleep(200 * time.Millisecond)
		}, "Example needs you.", localroom.DeliveryNotTaken},
		{"link closed after queued", func(c *net.UnixConn, enc *json.Encoder, d *json.Decoder, id string) { c.Close() }, "", localroom.DeliveryUncertain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, done, _ := submitAsync(t, takeInServer(t, tc.after))
			select {
			case r := <-done:
				if r.Outcome != tc.want || r.Err == nil || !strings.Contains(r.Err.Error(), tc.reason) {
					t.Fatalf("result=%+v", r)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("landing never settled")
			}
		})
	}
}

// B-7: no take-in deadline. The link stays open and the caller's context alone
// ends the wait, without closing the link.
func TestManagedLandingWaitsPastTheReceiptWindowUntilCancelled(t *testing.T) {
	window := managedLinkTimeout
	managedLinkTimeout = 100 * time.Millisecond
	t.Cleanup(func() { managedLinkTimeout = window })
	launch := takeInServer(t, func(c *net.UnixConn, enc *json.Encoder, d *json.Decoder, id string) { time.Sleep(2 * time.Second) })
	link, done, cancel := submitAsync(t, launch)
	select {
	case r := <-done:
		t.Fatalf("settled within the receipt window's reach: %+v", r)
	case <-time.After(600 * time.Millisecond):
	}
	cancel()
	select {
	case r := <-done:
		if r.Outcome != localroom.DeliveryUncertain {
			t.Fatalf("result=%+v", r)
		}
	case <-time.After(time.Second):
		t.Fatal("cancel did not end the wait")
	}
	select {
	case <-link.Done():
		t.Fatal("cancelling the wait closed the link")
	default:
	}
}

// B-5: the same batch is landed again, with its next attempt.
func TestManagedPortReplaysTheSameBatchID(t *testing.T) {
	if (&managedDeliveryPort{}).ReplayMode() != localroom.ReplaySameID {
		t.Fatal("a re-landing must keep the batch ID")
	}
}

// Frames the host must not send are a protocol error, as before.
func TestManagedLinkRejectsMalformedTakeInFrames(t *testing.T) {
	for name, frame := range map[string]map[string]any{
		"started with a reason":    {"type": "land_started", "request_id": "x", "reason": "no"},
		"dropped without a reason": {"type": "land_dropped", "request_id": "x"},
	} {
		t.Run(name, func(t *testing.T) {
			launch := takeInServer(t, func(c *net.UnixConn, enc *json.Encoder, d *json.Decoder, id string) {
				frame["request_id"] = id
				_ = enc.Encode(frame)
				time.Sleep(200 * time.Millisecond)
			})
			_, done, _ := submitAsync(t, launch)
			select {
			case r := <-done:
				if r.Outcome != localroom.DeliveryUncertain {
					t.Fatalf("result=%+v", r)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("malformed frame left the landing waiting")
			}
		})
	}
}

func expectUnsettled(t *testing.T, done <-chan localroom.DeliveryResult, why string) {
	t.Helper()
	select {
	case r := <-done:
		t.Fatalf("%s: %+v", why, r)
	case <-time.After(300 * time.Millisecond):
	}
}

// A-6: a take-in frame for another request never settles the landing; the
// right one does, and a repeat for it is ignored without closing the link.
func TestManagedLandingIgnoresTakeInForAnotherRequest(t *testing.T) {
	release := make(chan struct{})
	launch := takeInServer(t, func(c *net.UnixConn, enc *json.Encoder, d *json.Decoder, id string) {
		other := "00000000-0000-4000-8000-000000000000"
		_ = enc.Encode(map[string]any{"type": "land_started", "request_id": other})
		_ = enc.Encode(map[string]any{"type": "land_dropped", "request_id": other, "reason": "not ours"})
		<-release
		_ = enc.Encode(map[string]any{"type": "land_started", "request_id": id})
		_ = enc.Encode(map[string]any{"type": "land_started", "request_id": id})
		time.Sleep(500 * time.Millisecond)
	})
	link, done, _ := submitAsync(t, launch)
	expectUnsettled(t, done, "settled by a frame for another request")
	close(release)
	select {
	case r := <-done:
		if r.Outcome != localroom.DeliveryAccepted {
			t.Fatalf("result=%+v", r)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("land_started for the request did not settle it")
	}
	select {
	case <-link.Done():
		t.Fatal("a repeated land_started closed the link")
	case <-time.After(300 * time.Millisecond):
	}
}

// B-1/I-1: a take-in frame that arrives before `queued` is ignored.
func TestManagedLandingIgnoresTakeInBeforeQueued(t *testing.T) {
	release := make(chan struct{})
	launch := managedLinkServer(t, func(c *net.UnixConn) {
		d, enc := acceptManagedHello(t, c, `{"type":"welcome","protocol":1}`)
		if d == nil {
			return
		}
		var land map[string]any
		if d.Decode(&land) != nil {
			return
		}
		id := land["request_id"].(string)
		_ = enc.Encode(map[string]any{"type": "land_started", "request_id": id})
		_ = enc.Encode(map[string]any{"type": "land_result", "request_id": id, "receipt_state": "queued"})
		<-release
		_ = enc.Encode(map[string]any{"type": "land_started", "request_id": id})
		time.Sleep(300 * time.Millisecond)
	})
	_, done, _ := submitAsync(t, launch)
	expectUnsettled(t, done, "settled by a land_started sent before queued")
	close(release)
	select {
	case r := <-done:
		if r.Outcome != localroom.DeliveryAccepted {
			t.Fatalf("result=%+v", r)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("land_started after queued did not settle it")
	}
}

// host.md §8: at most one take-in verdict per request. A second frame for a
// settled request is dropped, so it can never fill the verdict slot.
func TestManagedLinkTakesOnlyTheFirstVerdictPerRequest(t *testing.T) {
	armed := make(chan struct{})
	launch := managedLinkServer(t, func(c *net.UnixConn) {
		d, enc := acceptManagedHello(t, c, `{"type":"welcome","protocol":1}`)
		if d == nil {
			return
		}
		<-armed
		_ = enc.Encode(map[string]any{"type": "land_started", "request_id": "req"})
		_ = enc.Encode(map[string]any{"type": "land_dropped", "request_id": "req", "reason": "late"})
		// An unknown land_result ends the link, which shows both frames were read.
		_ = enc.Encode(map[string]any{"type": "land_result", "request_id": "none", "receipt_state": "queued"})
		time.Sleep(time.Second)
	})
	link, err := Open(context.Background(), launch)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { link.Close() })
	pending := &pendingLanding{id: "req", queued: true, settled: make(chan managedLinkFrame, 1)}
	link.mu.Lock()
	link.pending = pending
	link.mu.Unlock()
	close(armed)
	select {
	case <-link.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("the reader stopped reading after a second verdict")
	}
	if len(pending.settled) != 1 || (<-pending.settled).Type != "land_started" {
		t.Fatal("the first verdict was not the only one kept")
	}
}
