package manager

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/acp"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claude"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claudedriver"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codexdriver"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/conversation"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/copilotbridge"
	managedopencode "github.com/4piu/agent-teamup/plugins/session-manager/internal/opencode"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/turnlog"
)

// Requester is who asked, as the core resolved it for the command. A command an
// operator sends from the Web UI carries the human member it acts as.
type Requester struct {
	Role, MemberID string
}

// DirectMessenger answers the direct-message operations.
type DirectMessenger interface {
	SendMessage(context.Context, Requester, operations.MessageInput) (MessageResult, error)
	CancelMessage(context.Context, Requester, operations.MessageTurnInput) (MessageResult, error)
	DiscardMessage(context.Context, Requester, operations.MessageTurnInput) (MessageResult, error)
	ResendMessage(context.Context, Requester, operations.MessageResendInput) (MessageResult, error)
	SteerMessage(context.Context, Requester, operations.MessageSteerInput) (MessageResult, error)
	// MessageLimit is the most text one message may carry, from the project's
	// max_message_bytes; zero until it is known.
	MessageLimit() int64
}

// MessageResult is a direct message's turn record. Replayed is true when an
// idempotency key returned a message that already existed.
type MessageResult struct {
	BindingID string               `json:"binding_id"`
	Turn      conversation.LogTurn `json:"turn"`
	Replayed  bool                 `json:"replayed"`
}

var (
	// ErrMessageUnsupported: the worker's harness takes no direct message.
	ErrMessageUnsupported = errors.New("this harness takes no direct message")
	// ErrMessageNotManaged: the worker is not a managed, running conversation.
	ErrMessageNotManaged = errors.New("the worker has no managed conversation")
	ErrSteerNotOffered   = errors.New("steer is not offered for this worker")
	ErrSteerDelivering   = errors.New("the message is already being delivered")
)

type NotSteerableError struct{ Reason string }

func (e NotSteerableError) Error() string { return "message is not steerable: " + e.Reason }

type SteerMissedError struct{ Reason string }

func (e SteerMissedError) Error() string { return "the active turn ended before steer: " + e.Reason }

// MemberDirectory names a room member for a direct message's header.
type MemberDirectory interface {
	MemberDisplayName(ctx context.Context, memberID string) (string, error)
}

// SetMessageLimit sets the most text one direct message may carry.
func (manager *NativeManager) SetMessageLimit(bytes int64) {
	manager.mu.Lock()
	manager.messageBytes = bytes
	manager.mu.Unlock()
}

// MessageLimit is the most text one direct message may carry; zero until set.
func (manager *NativeManager) MessageLimit() int64 {
	manager.mu.Lock()
	defer manager.mu.Unlock()
	return manager.messageBytes
}

// SetMemberDirectory sets where the author's display name is read at submit time.
func (manager *NativeManager) SetMemberDirectory(directory MemberDirectory) {
	manager.mu.Lock()
	manager.members = directory
	manager.mu.Unlock()
}

// operatorAuthor stands for an operator that acts as no room member.
const operatorAuthor = "operator"

func authorOf(who Requester) string {
	if who.MemberID != "" {
		return who.MemberID
	}
	return operatorAuthor
}

func (who Requester) isOperator() bool { return who.Role == "operator" }

// directHeader is the fixed text a direct message starts with, for every
// harness: the chat ID is what a history without IDs is matched by.
func directHeader(chatID, name string) string {
	return "[Teamup direct message " + chatID + " from " + name + "]\n" +
		"This is a direct message, not a room message. Your reply here is shown to " + name + ".\n\n"
}

// headerName makes an author's display name safe for a one-line header.
func headerName(name string) string {
	var out strings.Builder
	for _, r := range name {
		switch {
		case r == ']' || unicode.IsControl(r):
			out.WriteRune(' ')
		default:
			out.WriteRune(r)
		}
	}
	cleaned := strings.Join(strings.Fields(out.String()), " ")
	if cleaned == "" {
		return "the room"
	}
	return cleaned
}

