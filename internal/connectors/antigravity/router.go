package antigravity

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/settings"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type enrollFunc func(ctx context.Context, subject, key string) (localroom.JoinResult, error)

// route is the process's delivery route, chosen once. An empty kind
// means no port: mail waits in the room.
type route struct {
	kind       routeKind
	handOver   func(context.Context, connectorchat.Prompt) error
	diagnostic string
}

// router serves the tools of one connector process: every call names its
// conversation in `_meta`, and one attachment is active.
type router struct {
	ctx     context.Context
	cancel  context.CancelFunc
	factory RoomFactory
	enroll  enrollFunc
	roomID  string
	euid    int

	selectRoute func() route
	listen      func(address, conversation string, euid int, port *port) (*hookListener, error)
	// listenRetry is the wait before a failed listen is tried again.
	listenRetry func(ctx context.Context, room Room) time.Duration
	stopping    func(error) bool
	joinBackoff func(attempt int) time.Duration

	routeOnce  sync.Once
	chosen     route
	idleOnce   sync.Once
	switchMu   sync.Mutex
	mu         sync.Mutex
	closed     bool
	active     *attachment
	pins       map[string]*connectorchat.PinOwner
	retiring   []*retirement
	joins      sync.WaitGroup
	joinResult func() // test barrier, nil in production
}

const maxJoinAttempts = 5

type retirement struct {
	done chan struct{}
	err  error
}

func (rec *retirement) finished() bool {
	select {
	case <-rec.done:
		return true
	default:
		return false
	}
}

func (rec *retirement) wait(ctx context.Context) error {
	if rec.finished() {
		return rec.err
	}
	select {
	case <-rec.done:
		return rec.err
	case <-ctx.Done():
		return fmt.Errorf("Teamup delivery did not stop: %w", ctx.Err())
	}
}

func newRouter(ctx context.Context, roomID string, factory RoomFactory, enroll enrollFunc) *router {
	routerCtx, cancel := context.WithCancel(ctx)
	r := &router{
		ctx: routerCtx, cancel: cancel, factory: factory, enroll: enroll, roomID: roomID, euid: os.Geteuid(),
		pins:        map[string]*connectorchat.PinOwner{},
		selectRoute: selectRouteFromEnvironment,
		listen:      listenHook,
		stopping:    func(err error) bool { return localroom.APIErrorCode(err) == "server_stopping" },
		joinBackoff: func(attempt int) time.Duration { return time.Duration(attempt+1) * 250 * time.Millisecond },
	}
	r.listenRetry = func(ctx context.Context, room Room) time.Duration {
		if room != nil {
			if policy, err := room.PresentationSettings(ctx); err == nil && policy.FetchIntervalMS > 0 {
				return time.Duration(policy.FetchIntervalMS) * time.Millisecond
			}
		}
		return defaultFetchEvery
	}
	return r
}

// selectRouteFromEnvironment selects tmux when TMUX_PANE is set, else hooks.
func selectRouteFromEnvironment() route {
	pane, set := os.LookupEnv("TMUX_PANE")
	if !set {
		return route{kind: routeHooks}
	}
	submitter, err := newTmuxSubmitter(pane, os.Getppid())
	if err != nil {
		return route{diagnostic: fmt.Sprintf(tmuxUnusableText, pane, err)}
	}
	return route{kind: routeTmux, handOver: submitter.submit}
}

// route returns the process's route, logging an unusable tmux pane once.
func (r *router) route(room Room, a *attachment) route {
	r.routeOnce.Do(func() {
		r.chosen = r.selectRoute()
		if r.chosen.diagnostic != "" {
			a.logDiagnostic(room, r.chosen.diagnostic)
		}
	})
	return r.chosen
}

// idleNotice logs the idle limit once per process, at the first hooks hand-over.
func (r *router) idleNotice(room Room, a *attachment) {
	r.idleOnce.Do(func() { a.logDiagnostic(room, idleLimitText) })
}

func (r *router) pruneLocked() bool {
	kept := r.retiring[:0]
	unfinished := false
	for _, rec := range r.retiring {
		switch {
		case !rec.finished():
			unfinished = true
			kept = append(kept, rec)
		case rec.err != nil:
			kept = append(kept, rec)
		}
	}
	clear(r.retiring[len(kept):])
	r.retiring = kept
	return unfinished
}

func (r *router) deliveryStopping() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.pruneLocked()
}

func (r *router) retireLocked(a *attachment) *retirement {
	rec := &retirement{done: make(chan struct{})}
	r.retiring = append(r.retiring, rec)
	go func() {
		rec.err = a.teardown(context.Background())
		close(rec.done)
	}()
	return rec
}

var errRouterClosed = errors.New("Antigravity connector is closed")

