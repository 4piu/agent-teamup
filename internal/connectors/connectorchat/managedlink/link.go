package managedlink

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/logrotate"
	"github.com/google/uuid"
)

const managedLinkMaximumFrame = 524288

var managedLinkTimeout = 30 * time.Second

var managedNoncePattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Launch is the host's environment, never room bootstrap authority.
type Launch struct{ Socket, Member, Nonce, Namespace, Subject string }

// FromEnvironment validates the complete launch before doing I/O.
func FromEnvironment(getenv func(string) string, namespace string, validSubject func(string) bool) (*Launch, error) {
	if getenv("TEAMUP_MANAGED_LINK") == "" {
		return nil, nil
	}
	variables := []string{"TEAMUP_MANAGED_LINK", "TEAMUP_MANAGED_MEMBER", "TEAMUP_MANAGED_NONCE", "TEAMUP_MANAGED_SUBJECT"}
	values := make([]string, len(variables))
	for i, variable := range variables {
		values[i] = getenv(variable)
		if values[i] == "" {
			return nil, fmt.Errorf("Managed start is missing %s.", variable)
		}
	}
	ns, subject, ok := strings.Cut(values[3], ":")
	launch := &Launch{Socket: values[0], Member: values[1], Nonce: values[2], Namespace: ns, Subject: subject}
	if !ok || ns != namespace || validSubject == nil || !validSubject(subject) || identity.Validate(launch.Member, "mem") != nil || !managedNoncePattern.MatchString(launch.Nonce) || !filepath.IsAbs(launch.Socket) || filepath.Clean(launch.Socket) != launch.Socket {
		return nil, errors.New("Managed start has invalid launch variables.")
	}
	return launch, nil
}

type managedLinkFrame struct {
	Type         string `json:"type"`
	Protocol     int    `json:"protocol,omitempty"`
	MemberID     string `json:"member_id,omitempty"`
	LaunchNonce  string `json:"launch_nonce,omitempty"`
	Room         string `json:"room,omitempty"`
	RequestID    string `json:"request_id,omitempty"`
	BatchID      string `json:"batch_id,omitempty"`
	Priority     string `json:"priority,omitempty"`
	Prompt       string `json:"prompt,omitempty"`
	ReceiptState string `json:"receipt_state,omitempty"`
	Reason       string `json:"reason,omitempty"`
}

// pendingLanding follows one landing: its land_result, then (once queued) the
// host's land_started or land_dropped, each delivered at most once.
type pendingLanding struct {
	id      string
	result  chan managedLinkFrame
	queued  bool
	settled chan managedLinkFrame
}

// managedLink has one reader and serializes writes. A single in-flight landing
// belongs to the shared delivery actor; this transport keeps no delivery ledger.
type Link struct {
	conn             *net.UnixConn
	writeMu          sync.Mutex
	mu               sync.Mutex
	pending          *pendingLanding
	done             chan struct{}
	readerDone       chan struct{}
	closeOnce        sync.Once
	stopCancellation func() bool
	routeID          string
	traceMu          sync.Mutex
	attempts         struct {
		batch string
		n     int
	}
	trace func(string)
}

func Open(ctx context.Context, launch Launch) (*Link, error) {
	if err := validateDriverSocket(launch.Socket); err != nil {
		return nil, err
	}
	connection, err := (&net.Dialer{}).DialContext(ctx, "unix", launch.Socket)
	if err != nil {
		return nil, err
	}
	conn := connection.(*net.UnixConn)
	link := &Link{routeID: localroom.NewRouteID("managed-link"), conn: conn, done: make(chan struct{}), readerDone: make(chan struct{})}
	link.stopCancellation = context.AfterFunc(ctx, func() { link.close("stopped") })
	failed := true
	defer func() {
		if failed {
			link.close("hello failed")
			link.stopCancellation()
		}
	}()
	if err = validateDriverPeerUID(conn); err != nil {
		return nil, err
	}
	helloCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if _, err = link.write(helloCtx, managedLinkFrame{Type: "hello", Protocol: 1, MemberID: launch.Member, LaunchNonce: launch.Nonce}); err != nil {
		return nil, err
	}
	deadline, _ := helloCtx.Deadline()
	if err = conn.SetReadDeadline(deadline); err != nil {
		return nil, err
	}
	reader := bufio.NewReaderSize(conn, managedLinkMaximumFrame+2)
	frame, err := readManagedLinkFrame(reader)
	if err != nil {
		return nil, err
	}
	if frame.Type == "refused" && (frame.Reason == "stale_launch" || frame.Reason == "unknown_member" || frame.Reason == "protocol") && frame == (managedLinkFrame{Type: "refused", Reason: frame.Reason}) {
		return nil, fmt.Errorf("Managed link refused: %s.", frame.Reason)
	}
	if frame != (managedLinkFrame{Type: "welcome", Protocol: 1}) {
		return nil, errors.New("Managed link sent an invalid welcome.")
	}
	if err = conn.SetReadDeadline(time.Time{}); err != nil {
		return nil, err
	}
	failed = false
	go link.read(reader)
	return link, nil
}

