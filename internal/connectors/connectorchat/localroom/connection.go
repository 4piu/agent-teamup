package localroom

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/localruntime"
)

type connectionState uint8

const (
	connectionConnecting connectionState = iota
	connectionConnected
	connectionReconnecting
	connectionStopped
)

type connectionSignal struct {
	generation uint64
	trigger    string
}
type connectionFrame struct {
	generation uint64
	event      serverEvent
	err        error
}

var errRoomUnreachable = errors.New("The room isn't reachable right now. Try again.")

// Distinct internal receipt fence, with the frozen safe text at the tool edge.
var errSessionRetired = fmt.Errorf("%w", errRoomUnreachable)

func (room *Room) broadcastConnectionLocked() {
	if room.connectionChanged != nil {
		close(room.connectionChanged)
	}
	room.connectionChanged = make(chan struct{})
}

// awaitConnected admits no work on retained/retired authority. The one wake
// requests an immediate actor attempt; callers never bootstrap themselves.
func (room *Room) awaitConnected(ctx context.Context) error {
	wait, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	requested := false
	for {
		room.mu.Lock()
		if room.closed {
			room.mu.Unlock()
			return room.closedErr()
		}
		if room.connectionState == connectionConnected && room.connected && room.session.handle != "" {
			room.mu.Unlock()
			return nil
		}
		if room.connectionChanged == nil {
			room.connectionChanged = make(chan struct{})
		}
		if room.attemptNow == nil {
			room.attemptNow = make(chan struct{}, 1)
		}
		changed := room.connectionChanged
		if !requested {
			room.foregroundPending = true
			select {
			case room.attemptNow <- struct{}{}:
			default:
			}
			requested = true
		}
		room.mu.Unlock()
		select {
		case <-changed:
		case <-wait.Done():
			if err := room.closedErr(); err != nil {
				return err
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return errRoomUnreachable
		}
	}
}

func (room *Room) takeForegroundRequest() bool {
	room.mu.Lock()
	defer room.mu.Unlock()
	requested := room.foregroundPending
	room.foregroundPending = false
	if requested {
		select {
		case <-room.attemptNow:
		default:
		}
	}
	return requested
}

func (room *Room) holdIssuedSession(current session) bool {
	room.mu.Lock()
	defer room.mu.Unlock()
	if room.closed || current.generation != room.session.generation {
		return false
	}
	room.session = current
	return true
}

// While retrying an already-issued step, a foreground use performs discovery
// through Ensure and keeps the handle. The same actor then retries that step.
func (room *Room) ensureForeground(ctx context.Context, current *session) error {
	if !room.takeForegroundRequest() {
		return nil
	}
	connect := room.connectSession
	if connect == nil {
		connect = connectRoom
	}
	client, err := connect(connectorchat.Use(ctx), room.options)
	if err != nil {
		return err
	}
	old := current.client
	current.client = client
	if !room.holdIssuedSession(*current) {
		client.CloseIdleConnections()
		if err := room.closedErr(); err != nil {
			return err
		}
		return errSessionRetired
	}
	if old != nil && old != client {
		old.CloseIdleConnections()
	}
	return nil
}

type attachmentAction uint8

const (
	retryAttachmentStep attachmentAction = iota
	freshAttachment
	stopAttachment
)

// Failure precedence applies while attaching/opening, not to ordinary route
// retries. A refusal never falls through to a transport retry.
func attachmentFailureAction(err error) attachmentAction {
	if reconnectable(err) || serverStopping(err) {
		return freshAttachment
	}
	var failure *apiError
	if errors.As(err, &failure) {
		if failure.status >= 400 && failure.status < 500 {
			return stopAttachment
		}
		return retryAttachmentStep
	}
	if localruntime.IsRootRefusal(err) || terminalCause(err) != nil || errors.Is(err, ErrNotEnrolled) || errors.Is(err, ErrMemberDismissed) || errors.Is(err, ErrManagedOwned) || errors.Is(err, ErrReplaced) || errors.Is(err, ErrTeamupUpdated) || errors.Is(err, connectorchat.ErrPinConflict) || errors.Is(err, errResponseInvalid) || errors.Is(err, errResponseTooLarge) || errors.Is(err, errClosed) {
		return stopAttachment
	}
	return retryAttachmentStep
}

func (room *Room) attachmentFailure(err error) error {
	if attachmentFailureAction(err) == stopAttachment {
		cause := terminalCause(err)
		if cause == nil {
			cause = err
		}
		room.markFenced(cause)
		fmt.Fprintln(os.Stderr, cause)
		return room.closedErr()
	}
	return err
}

func (room *Room) retireGeneration() bool {
	room.mu.Lock()
	defer room.mu.Unlock()
	if room.closed {
		return false
	}
	if room.eventsCancel != nil {
		room.eventsCancel()
		room.eventsCancel = nil
	}
	room.eventsWatch++
	room.connected, room.eventsConnected = false, false
	room.eventsGeneration = 0
	if room.session.generation == 0 || room.connectionReady != nil {
		room.connectionState = connectionConnecting
	} else {
		room.connectionState = connectionReconnecting
	}
	// Advance before bootstrap, including failed attempts. Retained authority
	// lives in attachment; an old handle cannot be used by a new-generation call.
	room.session = session{generation: room.session.generation + 1}
	room.broadcastConnectionLocked()
	return true
}

func (room *Room) signalConnection(generation uint64, trigger string) {
	room.mu.RLock()
	defer room.mu.RUnlock()
	if room.closed || room.connectionState != connectionConnected || !room.connected || room.session.generation != generation {
		return
	}
	select {
	case room.connectionSignal <- connectionSignal{generation: generation, trigger: trigger}:
	default:
	}
}

func (room *Room) waitConnectionRetry(ctx context.Context) error {
	delay := room.nextConnectionBackoff()
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	case <-room.attemptNow:
		return nil
	}
}