func (r *router) newAttachmentLocked(conversation string) *attachment {
	owner := r.pins[conversation]
	if owner == nil {
		owner, _ = connectorchat.NewPinOwner(nil)
		r.pins[conversation] = owner
	}
	ctx := connectorchat.WithPinOwner(r.ctx, owner)
	setup, cancel := context.WithCancel(ctx)
	return &attachment{
		router: r, conversation: conversation, subject: "antigravity:" + conversation,
		ctx: ctx, setupCtx: setup, setupCancel: cancel, factory: r.factory,
	}
}

// conversationOf selects the session's root ID when Antigravity supplies it.
func conversationOf(request *mcp.CallToolRequest) (string, error) {
	if request != nil && request.Params != nil {
		value, hasRoot := request.Params.Meta["antigravity.google/root_conversation_id"]
		if !hasRoot {
			value = request.Params.Meta[conversationMeta]
		}
		if conversation, ok := value.(string); ok && IsConversationID(conversation) {
			return conversation, nil
		}
	}
	return "", errors.New(noConversationText)
}

// attachmentFor returns the active attachment for the call's conversation. A
// call from another conversation that is a member makes it the active one. One that is not is answered as unjoined and changes nothing.
func (r *router) attachmentFor(ctx context.Context, request *mcp.CallToolRequest) (*attachment, error) {
	conversation, err := conversationOf(request)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil, errRouterClosed
	}
	if r.active != nil && r.active.conversation == conversation {
		current := r.active
		r.mu.Unlock()
		return current, nil
	}
	r.mu.Unlock()
	r.switchMu.Lock()
	defer r.switchMu.Unlock()
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil, errRouterClosed
	}
	if r.active != nil && r.active.conversation == conversation {
		current := r.active
		r.mu.Unlock()
		return current, nil
	}
	candidate := r.newAttachmentLocked(conversation)
	r.mu.Unlock()
	room, err := candidate.bind(ctx)
	if err != nil {
		_ = candidate.teardown(context.Background())
		return nil, err
	}
	if err := r.activate(ctx, candidate, room); err != nil {
		return nil, err
	}
	return candidate, nil
}

// activate makes candidate the active attachment, retiring the previous one first.
func (r *router) activate(ctx context.Context, candidate *attachment, room Room) error {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		_ = candidate.teardown(context.Background())
		return errRouterClosed
	}
	previous := r.active
	r.active = candidate
	var record *retirement
	if previous != nil {
		record = r.retireLocked(previous)
	}
	r.mu.Unlock()
	if previous == nil {
		return nil
	}
	candidate.logDiagnostic(room, fmt.Sprintf(conversationChanged, candidate.conversation))
	waitCtx, cancel := context.WithTimeout(ctx, closeTimeout)
	defer cancel()
	if err := record.wait(waitCtx); err != nil {
		return fmt.Errorf("taking the previous Antigravity conversation offline was incomplete: %w", err)
	}
	return nil
}

type joinInput struct {
	IdempotencyKey string `json:"idempotency_key" jsonschema:"a new key for this join; reuse it only to retry the same join"`
}

type joinOutput struct {
	RoomInstructions   *connectorchat.RoomInstructions `json:"room_instructions"`
	Guidance           string                          `json:"guidance,omitempty"`
	Outcome            string                          `json:"outcome"`
	Replayed           bool                            `json:"replayed"`
	MemberID           string                          `json:"member_id,omitempty"`
	AuthorityEpoch     int64                           `json:"authority_epoch,omitempty"`
	EnrollmentRevision int64                           `json:"enrollment_revision,omitempty"`
	Reason             string                          `json:"reason,omitempty"`
	presentation       *settings.Settings
}

func (r *router) join(ctx context.Context, request *mcp.CallToolRequest, input joinInput) (*mcp.CallToolResult, any, error) {
	conversation, err := conversationOf(request)
	if err != nil {
		return nil, nil, err
	}
	if err := connectorchat.ValidateJoinKey(input.IdempotencyKey); err != nil {
		return nil, nil, err
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil, nil, errRouterClosed
	}
	r.joins.Add(1)
	r.mu.Unlock()
	defer r.joins.Done()
	enrollCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(r.ctx, cancel)
	defer stop()
	var result localroom.JoinResult
	for attempt := 0; ; attempt++ {
		result, err = r.enroll(enrollCtx, conversation, input.IdempotencyKey)
		if err == nil || !r.stopping(err) || attempt == maxJoinAttempts-1 {
			break
		}
		timer := time.NewTimer(r.joinBackoff(attempt))
		select {
		case <-enrollCtx.Done():
			timer.Stop()
			return nil, nil, enrollCtx.Err()
		case <-timer.C:
		}
	}
	if err != nil {
		return nil, nil, err
	}
	output := joinOutput{Outcome: string(result.Outcome), Replayed: result.Replayed, MemberID: result.MemberID,
		AuthorityEpoch: result.AuthorityEpoch, EnrollmentRevision: result.EnrollmentRevision}
	if result.Outcome == localroom.JoinEnrolled {
		output.RoomInstructions = result.RoomInstructions
		if result.RoomInstructions != nil && result.RoomInstructions.Revision > 0 {
			output.Guidance = roomMemoryGuidance
		}
		if err := r.finishJoin(enrollCtx, conversation, result, &output); err != nil {
			return nil, nil, err
		}
	}
	return r.joinReceipt(ctx, request, output, conversation)
}