// errFrameNotRead is a link that ended before a whole frame arrived; the same
// words as errInvalidFrame, which a frame that arrived but is wrong gets.
var (
	errFrameNotRead = errors.New("Invalid managed link frame.")
	errInvalidFrame = errors.New("Invalid managed link frame.")
)

func readManagedLinkFrame(reader *bufio.Reader) (managedLinkFrame, error) {
	line, err := reader.ReadSlice('\n')
	if err != nil {
		return managedLinkFrame{}, errFrameNotRead
	}
	if len(line)-1 > managedLinkMaximumFrame || !utf8.Valid(line) {
		return managedLinkFrame{}, errInvalidFrame
	}
	decoder := json.NewDecoder(bytes.NewReader(line))
	decoder.DisallowUnknownFields()
	var frame managedLinkFrame
	if err = decoder.Decode(&frame); err != nil {
		return frame, errInvalidFrame
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		return frame, errInvalidFrame
	}
	return frame, nil
}

func (link *Link) read(reader *bufio.Reader) {
	defer close(link.readerDone)
	reason := "the host closed the link"
	defer func() { link.close(reason) }()
	for {
		frame, err := readManagedLinkFrame(reader)
		if err != nil {
			if err == errInvalidFrame {
				reason = "the host sent an invalid frame"
			}
			return
		}
		reason = "the host sent an invalid frame"
		switch frame.Type {
		case "land_result":
			valid := frame.ReceiptState == "queued" && frame.Reason == "" || frame.ReceiptState == "refused" && frame.Reason != ""
			if !valid || frame != (managedLinkFrame{Type: "land_result", RequestID: frame.RequestID, ReceiptState: frame.ReceiptState, Reason: frame.Reason}) {
				return
			}
			link.mu.Lock()
			pending := link.pending
			if pending == nil || pending.id != frame.RequestID {
				link.mu.Unlock()
				return
			}
			pending.queued = frame.ReceiptState == "queued"
			if !pending.queued {
				link.pending = nil
			}
			pending.result <- frame
			link.mu.Unlock()
		case "land_started", "land_dropped":
			// host.md §8: at most once per request, after its `queued`. One for
			// another or an already settled request is ignored.
			started := frame.Type == "land_started"
			if frame != (managedLinkFrame{Type: frame.Type, RequestID: frame.RequestID, Reason: frame.Reason}) || started == (frame.Reason != "") {
				return
			}
			link.mu.Lock()
			if pending := link.pending; pending != nil && pending.id == frame.RequestID && pending.queued {
				pending.queued = false
				pending.settled <- frame
			}
			link.mu.Unlock()
		default:
			return
		}
		reason = "the host closed the link"
	}
}

func (link *Link) close(reason string) {
	link.closeOnce.Do(func() {
		close(link.done)
		_ = link.conn.Close()
		link.traceLine("link down " + link.routeID + ": " + reason)
	})
}

// traceLine writes one delivery-trace line once the link is bound to a room
// (connector.md §5); it never blocks or fails delivery.
func (link *Link) traceLine(text string) {
	link.traceMu.Lock()
	trace := link.trace
	link.traceMu.Unlock()
	if trace != nil {
		trace(text)
	}
}

// Done closes when the managed host link ends.
func (link *Link) Done() <-chan struct{} { return link.done }

func (link *Link) Close() error {
	link.close("closed by the connector")
	link.stopCancellation()
	<-link.readerDone
	return nil
}