func (manager *NativeManager) messageBinding(ctx context.Context, bindingID string) (store.Binding, error) {
	binding, err := manager.store.Get(ctx, bindingID)
	if err != nil {
		return store.Binding{}, err
	}
	switch binding.AdapterID {
	case codex.AdapterID, claude.AdapterID, managedopencode.AdapterID, acp.AdapterID:
	default:
		return store.Binding{}, ErrMessageUnsupported
	}
	if binding.BindingState != "managed" || binding.NativeLocator == "" {
		return store.Binding{}, ErrMessageNotManaged
	}
	return binding, nil
}

func (manager *NativeManager) messageResult(ctx context.Context, bindingID, turnID string, replayed bool) (MessageResult, error) {
	message, err := manager.store.GetDirect(ctx, turnID)
	if err != nil {
		return MessageResult{}, err
	}
	return MessageResult{BindingID: bindingID, Turn: conversation.NewLogTurn(message.Turn, message.AttemptState), Replayed: replayed}, nil
}

// SendMessage queues a direct message for the worker, then submits what it can
// at once. It returns the message's turn record: pending when the worker is
// busy, submitted when it was taken.
func (manager *NativeManager) SendMessage(ctx context.Context, who Requester, input operations.MessageInput) (MessageResult, error) {
	binding, err := manager.messageBinding(ctx, input.BindingID)
	if err != nil {
		return MessageResult{}, err
	}
	message, replayed, err := manager.store.SendDirect(ctx, store.DirectRequest{
		BindingID: binding.ID, AuthorMemberID: authorOf(who), Text: input.Text, MaxBytes: int(manager.MessageLimit()),
	}, input.IdempotencyKey)
	if err != nil {
		return MessageResult{}, err
	}
	if !replayed {
		manager.dispatchDirectNow(ctx, binding.ID)
	}
	return manager.messageResult(ctx, binding.ID, message.Turn.TurnID, replayed)
}

// CancelMessage cancels a message that is still waiting. Only its author or an
// operator may.
func (manager *NativeManager) CancelMessage(ctx context.Context, who Requester, input operations.MessageTurnInput) (MessageResult, error) {
	message, err := manager.store.GetDirect(ctx, input.TurnID)
	if err != nil {
		return MessageResult{}, err
	}
	if err := manager.store.CancelDirect(ctx, input.TurnID, authorOf(who), who.isOperator()); err != nil {
		return MessageResult{}, err
	}
	return manager.messageResult(ctx, message.Turn.BindingID, input.TurnID, false)
}

// DiscardMessage deletes the kept text of a message whose delivery is uncertain.
// Its turn stays: the history keeps being checked for the old key.
func (manager *NativeManager) DiscardMessage(ctx context.Context, who Requester, input operations.MessageTurnInput) (MessageResult, error) {
	message, err := manager.store.GetDirect(ctx, input.TurnID)
	if err != nil {
		return MessageResult{}, err
	}
	if err := manager.store.DiscardDirect(ctx, input.TurnID, authorOf(who), who.isOperator()); err != nil {
		return MessageResult{}, err
	}
	return manager.messageResult(ctx, message.Turn.BindingID, input.TurnID, false)
}

// ResendMessage sends an uncertain message's kept text again as a new message
// with new chat and input IDs, and deletes the old payload.
func (manager *NativeManager) ResendMessage(ctx context.Context, who Requester, input operations.MessageResendInput) (MessageResult, error) {
	message, replayed, err := manager.store.ResendDirectKeyed(ctx, input.TurnID, authorOf(who), who.isOperator(), input.IdempotencyKey)
	if err != nil {
		return MessageResult{}, err
	}
	if !replayed {
		manager.dispatchDirectNow(ctx, message.Turn.BindingID)
	}
	return manager.messageResult(ctx, message.Turn.BindingID, message.Turn.TurnID, replayed)
}

// SteerMessage promotes only the FIFO head into a running Codex turn. It uses
// the dispatch lock and BeginDirectSubmission shared with the background pump,
// so exactly one path owns the native effect.
func (manager *NativeManager) SteerMessage(ctx context.Context, who Requester, input operations.MessageSteerInput) (MessageResult, error) {
	message, err := manager.store.GetDirect(ctx, input.TurnID)
	if err != nil {
		return MessageResult{}, err
	}
	binding, err := manager.messageBinding(ctx, message.Turn.BindingID)
	if err != nil {
		return MessageResult{}, err
	}
	if binding.AdapterID != codex.AdapterID {
		return MessageResult{}, ErrSteerNotOffered
	}
	if binding.PauseState != "none" || binding.ControllerState != "ready" {
		return MessageResult{}, NotSteerableError{Reason: "worker_unavailable"}
	}
	author := authorOf(who)
	lock := manager.dispatchLock(binding.ID)
	lock.Lock()
	defer lock.Unlock()
	record, replayed, err := manager.store.ClaimDirectSteer(ctx, author, input.IdempotencyKey, input.TurnID)
	if err != nil {
		return MessageResult{}, err
	}
	if replayed && record.Outcome != "claimed" {
		return manager.replaySteer(ctx, binding.ID, record)
	}
	message, err = manager.store.GetDirect(ctx, input.TurnID)
	if err != nil {
		return MessageResult{}, err
	}
	if replayed && record.Outcome == "claimed" && (message.Turn.State == turnlog.StateSubmitted || message.Turn.State == turnlog.StateEnded) {
		switch message.AttemptState {
		case turnlog.AttemptAttempting:
			return MessageResult{}, ErrSteerDelivering
		case turnlog.AttemptUncertain:
			if err := manager.store.FinishDirectSteer(ctx, author, input.IdempotencyKey, "uncertain", turnlog.DeliveryUncertain, ""); err != nil {
				return MessageResult{}, err
			}
			return manager.messageResult(ctx, binding.ID, input.TurnID, true)
		case turnlog.AttemptAdmitted, "":
			into := ""
			if record.Mode == "steer" {
				into = message.Turn.NativeTurnID
				if into == "" {
					return MessageResult{}, ErrSteerDelivering
				}
				if err := manager.store.MarkSteeredInto(ctx, input.TurnID, into); err != nil {
					return MessageResult{}, err
				}
			}
			if err := manager.store.FinishDirectSteer(ctx, author, input.IdempotencyKey, "accepted", "", into); err != nil {
				return MessageResult{}, err
			}
			return manager.messageResult(ctx, binding.ID, input.TurnID, true)
		}
	}
	if message.Turn.State != turnlog.StatePending || message.AttemptState != turnlog.AttemptQueued {
		if message.AttemptState == turnlog.AttemptAttempting {
			if err := manager.store.FinishDirectSteer(ctx, author, input.IdempotencyKey, "missed", "delivering", ""); err != nil {
				return MessageResult{}, err
			}
			return MessageResult{}, ErrSteerDelivering
		}
		if err := manager.store.FinishDirectSteer(ctx, author, input.IdempotencyKey, "missed", "not_pending", ""); err != nil {
			return MessageResult{}, err
		}
		return MessageResult{}, NotSteerableError{Reason: "not_pending"}
	}
	head, found, err := manager.store.NextDirect(ctx, binding.ID)
	if err != nil {
		return MessageResult{}, err
	}
	if !found || head.Turn.TurnID != input.TurnID {
		if err := manager.store.FinishDirectSteer(ctx, author, input.IdempotencyKey, "missed", "not_head", ""); err != nil {
			return MessageResult{}, err
		}
		return MessageResult{}, NotSteerableError{Reason: "not_head"}
	}
	control := manager.currentControl(binding.ID)
	var plane interface {
		Deliver(context.Context, codexdriver.Request) codexdriver.Response
	}
	ok := false
	if control != nil {
		plane, ok = control.plane.(interface {
			Deliver(context.Context, codexdriver.Request) codexdriver.Response
		})
	}
	if !ok {
		return MessageResult{}, ErrMessageNotManaged
	}
	status := plane.Deliver(ctx, codexdriver.Request{Version: codexdriver.ProtocolVersion, MethodID: codexdriver.StatusMethodID, BindingID: binding.ID, NativeThreadID: binding.NativeLocator})
	method := codexdriver.StartTurnMethodID
	if status.Status == "busy" && status.ActiveTurnID != "" {
		method = codexdriver.SteerMethodID
	} else if status.Status != "idle" && status.Status != "failed" {
		if err := manager.store.FinishDirectSteer(ctx, author, input.IdempotencyKey, "missed", "state_unknown", ""); err != nil {
			return MessageResult{}, err
		}
		return MessageResult{}, NotSteerableError{Reason: "state_unknown"}
	}
	mode := "start"
	if method == codexdriver.SteerMethodID {
		mode = "steer"
	}
	if err := manager.store.SetDirectSteerMode(ctx, author, input.IdempotencyKey, mode); err != nil {
		return MessageResult{}, err
	}
	name, err := manager.authorName(ctx, message.Turn.AuthorMemberID)
	if err != nil {
		return MessageResult{}, err
	}
	text := directHeader(message.Turn.DirectMessageID, headerName(name)) + message.Text
	if _, err := manager.store.BeginDirectSubmission(ctx, message.Turn.TurnID, binding.NativeLocator, message.Turn.NativeInputID, text); err != nil {
		if errors.Is(err, store.ErrDirectOrder) {
			return MessageResult{}, NotSteerableError{Reason: "not_head"}
		}
		if errors.Is(err, store.ErrPhase) {
			return MessageResult{}, ErrSteerDelivering
		}
		return MessageResult{}, err
	}
	response := plane.Deliver(ctx, codexdriver.Request{Version: codexdriver.ProtocolVersion, MethodID: method, BindingID: binding.ID,
		NativeThreadID: binding.NativeLocator, ExpectedTurnID: status.ActiveTurnID, InputID: message.Turn.NativeInputID, Text: text})
	switch response.Outcome {
	case "succeeded":
		manager.admitted(ctx, message, response.ActiveTurnID, method == codexdriver.StartTurnMethodID)
		into := ""
		if method == codexdriver.SteerMethodID {
			into = response.ActiveTurnID
			if err := manager.store.MarkSteeredInto(ctx, input.TurnID, into); err != nil {
				return MessageResult{}, err
			}
		}
		if err := manager.store.FinishDirectSteer(ctx, author, input.IdempotencyKey, "accepted", "", into); err != nil {
			return MessageResult{}, err
		}
		return manager.messageResult(ctx, binding.ID, input.TurnID, replayed)
	case "failed":
		if err := manager.store.DeferDirect(ctx, input.TurnID); err != nil {
			return MessageResult{}, err
		}
		if err := manager.store.FinishDirectSteer(ctx, author, input.IdempotencyKey, "missed", response.Code, ""); err != nil {
			return MessageResult{}, err
		}
		return MessageResult{}, SteerMissedError{Reason: response.Code}
	default:
		manager.uncertain(ctx, message, response.Code+": "+response.Summary)
		if err := manager.store.FinishDirectSteer(ctx, author, input.IdempotencyKey, "uncertain", response.Code, ""); err != nil {
			return MessageResult{}, err
		}
		return manager.messageResult(ctx, binding.ID, input.TurnID, replayed)
	}
}

