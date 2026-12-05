package antigravity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/settings"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The person-run connector (spec AT-348). Identity of every call is the
// call's `_meta` conversation ID (AB-1); one attachment is active per process
// (AB-2).
const (
	ByocAdapterID      = "teamup.antigravity"
	ByocAdapterVersion = "1"
	byocServerName     = "teamup-antigravity"
	conversationMeta   = "antigravity.google/conversation_id"
	closeTimeout       = 10 * time.Second
	refusalTTL         = 30 * time.Second
	defaultFetchEvery  = 30 * time.Second

	noConversationText   = "Antigravity didn't say which conversation this call comes from."
	conversationChanged  = "This Antigravity session moved to another conversation; Teamup now serves %s."
	listenerFailedText   = "Teamup couldn't listen for Antigravity's hooks: %s."
	tmuxUnusableText     = "The tmux pane %s isn't usable: %s."
	idleLimitText        = "Antigravity reads new Teamup messages while it works. While Antigravity is idle, they wait until you send it a message."
	notJoinedText        = "this Antigravity conversation has not joined the Teamup room; call the Teamup join tool with a new idempotency_key"
	managedOwnedText     = "this Antigravity conversation's Teamup member is under managed control; BYOC tools cannot use it"
	roomMemoryGuidance   = connectorchat.RoomPolicyGuidance
	maximumDiagnosticLen = 300
)

var byocImplementation = mcp.Implementation{Name: byocServerName, Version: ByocAdapterVersion}

type fencedRoom interface {
	Fenced() <-chan struct{}
	TerminalCause() error
}

// Room is the localroom surface the connector uses.
type Room interface {
	Attachment() connectorchat.Attachment
	EnsureConnected(context.Context) error
	Connected() bool
	Snapshot(context.Context) (map[string]any, error)
	History(context.Context, connectorchat.HistoryRequest, bool) (map[string]any, error)
	Send(context.Context, connectorchat.SendRequest) (map[string]any, error)
	PresentationSettings(context.Context) (settings.Settings, error)
	CommitReadySettings(context.Context) (settings.Settings, error)
	connectorchat.RoomAdminRoom
	connectorchat.RenderedToolRoom
	PendingInstructionUpdates() []connectorchat.Instruction
	ConsumePresentedInstructions([]connectorchat.Instruction) int
	CurrentRoomInstructions() *connectorchat.RoomInstructions
	PendingRoomInstructions() *connectorchat.PresentedRoomInstructions
	ConsumePresentedRoomInstructions(*connectorchat.PresentedRoomInstructions) bool
	ReadRoomInstructions(context.Context) (*connectorchat.PresentedRoomInstructions, error)
	TakeInstructionUpdates() []connectorchat.Instruction
	Close(context.Context) error
}

type RoomFactory func(ctx context.Context, subject string) (Room, error)

func enrollmentRefusal(err error) (error, bool) {
	switch {
	case errors.Is(err, localroom.ErrNotEnrolled):
		return fmt.Errorf("%s (%w)", notJoinedText, err), true
	case errors.Is(err, localroom.ErrMemberDismissed):
		return fmt.Errorf("%s (%w)", connectorchat.DismissedMembershipHint, err), true
	case errors.Is(err, connectorchat.ErrPinConflict):
		return err, true
	case errors.Is(err, localroom.ErrManagedOwned):
		return fmt.Errorf("%s (%w)", managedOwnedText, err), true
	case errors.Is(err, localroom.ErrReplaced):
		return err, true
	}
	return err, false
}

func fenceCause(room Room) error {
	fenced, ok := room.(fencedRoom)
	if !ok {
		return nil
	}
	select {
	case <-fenced.Fenced():
		if cause := fenced.TerminalCause(); cause != nil {
			return cause
		}
		return errors.New("Teamup room was closed")
	default:
		return nil
	}
}

// attachment serves one conversation: its room, its hook listener and its port.
type attachment struct {
	router       *router
	conversation string
	subject      string
	ctx          context.Context
	setupCtx     context.Context
	setupCancel  context.CancelFunc
	factory      RoomFactory
	presentMu    sync.Mutex

	mu           connectorchat.BindingMutex
	room         Room
	closed       bool
	refusal      error
	refusalUntil time.Time
	roomStop     chan struct{}
	watchWG      sync.WaitGroup
	deliver      context.CancelFunc
	deliverWG    sync.WaitGroup
	port         *port
	listener     *hookListener
}