func (room *Room) retryAttachmentStep(ctx context.Context, current *session, step func(context.Context, session) error) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := room.ensureForeground(ctx, current)
		if err == nil {
			err = step(ctx, *current)
		}
		if err == nil {
			return nil
		}
		if attachmentFailureAction(err) != retryAttachmentStep {
			return room.attachmentFailure(err)
		}
		if err = room.waitConnectionRetry(ctx); err != nil {
			return err
		}
	}
}

func (room *Room) attachUntilReady(ctx context.Context, trigger string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if room.ctx != nil {
		stop := context.AfterFunc(room.ctx, cancel)
		defer stop()
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := room.establish(ctx, room.SessionGeneration(), trigger)
		trigger = ""
		if err == nil {
			return nil
		}
		if errors.Is(err, errClosed) {
			return err
		}
		if err = room.waitConnectionRetry(ctx); err != nil {
			return err
		}
	}
}

// connectionLoop is the sole lifetime owner of attach, stream open, retirement
// and stream observations. Readers only post immutable generation-tagged input.
// Its single slot holds a reconnect signal, never delivery work or a queue.
func (room *Room) connectionLoop(ctx context.Context) {
	announced := false
	observe := func(connected bool) {
		if announced == connected {
			return
		}
		announced = connected
		if room.options.OnConnection != nil {
			room.options.OnConnection(ctx, connected)
		}
	}
	defer observe(false)
	room.mu.Lock()
	if room.connectionSignal == nil {
		room.connectionSignal = make(chan connectionSignal, 1)
	}
	if room.attemptNow == nil {
		room.attemptNow = make(chan struct{}, 1)
	}
	room.mu.Unlock()
	for ctx.Err() == nil && !room.isClosed() {
		if room.currentSession().client == nil || !room.sessionConnected() && room.currentSession().handle == "" {
			if err := room.attachUntilReady(ctx, ""); err != nil {
				_ = room.finishFence()
				return
			}
		}
		current := room.currentSession()
		var stream io.ReadCloser
		var finish func()
		err := room.ensureForeground(ctx, &current)
		if err == nil {
			stream, finish, err = room.openEvents(ctx, current)
		}
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			action := attachmentFailureAction(err)
			if action == stopAttachment {
				room.attachmentFailure(err)
				_ = room.finishFence()
				return
			}
			if err := room.waitConnectionRetry(ctx); err != nil {
				return
			}
			if action == freshAttachment {
				if err := room.attachUntilReady(ctx, ""); err != nil {
					_ = room.finishFence()
					return
				}
			}
			continue
		}
		room.mu.Lock()
		if room.closed || room.session.generation != current.generation {
			room.mu.Unlock()
			stream.Close()
			finish()
			return
		}
		room.connectionState = connectionConnected
		room.connected, room.eventsConnected = true, true
		room.eventsGeneration = current.generation
		room.broadcastConnectionLocked()
		room.foregroundPending = false
		select {
		case <-room.attemptNow:
		default:
		}
		if room.connectionReady != nil {
			close(room.connectionReady)
			room.connectionReady = nil
		}
		room.mu.Unlock()
		observe(true)
		room.connectionRetryDelay = 0
		room.notifyDelivery("connect")
		frames := make(chan connectionFrame)
		readerCtx, cancelReader := context.WithCancel(ctx)
		room.group.Add(1)
		go func() {
			defer room.group.Done()
			err := readServerEvents(stream, func(event serverEvent) error {
				select {
				case frames <- connectionFrame{generation: current.generation, event: event}:
					return nil
				case <-readerCtx.Done():
					return readerCtx.Err()
				}
			})
			select {
			case frames <- connectionFrame{generation: current.generation, err: err}:
			case <-readerCtx.Done():
			}
		}()
		reconnect := false
		trigger := "the event stream ended"
		for !reconnect && ctx.Err() == nil && !room.isClosed() {
			select {
			case <-ctx.Done():
			case signal := <-room.connectionSignal:
				reconnect = signal.generation == current.generation
				if reconnect {
					trigger = signal.trigger
				}
			case frame := <-frames:
				if !room.IsCurrentSession(frame.generation) {
					continue
				}
				if frame.err != nil {
					reconnect = true
					continue
				}
				err := room.observeEvent(ctx, current, frame.event)
				if err != nil {
					if room.isClosed() {
						break
					}
					// A refresh/decoding refusal is not a transport failure
					// of this stream. Definite reconnect responses already
					// posted their generation-tagged signal in request handling.
					fmt.Fprintln(os.Stderr, err)
				}
			}
		}
		// Retirement precedes the next bootstrap. Cancel both the reader's send
		// and HTTP read; no old frame can execute while attach blocks.
		observe(false)
		cancelReader()
		stream.Close()
		finish()
		if room.isClosed() {
			_ = room.finishFence()
			return
		}
		if ctx.Err() != nil {
			return
		}
		if err := room.attachUntilReady(ctx, trigger); err != nil {
			_ = room.finishFence()
			return
		}
	}
}

// Each request's transport refuses a retired response before handing its body
// to a decoder. A reader also checks every read, fencing retirement mid-body.
type generationTransport struct {
	room       *Room
	generation uint64
	base       http.RoundTripper
}

func (transport generationTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if !transport.room.IsCurrentSession(transport.generation) {
		return nil, errSessionRetired
	}
	response, err := transport.base.RoundTrip(req)
	if !transport.room.IsCurrentSession(transport.generation) {
		if response != nil && response.Body != nil {
			response.Body.Close()
		}
		return nil, errSessionRetired
	}
	if err == nil {
		response.Body = generationBody{ReadCloser: response.Body, room: transport.room, generation: transport.generation}
	}
	return response, err
}

type generationBody struct {
	io.ReadCloser
	room       *Room
	generation uint64
}

func (body generationBody) Read(p []byte) (int, error) {
	if !body.room.IsCurrentSession(body.generation) {
		return 0, errSessionRetired
	}
	n, err := body.ReadCloser.Read(p)
	if !body.room.IsCurrentSession(body.generation) {
		return 0, errSessionRetired
	}
	return n, err
}
func (room *Room) generationClient(current session) *http.Client {
	client := *current.client
	base := client.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	client.Transport = generationTransport{room: room, generation: current.generation, base: base}
	return &client
}