// finishJoin pins the member, makes the conversation the active attachment and
// starts delivery; a failure after the enrollment reports joined_offline.
func (r *router) finishJoin(ctx context.Context, conversation string, result localroom.JoinResult, output *joinOutput) error {
	r.switchMu.Lock()
	defer r.switchMu.Unlock()
	r.mu.Lock()
	owner := r.pins[conversation]
	if owner == nil {
		owner, _ = connectorchat.NewPinOwner(nil)
		r.pins[conversation] = owner
	}
	changed, pinErr := owner.ApplyJoin(connectorchat.PinnedMember{MemberID: result.MemberID, AuthorityEpoch: result.AuthorityEpoch}, result.Replayed)
	if pinErr != nil {
		r.mu.Unlock()
		// As the Claude connector: a pin conflict is the join's error.
		return pinErr
	}
	var retired *retirement
	if changed && r.active != nil && r.active.conversation == conversation {
		retired = r.retireLocked(r.active)
		r.active = nil
	}
	r.mu.Unlock()
	if retired != nil {
		if err := retired.wait(ctx); err != nil {
			output.Outcome, output.Reason = "joined_offline", err.Error()
			return nil
		}
	}
	r.mu.Lock()
	current := r.active
	r.mu.Unlock()
	if current == nil || current.conversation != conversation {
		r.mu.Lock()
		if r.closed {
			r.mu.Unlock()
			output.Outcome, output.Reason = "joined_offline", errRouterClosed.Error()
			return nil
		}
		candidate := r.newAttachmentLocked(conversation)
		r.mu.Unlock()
		room, err := candidate.bind(ctx)
		if err == nil {
			err = r.activate(ctx, candidate, room)
		} else {
			_ = candidate.teardown(context.Background())
		}
		if err != nil {
			output.Outcome, output.Reason = "joined_offline", err.Error()
			return nil
		}
		current = candidate
	}
	if !result.Replayed {
		current.clearRefusal()
	}
	_, ready, err := current.ready(ctx, true)
	if err != nil {
		output.Outcome, output.Reason = "joined_offline", err.Error()
		return nil
	}
	output.presentation = &ready
	output.Outcome = "joined_ready"
	return nil
}

func (r *router) joinReceipt(ctx context.Context, request *mcp.CallToolRequest, output joinOutput, conversation string) (*mcp.CallToolResult, any, error) {
	if r.joinResult != nil {
		r.joinResult()
	}
	policy := settings.Defaults()
	if output.Outcome == "joined_ready" {
		if output.presentation == nil {
			return nil, nil, errors.New("joined Teamup room did not provide its serving settings")
		}
		policy = *output.presentation
	}
	if err := policy.Validate(); err != nil {
		return nil, nil, err
	}
	rendered, err := connectorchat.RenderMailboxReceipt(output, connectorchat.MailboxPresentation{MaxBytes: int(policy.MaxToolResultBytes), EncodedSize: connectorchat.MailboxMCPTextSizer(request, byocImplementation)})
	if err != nil {
		return nil, nil, err
	}
	result, structured, err := connectorchat.MailboxMCPText(rendered.Text)
	if err == nil && output.RoomInstructions != nil {
		r.mu.Lock()
		current := r.active
		if current != nil && current.conversation != conversation {
			current = nil
		}
		r.mu.Unlock()
		if current != nil {
			current.presentMu.Lock()
			current.mu.Lock()
			room := current.room
			current.mu.Unlock()
			if room != nil {
				if pending := room.PendingRoomInstructions(); pending != nil && pending.Instructions.Equal(*output.RoomInstructions) {
					room.ConsumePresentedRoomInstructions(pending)
				}
			}
			current.presentMu.Unlock()
		}
	}
	return result, structured, err
}

// Close retires the active attachment and waits, within ctx, for every retirement and join.
func (r *router) Close(ctx context.Context) error {
	r.mu.Lock()
	r.closed = true
	if r.active != nil {
		r.retireLocked(r.active)
		r.active = nil
	}
	records := append([]*retirement(nil), r.retiring...)
	r.mu.Unlock()
	r.cancel()
	var errs []error
	for _, rec := range records {
		errs = append(errs, rec.wait(ctx))
	}
	done := make(chan struct{})
	go func() { r.joins.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
		errs = append(errs, fmt.Errorf("Teamup join did not finish: %w", ctx.Err()))
	}
	return errors.Join(errs...)
}

// with resolves the call's attachment and runs fn on it.
func (r *router) with(ctx context.Context, request *mcp.CallToolRequest, fn func(*attachment) (*mcp.CallToolResult, any, error)) (*mcp.CallToolResult, any, error) {
	a, err := r.attachmentFor(ctx, request)
	if err != nil {
		return nil, nil, err
	}
	return fn(a)
}