func (a *attachment) logDiagnostic(room Room, text string) {
	if logger, ok := room.(interface{ LogDiagnostic(string) }); ok {
		logger.LogDiagnostic(text)
	}
}

// bind attaches the room for this conversation, refusing one that hasn't joined.
func (a *attachment) bind(ctx context.Context) (Room, error) {
	if err := a.mu.LockContext(ctx); err != nil {
		return nil, err
	}
	defer a.mu.Unlock()
	if a.closed {
		return nil, errors.New("this Antigravity conversation's Teamup connection is closed")
	}
	if a.room != nil {
		if fenced := fenceCause(a.room); fenced != nil {
			room := a.room
			deliver, explained := a.detachFencedLocked(room, fenced)
			a.watchWG.Add(1)
			go func() {
				defer a.watchWG.Done()
				a.finishRetire(room, deliver)
			}()
			return nil, explained
		}
		return a.room, nil
	}
	if a.refusal != nil && (a.refusalUntil.IsZero() || time.Now().Before(a.refusalUntil)) {
		return nil, a.refusal
	}
	roomCtx := connectorchat.RefreshPinContext(a.setupCtx)
	room, err := connectorchat.AttachWithContext(ctx, roomCtx, func(setup context.Context) (Room, error) {
		return a.factory(setup, a.conversation)
	})
	if explained, refused := enrollmentRefusal(err); refused {
		a.refusal, a.refusalUntil = explained, time.Now().Add(refusalTTL)
		if errors.Is(err, localroom.ErrMemberDismissed) || errors.Is(err, localroom.ErrReplaced) || errors.Is(err, connectorchat.ErrPinConflict) {
			a.refusalUntil = time.Time{}
		}
		return nil, explained
	}
	if err != nil {
		return nil, err
	}
	a.refusal = nil
	if room == nil {
		return nil, errors.New("Teamup room factory returned no room")
	}
	attached := room.Attachment()
	if attached.NativeSubject != a.conversation || attached.MemberID == "" {
		closeCtx, cancel := context.WithTimeout(context.Background(), closeTimeout)
		defer cancel()
		_ = room.Close(closeCtx)
		return nil, errors.New("Teamup room returned mismatched Antigravity identity")
	}
	if err := connectorchat.ObservePinnedAttachment(roomCtx, connectorchat.PinnedMember{MemberID: attached.MemberID, AuthorityEpoch: attached.AuthorityEpoch}); err != nil {
		a.refusal, a.refusalUntil = err, time.Time{}
		closeCtx, cancel := context.WithTimeout(context.Background(), closeTimeout)
		defer cancel()
		return nil, errors.Join(err, room.Close(closeCtx))
	}
	a.room = room
	a.watchFence(room)
	return room, nil
}

func (a *attachment) watchFence(room Room) {
	fenced, ok := room.(fencedRoom)
	if !ok {
		return
	}
	stop := make(chan struct{})
	a.roomStop = stop
	a.watchWG.Add(1)
	go func() {
		defer a.watchWG.Done()
		select {
		case <-stop:
		case <-fenced.Fenced():
			a.retireFenced(room, fenced.TerminalCause())
		}
	}()
}

func (a *attachment) retireFenced(room Room, cause error) {
	a.mu.Lock()
	if a.room != room {
		a.mu.Unlock()
		return
	}
	if cause == nil {
		cause = errors.New("Teamup room was closed")
	}
	deliver, _ := a.detachFencedLocked(room, cause)
	a.mu.Unlock()
	a.finishRetire(room, deliver)
}

func (a *attachment) detachFencedLocked(room Room, cause error) (context.CancelFunc, error) {
	explained, refused := enrollmentRefusal(cause)
	if a.room != room {
		return nil, explained
	}
	if refused {
		a.refusal, a.refusalUntil = explained, time.Now().Add(refusalTTL)
		if errors.Is(cause, localroom.ErrMemberDismissed) || errors.Is(cause, localroom.ErrReplaced) || errors.Is(cause, connectorchat.ErrPinConflict) {
			a.refusalUntil = time.Time{}
		}
	}
	deliver := a.deliver
	a.room, a.deliver = nil, nil
	if a.roomStop != nil {
		close(a.roomStop)
		a.roomStop = nil
	}
	return deliver, explained
}