func (manager *NativeManager) replaySteer(ctx context.Context, bindingID string, record store.DirectSteer) (MessageResult, error) {
	switch record.Outcome {
	case "accepted", "uncertain":
		return manager.messageResult(ctx, bindingID, record.TurnID, true)
	case "missed":
		if record.Reason == "delivering" {
			return MessageResult{}, ErrSteerDelivering
		}
		if record.Reason == "not_head" || record.Reason == "not_pending" || record.Reason == "worker_unavailable" || record.Reason == "state_unknown" {
			return MessageResult{}, NotSteerableError{Reason: record.Reason}
		}
		return MessageResult{}, SteerMissedError{Reason: record.Reason}
	default:
		return MessageResult{}, ErrSteerDelivering
	}
}

// dispatchLock serializes submissions for one worker, so messages go out in
// order and an operation and the background pass never race for the head.
func (manager *NativeManager) dispatchLock(bindingID string) *sync.Mutex {
	manager.mu.Lock()
	defer manager.mu.Unlock()
	if manager.directLocks == nil {
		manager.directLocks = map[string]*sync.Mutex{}
	}
	lock := manager.directLocks[bindingID]
	if lock == nil {
		lock = &sync.Mutex{}
		manager.directLocks[bindingID] = lock
	}
	return lock
}

// dispatchDirectNow gives the operation that queued a message one bounded try;
// anything left waits for the background pass.
func (manager *NativeManager) dispatchDirectNow(ctx context.Context, bindingID string) {
	attempt, cancel := context.WithTimeout(context.WithoutCancel(ctx), directDispatchTimeout)
	defer cancel()
	manager.dispatchDirect(attempt, bindingID)
}

const (
	directDispatchTimeout = 10 * time.Second
	// directReconcileEvery paces the look for a late arrival of an uncertain
	// message's old key, in background passes.
	directReconcileEvery = 15
)

// openCodePromptRetries is how many more times an uncertain prompt is sent
// under the same message ID, spaced by openCodeRetryDelay, before it is left
// uncertain.
const openCodePromptRetries = 2

var openCodeRetryDelay = 250 * time.Millisecond

// directPassInterval is how often the background pass retries waiting messages.
var directPassInterval = time.Second

// directSubmitter submits one message to a worker's live harness. It returns
// whether the next queued message may be tried now.
type directSubmitter struct {
	// ready reports whether the harness can take a message now.
	ready func() bool
	// nativeKey is the key the native history will carry for the message.
	nativeKey func(session, inputID, chatID string) (string, error)
	// submit sends text and records the answer; more reports that the next
	// message may be tried at once.
	submit func(ctx context.Context, message store.DirectMessage, session, text string) (more bool)
}

// dispatchDirect submits a worker's waiting messages in order, as far as the
// harness takes them. A busy harness, a pause, a missing controller or an
// unreadable author name leave the rest waiting.
func (manager *NativeManager) dispatchDirect(ctx context.Context, bindingID string) {
	lock := manager.dispatchLock(bindingID)
	lock.Lock()
	defer lock.Unlock()
	for ctx.Err() == nil {
		binding, err := manager.store.Get(ctx, bindingID)
		if err != nil || binding.BindingState != "managed" || binding.PauseState != "none" || binding.ControllerState != "ready" || binding.NativeLocator == "" {
			return
		}
		message, found, err := manager.store.NextDirect(ctx, bindingID)
		if err != nil || !found {
			return
		}
		submitter, ok := manager.directSubmitterFor(binding)
		if !ok || !submitter.ready() {
			return
		}
		name, err := manager.authorName(ctx, message.Turn.AuthorMemberID)
		if err != nil {
			return
		}
		session := binding.NativeLocator
		key, err := submitter.nativeKey(session, message.Turn.NativeInputID, message.Turn.DirectMessageID)
		if err != nil {
			return
		}
		text := directHeader(message.Turn.DirectMessageID, headerName(name)) + message.Text
		// The attempt is committed before the native call: a crash from here on
		// leaves a row that is reconciled before anything is sent again.
		if _, err := manager.store.BeginDirectSubmission(ctx, message.Turn.TurnID, session, key, text); err != nil {
			return
		}
		attempted, cancel := context.WithTimeout(context.WithoutCancel(ctx), directDispatchTimeout)
		more := submitter.submit(attempted, message, session, text)
		cancel()
		if !more {
			return
		}
	}
}

func (manager *NativeManager) authorName(ctx context.Context, author string) (string, error) {
	if author == operatorAuthor {
		return "the operator", nil
	}
	manager.mu.Lock()
	directory := manager.members
	manager.mu.Unlock()
	if directory == nil {
		return "", errors.New("no member directory")
	}
	return directory.MemberDisplayName(ctx, author)
}

// finishNative settles a message after a native answer that did not run through
// a recording driver: the same outcomes, in the same store, as the drivers use.
func (manager *NativeManager) admitted(ctx context.Context, message store.DirectMessage, nativeTurnID string, started bool) {
	at := time.Time{}
	if started {
		at = time.Now()
	}
	_ = manager.store.Admit(ctx, message.Turn.TurnID, nativeTurnID, at)
}

func (manager *NativeManager) refused(ctx context.Context, message store.DirectMessage, code string) {
	// A busy harness returns the message to waiting; any other definite refusal
	// ends it. The store applies that rule.
	_ = manager.store.Reject(ctx, message.Turn.TurnID, code)
}

func (manager *NativeManager) uncertain(ctx context.Context, message store.DirectMessage, detail string) {
	_ = manager.store.Uncertain(ctx, message.Turn.TurnID, detail)
}

func (manager *NativeManager) directSubmitterFor(binding store.Binding) (directSubmitter, bool) {
	switch binding.AdapterID {
	case codex.AdapterID:
		return manager.codexSubmitter(binding)
	case claude.AdapterID:
		return manager.claudeSubmitter(binding)
	case managedopencode.AdapterID:
		return manager.openCodeSubmitter(binding)
	case acp.AdapterID:
		return manager.copilotSubmitter(binding)
	}
	return directSubmitter{}, false
}

func (manager *NativeManager) codexSubmitter(binding store.Binding) (directSubmitter, bool) {
	control := manager.currentControl(binding.ID)
	if control == nil {
		return directSubmitter{}, false
	}
	plane, ok := control.plane.(interface {
		Deliver(context.Context, codexdriver.Request) codexdriver.Response
	})
	if !ok {
		return directSubmitter{}, false
	}
	return directSubmitter{
		// A thread that reads busy keeps the message queued, so it is not marked
		// attempting and back every pass. Any other answer goes on to the start,
		// which makes its own check.
		ready: func() bool {
			ctx, cancel := context.WithTimeout(context.Background(), directDispatchTimeout)
			defer cancel()
			status := plane.Deliver(ctx, codexdriver.Request{
				Version: codexdriver.ProtocolVersion, MethodID: codexdriver.StatusMethodID, BindingID: binding.ID, NativeThreadID: binding.NativeLocator,
			})
			return status.Status != "busy"
		},
		nativeKey: func(_, inputID, _ string) (string, error) { return inputID, nil },
		submit: func(ctx context.Context, message store.DirectMessage, session, text string) bool {
			// The thread must be idle: a start while a turn runs would be folded
			// into it and its reply could not be told apart, so the driver
			// answers busy and the message keeps its place.
			response := plane.Deliver(ctx, codexdriver.Request{
				Version: codexdriver.ProtocolVersion, MethodID: codexdriver.StartTurnMethodID, BindingID: binding.ID,
				NativeThreadID: session, InputID: message.Turn.NativeInputID, Text: text,
			})
			return manager.settleDriverResponse(ctx, message, response.Outcome, response.Code, response.Summary, response.ActiveTurnID, response.ReceiptState == "turn_started")
		},
	}, true
}

func (manager *NativeManager) claudeSubmitter(binding store.Binding) (directSubmitter, bool) {
	manager.mu.Lock()
	control := manager.claudeControls[binding.ID]
	manager.mu.Unlock()
	if control == nil || claudeControlDone(control) {
		return directSubmitter{}, false
	}
	plane, ok := control.plane.(interface {
		Deliver(context.Context, claudedriver.Request) claudedriver.Response
	})
	if !ok {
		return directSubmitter{}, false
	}
	return directSubmitter{
		ready: func() bool { return true },
		nativeKey: func(session, inputID, _ string) (string, error) {
			return claudedriver.CommandUUID(session, inputID)
		},
		submit: func(ctx context.Context, message store.DirectMessage, session, text string) bool {
			command, err := claudedriver.CommandUUID(session, message.Turn.NativeInputID)
			if err != nil {
				manager.refused(ctx, message, "invalid_request")
				return false
			}
			// Claude queues the message behind a running turn on its own and gives
			// it its own result, so it is submitted at once.
			response := plane.Deliver(ctx, claudedriver.Request{
				Version: claudedriver.ProtocolVersion, BindingID: binding.ID, NativeSessionID: session,
				InputID: message.Turn.NativeInputID, CommandUUID: command, Text: text,
			})
			return manager.settleDriverResponse(ctx, message, response.Outcome, response.Code, response.Summary, "", false)
		},
	}, true
}

// settleDriverResponse records the answer of a delivery driver. The driver's
// own recorder has normally written it already; each call here is idempotent,
// so the message is settled whether or not a recorder is set.
func (manager *NativeManager) settleDriverResponse(ctx context.Context, message store.DirectMessage, outcome, code, summary, nativeTurnID string, started bool) bool {
	switch outcome {
	case "succeeded":
		manager.admitted(ctx, message, nativeTurnID, started)
		return true
	case "failed":
		manager.refused(ctx, message, code)
		return false
	default:
		manager.uncertain(ctx, message, code+": "+summary)
		return false
	}
}