func (link *Link) write(ctx context.Context, frame managedLinkFrame) (bool, error) {
	encoded, err := json.Marshal(frame)
	if err != nil || len(encoded) > managedLinkMaximumFrame {
		return false, errors.New("Managed link frame is too large.")
	}
	encoded = append(encoded, '\n')
	link.writeMu.Lock()
	defer link.writeMu.Unlock()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	select {
	case <-link.done:
		return false, net.ErrClosed
	default:
	}
	deadline := time.Now().Add(managedLinkTimeout)
	if value, ok := ctx.Deadline(); ok && value.Before(deadline) {
		deadline = value
	}
	if err = link.conn.SetWriteDeadline(deadline); err != nil {
		return false, err
	}
	cancelled := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		_ = link.conn.SetWriteDeadline(time.Now())
		close(cancelled)
	})
	defer func() {
		if !stop() {
			<-cancelled
		}
	}()
	written := 0
	for written < len(encoded) {
		n, e := link.conn.Write(encoded[written:])
		written += n
		if e != nil || n == 0 {
			if e == nil {
				e = io.ErrShortWrite
			}
			link.close("write failed")
			return written > 0, e
		}
	}
	return true, nil
}

func (link *Link) Joined(ctx context.Context) error {
	_, err := link.write(ctx, managedLinkFrame{Type: "joined"})
	return err
}
func (link *Link) Status(ctx context.Context, room string) error {
	_, err := link.write(ctx, managedLinkFrame{Type: "status", Room: room})
	return err
}

func managedLandFrame(prompt connectorchat.Prompt, urgent bool, request string) managedLinkFrame {
	priority := "normal"
	if urgent {
		priority = "urgent"
	}
	return managedLinkFrame{Type: "land", RequestID: request, BatchID: prompt.BatchID, Priority: priority, Prompt: prompt.Text}
}

func (link *Link) land(ctx context.Context, prompt connectorchat.Prompt, urgent bool, appName string) localroom.DeliveryResult {
	attempt := link.nextAttempt(prompt.BatchID)
	taken := ctx
	ctx, cancel := context.WithTimeout(ctx, managedLinkTimeout)
	defer cancel()
	pending := &pendingLanding{id: uuid.NewString(), result: make(chan managedLinkFrame, 1), settled: make(chan managedLinkFrame, 1)}
	link.mu.Lock()
	if link.pending != nil {
		link.mu.Unlock()
		return localroom.DeliveryResult{Outcome: localroom.DeliveryRefused, Err: errors.New("Managed landing is already in flight.")}
	}
	link.pending = pending
	link.mu.Unlock()
	defer func() {
		link.mu.Lock()
		if link.pending == pending {
			link.pending = nil
		}
		link.mu.Unlock()
	}()
	frame := managedLandFrame(prompt, urgent, pending.id)
	link.traceLine(fmt.Sprintf("land %s attempt %d, %d bytes, %s", prompt.BatchID, attempt, frameSize(frame), frame.Priority))
	written, err := link.write(ctx, frame)
	if err != nil {
		outcome, word := localroom.DeliveryRefused, "refused"
		if written {
			outcome, word = localroom.DeliveryUncertain, "uncertain"
		}
		link.traceLine(fmt.Sprintf("land_result %s %s: the frame could not be written", prompt.BatchID, word))
		return localroom.DeliveryResult{Outcome: outcome, Err: err}
	}
	// `queued` only says the app holds the prompt. The landing is accepted when
	// the host reports a turn took it (SEENSTART B-1, B-4); until then it is in
	// flight, with no deadline (B-7).
	resolve := func(frame managedLinkFrame) localroom.DeliveryResult {
		link.traceLine(fmt.Sprintf("land_result %s %s%s", prompt.BatchID, frame.ReceiptState, reasonSuffix(frame.Reason)))
		if frame.ReceiptState == "queued" {
			return link.awaitTakeIn(taken, pending, prompt.BatchID)
		}
		return localroom.DeliveryResult{Outcome: localroom.DeliveryRefused, Err: fmt.Errorf("%s didn't accept the mail: %s", appName, frame.Reason)}
	}
	select {
	case frame := <-pending.result:
		return resolve(frame)
	case <-ctx.Done():
		link.close("no receipt in time")
	case <-link.done:
	}
	// A complete receipt already read is evidence even when the host closes
	// immediately after sending it, or cancellation races its publication.
	select {
	case frame := <-pending.result:
		return resolve(frame)
	default:
	}
	link.traceLine(fmt.Sprintf("land_result %s uncertain: no receipt before the link closed", prompt.BatchID))
	link.traceLine(fmt.Sprintf("land_dropped %s: the link closed before the landing receipt", prompt.BatchID))
	return localroom.DeliveryResult{Outcome: localroom.DeliveryUncertain, Err: errors.New("Managed link closed before the landing receipt.")}
}