func (a *attachment) finishRetire(room Room, deliver context.CancelFunc) {
	if deliver != nil {
		deliver()
	}
	cleanupCtx, cancel := context.WithTimeout(context.Background(), closeTimeout)
	err := room.Close(cleanupCtx)
	cancel()
	if err != nil {
		a.logDiagnostic(room, "Teamup cleanup after the room closed itself failed: "+strings.Join(strings.Fields(err.Error()), " "))
	}
}

func (a *attachment) abandonUnpumped(room Room, cause error) error {
	a.mu.Lock()
	detach := a.room == room && a.deliver == nil
	if detach {
		a.room = nil
		if a.roomStop != nil {
			close(a.roomStop)
			a.roomStop = nil
		}
	}
	a.mu.Unlock()
	if !detach {
		return cause
	}
	closeCtx, cancel := context.WithTimeout(context.Background(), closeTimeout)
	defer cancel()
	if err := room.Close(closeCtx); err != nil {
		return errors.Join(cause, fmt.Errorf("closing the undeliverable Teamup attachment failed: %w", err))
	}
	return cause
}

func (a *attachment) clearRefusal() {
	a.mu.Lock()
	a.refusal = nil
	a.mu.Unlock()
}

// ready returns the live room with delivery started.
func (a *attachment) ready(ctx context.Context, captureSettings bool) (Room, settings.Settings, error) {
	room, err := a.bind(ctx)
	if err != nil {
		return nil, settings.Settings{}, err
	}
	if err = a.startDelivery(room); err != nil {
		return nil, settings.Settings{}, a.abandonUnpumped(room, err)
	}
	var ready settings.Settings
	if captureSettings {
		ready, err = a.commitReady(ctx, room)
	} else {
		err = a.commit(room)
	}
	if err != nil {
		return nil, settings.Settings{}, err
	}
	return room, ready, nil
}

func (a *attachment) commit(room Room) error {
	a.mu.Lock()
	if a.closed || a.room != room {
		a.mu.Unlock()
		return errors.New("Teamup room was detached before it could be used")
	}
	if cause := fenceCause(room); cause != nil {
		deliver, explained := a.detachFencedLocked(room, cause)
		a.mu.Unlock()
		a.finishRetire(room, deliver)
		return explained
	}
	a.mu.Unlock()
	return nil
}

func (a *attachment) commitReady(ctx context.Context, room Room) (settings.Settings, error) {
	a.mu.Lock()
	if a.closed || a.room != room {
		a.mu.Unlock()
		return settings.Settings{}, errors.New("Teamup room was detached before it could be used")
	}
	if cause := fenceCause(room); cause != nil {
		deliver, explained := a.detachFencedLocked(room, cause)
		a.mu.Unlock()
		a.finishRetire(room, deliver)
		return settings.Settings{}, explained
	}
	defer a.mu.Unlock()
	return room.CommitReadySettings(ctx)
}

func (a *attachment) roomForTool() (Room, error) {
	room, _, err := a.ready(a.ctx, false)
	return room, err
}