func (manager *NativeManager) openCodeSubmitter(binding store.Binding) (directSubmitter, bool) {
	control := manager.currentOpenCodeControl(binding.ID)
	if control == nil {
		return directSubmitter{}, false
	}
	prompter, ok := control.controller.(interface {
		Prompt(ctx context.Context, sessionID, id, text string) error
	})
	if !ok {
		return directSubmitter{}, false
	}
	return directSubmitter{
		ready:     func() bool { return true },
		nativeKey: func(_, inputID, _ string) (string, error) { return openCodeMessageID(inputID) },
		submit: func(ctx context.Context, message store.DirectMessage, session, text string) bool {
			id, err := openCodeMessageID(message.Turn.NativeInputID)
			if err != nil {
				manager.refused(ctx, message, "invalid_request")
				return false
			}
			// The server queues the message behind a running turn and returns the
			// item under the ID chosen here.
			// A duplicate ID is idempotent here, so an answer that cannot be told is
			// tried again under the same ID a few times before it is left
			// uncertain.
			for attempt := 0; ; attempt++ {
				err = prompter.Prompt(ctx, session, id, text)
				var failure *managedopencode.PromptError
				switch {
				case err == nil:
					manager.admitted(ctx, message, "", false)
					return true
				case errors.As(err, &failure) && failure.DefiniteNoEffect:
					manager.refused(ctx, message, "native_not_executed")
					return false
				case attempt < openCodePromptRetries && ctx.Err() == nil:
					select {
					case <-time.After(openCodeRetryDelay):
					case <-ctx.Done():
					}
				default:
					manager.uncertain(ctx, message, err.Error())
					return false
				}
			}
		},
	}, true
}

// openCodeMessageID is the OpenCode message ID of a direct message: msg_ and the
// 26-character suffix of its input ID.
func openCodeMessageID(inputID string) (string, error) {
	if !turnlog.ValidID("inp", inputID) {
		return "", errors.New("invalid input ID")
	}
	return "msg_" + strings.TrimPrefix(inputID, "inp_"), nil
}

func (manager *NativeManager) copilotSubmitter(binding store.Binding) (directSubmitter, bool) {
	manager.mu.Lock()
	control := manager.copilotControls[binding.ID]
	manager.mu.Unlock()
	if control == nil || channelClosed(control.controller.Done()) {
		return directSubmitter{}, false
	}
	bridge, ok := control.bridge.(interface {
		SubmitDirect(inputID, text string) error
		PromptOpen() bool
	})
	if !ok {
		return directSubmitter{}, false
	}
	return directSubmitter{
		// ACP runs one prompt at a time: nothing goes out while one is open or
		// the controller is busy. A message whose delivery is uncertain does not
		// hold the ones behind it.
		ready: func() bool { return !bridge.PromptOpen() && control.controller.Idle() },
		// No ID passes through ACP; the header's chat ID is the marker.
		nativeKey: func(_, _, chatID string) (string, error) { return chatID, nil },
		submit: func(ctx context.Context, message store.DirectMessage, session, text string) bool {
			if err := bridge.SubmitDirect(message.Turn.NativeInputID, text); err != nil {
				// A refusal before anything was sent ends the message for good.
				code := "native_not_executed"
				var refusal *copilotbridge.DirectRefusal
				if errors.As(err, &refusal) {
					code = refusal.Code
				}
				manager.refused(ctx, message, code)
			}
			// The prompt now runs to its result in the background; the next
			// message waits until it is done.
			return false
		},
	}, true
}

// RunDirectDispatcher submits waiting direct messages as the harnesses become
// able to take them, and looks for the late arrival of an uncertain message's
// old key. It is a retry of the same ordered queue, not a second scheduler: a
// message is never sent to interrupt a turn.
func (manager *NativeManager) RunDirectDispatcher(ctx context.Context) {
	ticker := time.NewTicker(directPassInterval)
	defer ticker.Stop()
	pass := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		pass++
		listed, cancel := context.WithTimeout(ctx, persistenceTimeout)
		bindings, err := manager.store.QueuedDirectBindings(listed)
		cancel()
		if err == nil {
			for _, bindingID := range bindings {
				manager.dispatchDirectNow(ctx, bindingID)
			}
		}
		if pass%directReconcileEvery == 0 {
			listed, cancel = context.WithTimeout(ctx, persistenceTimeout)
			uncertain, err := manager.store.HasUncertainDirect(listed)
			cancel()
			if err == nil && uncertain {
				_ = manager.reconcileTurnLog(ctx)
			}
		}
	}
}