// awaitTakeIn waits for the host's verdict on a queued landing. A drop, a lost
// link or the caller's cancellation leave the batch unaccepted, to be landed
// again once the worker is idle (B-5).
func (link *Link) awaitTakeIn(ctx context.Context, pending *pendingLanding, batch string) localroom.DeliveryResult {
	settle := func(frame managedLinkFrame) localroom.DeliveryResult {
		if frame.Type == "land_started" {
			// The delivery actor writes the acceptance row, with the watermark.
			return localroom.DeliveryResult{Outcome: localroom.DeliveryAccepted}
		}
		link.traceLine(fmt.Sprintf("land_dropped %s: %s", batch, logrotate.TraceText(frame.Reason)))
		return localroom.DeliveryResult{Outcome: localroom.DeliveryNotTaken, Err: errors.New(frame.Reason)}
	}
	select {
	case frame := <-pending.settled:
		return settle(frame)
	case <-ctx.Done():
		link.traceLine(fmt.Sprintf("land_dropped %s: the connector stopped waiting", batch))
		return localroom.DeliveryResult{Outcome: localroom.DeliveryUncertain, Err: ctx.Err()}
	case <-link.done:
	}
	select {
	case frame := <-pending.settled:
		return settle(frame)
	default:
	}
	link.traceLine(fmt.Sprintf("land_dropped %s: the link closed before the message was taken in", batch))
	return localroom.DeliveryResult{Outcome: localroom.DeliveryUncertain, Err: errors.New("Managed link closed before the message was taken in.")}
}

type managedDeliveryPort struct {
	link          *Link
	room          interface{ OwnMember() connectorchat.Member }
	name, appName string
}

// A re-landing keeps the batch and counts the next attempt (SEENSTART B-5).
func (port *managedDeliveryPort) RouteID() string             { return port.link.routeID }
func (*managedDeliveryPort) ReplayMode() localroom.ReplayMode { return localroom.ReplaySameID }
func (port *managedDeliveryPort) Name() string                { return port.name }
func (*managedDeliveryPort) Capacity() int64                  { return managedLinkMaximumFrame }
func (*managedDeliveryPort) EncodedSize(prompt connectorchat.Prompt) int {
	encoded, _ := json.Marshal(managedLandFrame(prompt, false, "00000000-0000-4000-8000-000000000000"))
	return len(encoded)
}
func (port *managedDeliveryPort) ReportMailWaiting(ctx context.Context) error {
	_, err := port.link.write(ctx, managedLinkFrame{Type: "mail_waiting"})
	return err
}

func (port *managedDeliveryPort) State() localroom.DeliveryAppState {
	worker := port.room.OwnMember().Worker
	return localroom.DeliveryAppState{Busy: worker == nil || worker.State != "running" || worker.SubState == nil || *worker.SubState != "idle", CanSteer: false}
}
func (port *managedDeliveryPort) Submit(ctx context.Context, prompt connectorchat.Prompt, urgent bool) localroom.DeliveryResult {
	return port.link.land(ctx, prompt, urgent, port.appName)
}
func (*managedDeliveryPort) Lookup(context.Context, connectorchat.LandingBatch) localroom.DeliveryResult {
	return localroom.DeliveryResult{Outcome: localroom.DeliveryRefused}
}

func (link *Link) Port(room interface{ OwnMember() connectorchat.Member }, name, appName string) localroom.DeliveryPort {
	if tracer, ok := room.(interface{ Trace(string) }); ok {
		link.traceMu.Lock()
		link.trace = tracer.Trace
		link.traceMu.Unlock()
		link.traceLine("link up " + link.routeID)
		select {
		case <-link.done:
			link.traceLine("link down " + link.routeID + ": closed before it was bound to the room")
		default:
		}
	}
	return &managedDeliveryPort{link: link, room: room, name: name, appName: appName}
}

func frameSize(frame managedLinkFrame) int {
	encoded, _ := json.Marshal(frame)
	return len(encoded) + 1
}

func reasonSuffix(reason string) string {
	if reason == "" {
		return ""
	}
	return ": " + logrotate.TraceText(reason)
}

// nextAttempt counts the landings of one batch on this link, for the trace.
func (link *Link) nextAttempt(batch string) int {
	link.mu.Lock()
	defer link.mu.Unlock()
	if link.attempts.batch != batch {
		link.attempts.batch, link.attempts.n = batch, 0
	}
	link.attempts.n++
	return link.attempts.n
}