// startDelivery chooses the route once (AB-3) and runs the delivery loop.
func (a *attachment) startDelivery(room Room) error {
	route := a.router.route(room, a)
	if route.kind == "" {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed || a.room != room {
		return errors.New("Teamup room was detached before native delivery started")
	}
	if a.deliver != nil {
		return nil
	}
	if a.router.deliveryStopping() {
		return errors.New("the previous conversation's Teamup delivery is still stopping; try again shortly")
	}
	starter, ok := room.(interface {
		StartDelivery(localroom.DeliveryPort) error
	})
	if !ok {
		return errors.New("Antigravity room cannot receive mail")
	}
	port := newPort(route.kind, route.handOver)
	port.notice = func() { a.router.idleNotice(room, a) }
	port.publish = func(status localroom.AgentStatus) {
		if updater, ok := room.(interface {
			UpdateStatus(context.Context, localroom.AgentStatus) error
		}); ok {
			_ = updater.UpdateStatus(a.ctx, status)
		}
	}
	if tracer, ok := room.(interface{ Trace(string) }); ok {
		port.trace = tracer.Trace
	}
	a.port = port
	deliveryCtx, cancel := context.WithCancel(a.ctx)
	a.deliver = cancel
	a.deliverWG.Add(1)
	go a.deliverLoop(deliveryCtx, room, starter, port)
	return nil
}

// deliverLoop listens for the conversation's hooks, installs the port once it
// listens (AB-4) and drains the room when delivery ends.
func (a *attachment) deliverLoop(ctx context.Context, room Room, starter interface {
	StartDelivery(localroom.DeliveryPort) error
}, port *port) {
	defer a.deliverWG.Done()
	address, addressErr := resolveHookAddress(a.router.euid, a.router.roomID, a.conversation)
	var listener *hookListener
	lastFailure := ""
	for listener == nil {
		err := addressErr
		if err == nil {
			listener, err = a.router.listen(address, a.conversation, a.router.euid, port)
		}
		if err == nil {
			break
		}
		if text := fmt.Sprintf(listenerFailedText, strings.Join(strings.Fields(err.Error()), " ")); text != lastFailure {
			lastFailure = text
			a.logDiagnostic(room, text)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(a.router.listenRetry(ctx, room)):
		}
	}
	a.mu.Lock()
	a.listener = listener
	a.mu.Unlock()
	defer func() {
		listener.Close()
		a.mu.Lock()
		if a.listener == listener {
			a.listener = nil
		}
		a.mu.Unlock()
	}()
	if err := starter.StartDelivery(port); err != nil {
		a.logDiagnostic(room, "Antigravity delivery could not start: "+strings.Join(strings.Fields(err.Error()), " "))
		return
	}
	port.startTracing()
	<-ctx.Done()
	closeCtx, cancel := context.WithTimeout(context.Background(), closeTimeout)
	_ = room.Close(closeCtx)
	cancel()
}

// teardown retires the attachment for Close or a conversation switch.
func (a *attachment) teardown(ctx context.Context) error {
	a.setupCancel()
	a.mu.Lock()
	room, deliver := a.room, a.deliver
	if a.roomStop != nil {
		close(a.roomStop)
		a.roomStop = nil
	}
	a.room, a.deliver = nil, nil
	a.closed = true
	listener := a.listener
	a.mu.Unlock()
	if listener != nil {
		listener.Close()
	}
	if deliver != nil {
		deliver()
	}
	var closeErr error
	if room != nil {
		cleanupCtx, cancel := context.WithTimeout(ctx, closeTimeout)
		closeErr = room.Close(cleanupCtx)
		cancel()
	}
	if deliver != nil {
		deliver()
	}
	done := make(chan struct{})
	go func() {
		a.deliverWG.Wait()
		a.watchWG.Wait()
		close(done)
	}()
	select {
	case <-done:
		return closeErr
	case <-ctx.Done():
		return errors.Join(closeErr, fmt.Errorf("Teamup delivery did not stop: %w", ctx.Err()))
	}
}

// ---- tool bodies, as the Claude connector's, for one attachment ----

type statusOutput struct {
	Attached       bool           `json:"attached"`
	Connected      bool           `json:"connected"`
	MemberID       string         `json:"member_id,omitempty"`
	AuthorityEpoch int64          `json:"authority_epoch,omitempty"`
	NativeSubject  string         `json:"native_subject,omitempty"`
	Member         map[string]any `json:"member,omitempty"`
}

func (a *attachment) statusCall(ctx context.Context, bound *connectorchat.StatusBound, request *mcp.CallToolRequest) (*mcp.CallToolResult, any, error) {
	room, _, err := a.ready(ctx, false)
	if err != nil {
		return nil, nil, err
	}
	if err := bound.Connected(ctx, room); err != nil {
		return nil, nil, err
	}
	_ = room.EnsureConnected(ctx)
	attached := room.Attachment()
	ctx, resolveSettings := connectorchat.BindOperationSettings(ctx, room)
	snapshot, err := room.Snapshot(ctx)
	if err != nil {
		return nil, nil, err
	}
	var member map[string]any
	if members, ok := snapshot["members"].([]any); ok {
		for _, value := range members {
			if current, ok := value.(map[string]any); ok && current["id"] == attached.MemberID {
				member = current
				break
			}
		}
	}
	return a.receiptResult(ctx, request, room, statusOutput{
		Attached: true, Connected: room.Connected(), MemberID: attached.MemberID, AuthorityEpoch: attached.AuthorityEpoch,
		NativeSubject: attached.NativeSubject, Member: member,
	}, resolveSettings)
}

func (a *attachment) receiptResult(ctx context.Context, request *mcp.CallToolRequest, room Room, value any, resolve func() (settings.Settings, error)) (*mcp.CallToolResult, any, error) {
	policy := settings.Defaults()
	var err error
	if resolve != nil {
		policy, err = resolve()
	} else if room != nil {
		policy, err = room.PresentationSettings(ctx)
	}
	if err != nil {
		return nil, nil, err
	}
	presentation := connectorchat.MailboxPresentation{MaxBytes: int(policy.MaxToolResultBytes), EncodedSize: connectorchat.MailboxMCPTextSizer(request, byocImplementation)}
	rendered, err := connectorchat.RenderMailboxReceipt(value, presentation)
	if err != nil {
		return nil, nil, err
	}
	if _, status := value.(statusOutput); status {
		if rendered, err = appendStatusProblems(rendered, room, presentation); err != nil {
			return nil, nil, err
		}
	}
	if room != nil {
		if rendered, err = a.present(room, rendered, presentation); err != nil {
			return nil, nil, err
		}
	}
	return connectorchat.MailboxMCPText(rendered.Text)
}

func appendStatusProblems(result connectorchat.RenderedMailbox, room any, presentation connectorchat.MailboxPresentation) (connectorchat.RenderedMailbox, error) {
	source, ok := room.(interface{ RecentProblems() []string })
	if !ok {
		return result, nil
	}
	lines := source.RecentProblems()
	if len(lines) == 0 {
		return result, nil
	}
	result.Text += "\n\nRecent problems:\n" + strings.Join(lines, "\n")
	size, err := presentation.EncodedSize(result.Text)
	if err != nil {
		return result, err
	}
	if size < 0 {
		return result, errors.New("model output encoder returned a negative size")
	}
	if size > presentation.MaxBytes && !result.Oversized {
		result.Oversized = true
		result.Text = "[oversized result: exceeds max_tool_result_bytes; returned whole]\n" + result.Text
		size, err = presentation.EncodedSize(result.Text)
	}
	result.EncodedBytes = size
	return result, err
}

func (a *attachment) present(room Room, rendered connectorchat.RenderedMailbox, presentation connectorchat.MailboxPresentation) (connectorchat.RenderedMailbox, error) {
	a.presentMu.Lock()
	defer a.presentMu.Unlock()
	if cause := fenceCause(room); cause != nil {
		if explained, refused := enrollmentRefusal(cause); refused {
			return connectorchat.RenderedMailbox{}, explained
		}
		return connectorchat.RenderedMailbox{}, cause
	}
	decorated := rendered
	var err error
	if !rendered.RoomPolicyRead && rendered.PresentedRoomInstructions == nil {
		decorated, err = connectorchat.DecorateRoomInstructions(rendered, room.PendingRoomInstructions(), presentation)
	}
	if err == nil && !rendered.RoomPolicyRead {
		decorated, err = connectorchat.DecorateMailboxInstructions(decorated, room.PendingInstructionUpdates(), presentation)
	}
	if err == nil && !rendered.RoomPolicyRead {
		decorated, err = connectorchat.DecorateBuildNotice(decorated, room, presentation)
	}
	if err != nil {
		return connectorchat.RenderedMailbox{}, err
	}
	if len(decorated.PresentedInstructions) > 0 {
		room.ConsumePresentedInstructions(decorated.PresentedInstructions)
	}
	room.ConsumePresentedRoomInstructions(decorated.PresentedRoomInstructions)
	connectorchat.ConsumePresentedBuildNotice(room, decorated.PresentedBuildNotice)
	if cause := fenceCause(room); cause != nil {
		if explained, refused := enrollmentRefusal(cause); refused {
			return connectorchat.RenderedMailbox{}, explained
		}
		return connectorchat.RenderedMailbox{}, cause
	}
	return decorated, nil
}

func (a *attachment) mailboxEntry(ctx context.Context, request *mcp.CallToolRequest, method string, input any) (*mcp.CallToolResult, any, error) {
	raw, err := json.Marshal(input)
	if err != nil {
		return nil, nil, err
	}
	if err := connectorchat.ValidateRenderedTool(method, raw); err != nil {
		return nil, nil, err
	}
	room, err := a.roomForTool()
	if err != nil {
		return nil, nil, err
	}
	policy, err := room.PresentationSettings(ctx)
	if err != nil {
		return nil, nil, err
	}
	snapshot, err := room.Snapshot(ctx)
	if err != nil {
		return nil, nil, err
	}
	presentation, err := connectorchat.MailboxPresentationFromSnapshot(room.Attachment().MemberID, snapshot, policy, connectorchat.MailboxMCPTextSizer(request, byocImplementation))
	if err != nil {
		return nil, nil, err
	}
	ctx, presentation.ResolveSettings = connectorchat.BindOperationSettings(ctx, room)
	rendered, err := connectorchat.ExecuteRenderedTool(ctx, room, method, raw, presentation)
	if err != nil {
		return nil, nil, err
	}
	if rendered, err = a.present(room, rendered, presentation); err != nil {
		return nil, nil, err
	}
	connectorchat.ReportMailboxSeen(ctx, room, rendered)
	return connectorchat.MailboxMCPText(rendered.Text)
}

func (a *attachment) send(ctx context.Context, request *mcp.CallToolRequest, input connectorchat.SendRequest) (*mcp.CallToolResult, any, error) {
	if err := connectorchat.ValidateSend(input); err != nil {
		return nil, nil, err
	}
	room, err := a.roomForTool()
	if err != nil {
		return nil, nil, err
	}
	ctx, resolveSettings := connectorchat.BindOperationSettings(ctx, room)
	value, err := room.Send(ctx, input)
	if err != nil {
		return nil, nil, err
	}
	return a.receiptResult(ctx, request, room, value, resolveSettings)
}

func (a *attachment) leave(ctx context.Context, request *mcp.CallToolRequest, input connectorchat.LeaveInput) (*mcp.CallToolResult, any, error) {
	if err := connectorchat.ValidateJoinKey(input.IdempotencyKey); err != nil {
		return nil, nil, err
	}
	room, err := a.roomForTool()
	if err != nil {
		return nil, nil, err
	}
	ctx, resolveSettings := connectorchat.BindOperationSettings(ctx, room)
	value, err := connectorchat.ExecuteLeave(ctx, room, input)
	if err != nil {
		return nil, nil, err
	}
	return a.receiptResult(ctx, request, room, value, resolveSettings)
}

func (a *attachment) roomAdmin(ctx context.Context, request *mcp.CallToolRequest, tool string, raw []byte) (*mcp.CallToolResult, any, error) {
	if _, err := connectorchat.EncodeRoomAdmin(tool, raw); err != nil {
		return nil, nil, err
	}
	room, err := a.roomForTool()
	if err != nil {
		return nil, nil, err
	}
	policy, err := room.PresentationSettings(ctx)
	if err != nil {
		return nil, nil, err
	}
	presentation := connectorchat.MailboxPresentation{MaxBytes: int(policy.MaxToolResultBytes), EncodedSize: connectorchat.MailboxMCPTextSizer(request, byocImplementation)}
	ctx, resolveSettings := connectorchat.BindOperationSettings(ctx, room)
	receipt, err := connectorchat.ExecuteRoomAdmin(ctx, room, tool, raw)
	if err != nil {
		return nil, nil, err
	}
	if resolveSettings != nil {
		policy, err = resolveSettings()
		if err != nil {
			return nil, nil, err
		}
		presentation.MaxBytes = int(policy.MaxToolResultBytes)
		presentation.ExcerptBytes = int(policy.ExcerptBytes)
	}
	rendered, err := connectorchat.RenderMailboxReceipt(receipt, presentation)
	if err != nil {
		return nil, nil, err
	}
	if rendered, err = a.present(room, rendered, presentation); err != nil {
		return nil, nil, err
	}
	return connectorchat.MailboxMCPText(rendered.Text)
}

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }
