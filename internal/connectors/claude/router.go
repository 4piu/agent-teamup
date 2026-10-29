package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/settings"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// P6 (temporary, until Claude Code supplies conversation identity per call;
// upstream #41836). Every Claude BYOC room tool carries a required session_id
// that the agent copies from the SessionStart context line Teamup's command
// hook injects. The router serves exactly one current conversation: the
// startup session ID, then the latest accepted SessionStart report. A call
// naming any other conversation is refused, which keeps switched-away
// conversations offline and stops typos or invented IDs before they can join.
// If a switch report is missing or delayed, the correct ID is refused until
// the report arrives or Claude restarts. The server's stored enrollment
// authorizes the current one.

// EnrollFunc performs one explicit join for subject with an intent key.
type EnrollFunc func(ctx context.Context, subject, key string) (localroom.JoinResult, error)

// PushConnectorFunc builds a push-capable connector (native delivery through
// this Claude process) for subject.
type PushConnectorFunc func(ctx context.Context, subject string) (*Connector, error)

type Router struct {
	ctx     context.Context
	cancel  context.CancelFunc
	factory RoomFactory
	enroll  EnrollFunc
	push    PushConnectorFunc // nil: no native route; the current conversation is pull-only
	// recordRoot is the Teamup project whose Claude event records each BYOC
	// connector follows for display; empty disables following.
	recordRoot string
	// stopping reports a definite "server is stopping" refusal, which wrote
	// nothing: join retries it briefly with the same intent key.
	stopping func(error) bool
	// joinBackoff is the wait before retry attempt+1 of a stopping join.
	joinBackoff func(attempt int) time.Duration
	// joinResultReady is a test barrier after join has assembled its result and
	// before presentation. Production leaves it nil.
	joinResultReady func()

	mu      sync.Mutex
	closed  bool
	current string
	active  *Connector                         // the current conversation's attachment, if any
	pins    map[string]*connectorchat.PinOwner // survives A → B → A and child teardown; never evict pins in-process
	// retirements the router has started; a new native pump never starts
	// while any is unfinished. Completed ones are dropped unless cleanup
	// failed, so Close keeps reporting that failure.
	retirements []*retirement
	joins       sync.WaitGroup
	// reattaching holds each subject with a running background reattach;
	// reattaches tracks them so Close waits for them.
	reattaching   map[string]*reattachState
	reattaches    sync.WaitGroup
	reattachOnce  sync.Once
	reattachesEnd chan struct{} // closes once every reattach admitted before Close has ended
	// reattachInterval paces a reattach while the server is down. Tests set
	// it, and the two hooks, before any reattach starts: reattachAttached runs
	// after an attempt attached but before the loop decides to end, and
	// reattachEnded after a loop has ended.
	reattachInterval func() time.Duration
	reattachAttached func(string)
	reattachEnded    func(string)
	// joinsDone closes once every join admitted before Close has finished;
	// Close admits no further join, so it is created once and shared.
	joinsOnce sync.Once
	joinsDone chan struct{}
}

// maxJoinAttempts bounds a join's retries of a definite server_stopping.
const maxJoinAttempts = 5

// retirement is the router's record of taking one attachment down. It is
// created under router.mu before teardown starts and completes only when the
// connector is permanently closed (it can never start another pump), its pump
// has exited, and room cleanup has returned. Waiters that give up keep no
// ownership: the record stays reachable, and every later waiter sees the same
// completion and the same cleanup outcome.
type retirement struct {
	done chan struct{}
	err  error // the cleanup outcome; read only after done
}

func (router *Router) retireLocked(connector *Connector) *retirement {
	record := &retirement{done: make(chan struct{})}
	router.retirements = append(router.retirements, record)
	go func() {
		// No deadline: completion means the pump really drained.
		record.err = connector.Close(context.Background())
		close(record.done)
	}()
	return record
}

func (record *retirement) finished() bool {
	select {
	case <-record.done:
		return true
	default:
		return false
	}
}

// wait reports a completed outcome even when ctx has already expired, and
// waits within ctx only while the retirement is unfinished.
func (record *retirement) wait(ctx context.Context) error {
	if record.finished() {
		return record.err
	}
	select {
	case <-record.done:
		return record.err
	case <-ctx.Done():
		return fmt.Errorf("Teamup delivery did not stop: %w", ctx.Err())
	}
}

func NewRouter(ctx context.Context, startupSubject string, factory RoomFactory, enroll EnrollFunc) (*Router, error) {
	if ctx == nil || factory == nil || enroll == nil {
		return nil, errors.New("Claude router requires a context, room factory and enrollment")
	}
	if canonical, err := canonicalSubject(startupSubject); err != nil || canonical != startupSubject {
		return nil, errors.New("startup Claude session ID must be a canonical UUID")
	}
	routerCtx, cancel := context.WithCancel(ctx)
	return &Router{ctx: routerCtx, cancel: cancel, factory: factory, enroll: enroll, current: startupSubject, pins: make(map[string]*connectorchat.PinOwner),
		reattaching: make(map[string]*reattachState), reattachInterval: localroom.DormantProbeInterval,
		reattachAttached: func(string) {}, reattachEnded: func(string) {},
		stopping:    func(err error) bool { return localroom.APIErrorCode(err) == "server_stopping" },
		joinBackoff: func(attempt int) time.Duration { return time.Duration(attempt+1) * 250 * time.Millisecond }}, nil
}

// EnablePush makes the current conversation's attachment push-capable.
func (router *Router) EnablePush(push PushConnectorFunc) {
	router.mu.Lock()
	router.push = push
	router.mu.Unlock()
}

var (
	errSessionIDRequired = errors.New("session_id is required: pass the value from the latest 'Teamup session_id' line in your context (or run: echo $CLAUDE_CODE_SESSION_ID)")
	errRouterClosed      = errors.New("Claude connector is closed")
	errDeliveryStopping  = errors.New("the previous conversation's Teamup delivery is still stopping; try again shortly")
)

func validSessionID(value string) (string, error) {
	if value == "" {
		return "", errSessionIDRequired
	}
	canonical, err := canonicalSubject(value)
	if err != nil || canonical != value {
		return "", fmt.Errorf("session_id must be your canonical Claude session UUID: %w", errSessionIDRequired)
	}
	return value, nil
}

// notCurrentError refuses a conversation the process does not currently serve.
func notCurrentError(subject string) error {
	return fmt.Errorf("session_id %s is not the conversation this Claude process currently serves (the startup session or the latest SessionStart report); use the session_id from your latest 'Teamup session_id' context line", subject)
}

// pruneRetirementsLocked drops cleanly completed retirements and reports
// whether any retirement is still unfinished.
func (router *Router) pruneRetirementsLocked() bool {
	kept := router.retirements[:0]
	unfinished := false
	for _, record := range router.retirements {
		switch {
		case !record.finished():
			unfinished = true
			kept = append(kept, record)
		case record.err != nil:
			kept = append(kept, record)
		}
	}
	clear(router.retirements[len(kept):])
	router.retirements = kept
	return unfinished
}

// resolve returns the current conversation's attachment for a room tool
// call, creating it on first use. A call naming any other conversation is
// refused before it reaches the server.
func (router *Router) resolve(sessionID string) (*Connector, error) {
	subject, err := validSessionID(sessionID)
	if err != nil {
		return nil, err
	}
	router.mu.Lock()
	defer router.mu.Unlock()
	if router.closed {
		return nil, errRouterClosed
	}
	if subject != router.current {
		return nil, notCurrentError(subject)
	}
	if router.active != nil {
		return router.active, nil
	}
	var connector *Connector
	owner := router.pins[subject]
	if owner == nil {
		owner, _ = connectorchat.NewPinOwner(nil)
		router.pins[subject] = owner
	}
	childCtx := connectorchat.WithPinOwner(router.ctx, owner)
	unfinished := router.pruneRetirementsLocked()
	if router.push != nil {
		if unfinished {
			return nil, errDeliveryStopping
		}
		connector, err = router.push(childCtx, subject)
	} else {
		connector, err = NewBYOCConnector(childCtx, subject, router.factory)
	}
	if err != nil {
		return nil, err
	}
	connector.followEventRecord(router.recordRoot)
	router.active = connector
	return connector, nil
}

// reattachState is one running reattach loop. rerun records an activation
// that arrived while the loop was running.
type reattachState struct{ rerun bool }

// errReattachAgain makes a loop that succeeded try once more, because the
// conversation was activated again while it ran.
var errReattachAgain = errors.New("the conversation was activated again during its reattach")

// reattach makes subject's joined member available again without a room call,
// when this process starts and after Claude switches conversations. It is
// lookup-only and passive: it never joins and never starts the server, and it
// waits while the server is down. It stops for good once subject is no longer
// current, the router closes, or the room refuses the conversation (not
// joined, dismissed, pin conflict, managed): only an explicit join or a later
// switch changes those. A loop's decision to end and its removal from
// reattaching happen under one lock, so an activation is never lost: it either
// reruns the running loop or starts a new one.
func (router *Router) reattach(subject string) {
	router.mu.Lock()
	if router.closed || router.current != subject {
		router.mu.Unlock()
		return
	}
	if state := router.reattaching[subject]; state != nil {
		state.rerun = true
		router.mu.Unlock()
		return
	}
	state := &reattachState{}
	router.reattaching[subject] = state
	router.reattaches.Add(1)
	router.mu.Unlock()
	go func() {
		defer router.reattaches.Done()
		defer router.endReattach(subject, state) // the router closed
		_ = connectorchat.AttachWhenRunning(router.ctx, func(context.Context) error {
			connector, err := router.resolve(subject)
			if err == nil {
				_, err = connector.readyBYOCPassive()
			}
			if err == nil {
				router.reattachAttached(subject)
			}
			if err == nil && !router.finishReattach(subject, state) {
				return errReattachAgain
			}
			return err
		}, func(err error) bool { return router.reattachFinal(subject, state, err) }, router.reattachInterval)
		router.reattachEnded(subject)
	}()
}

// finishReattach ends a successful loop unless the conversation was activated
// again while it ran.
func (router *Router) finishReattach(subject string, state *reattachState) bool {
	router.mu.Lock()
	defer router.mu.Unlock()
	if state.rerun && !router.closed && router.current == subject {
		state.rerun = false
		return false
	}
	router.endReattachLocked(subject, state)
	return true
}

// reattachFinal decides, and on a final error ends, the loop in one step. An
// activation that arrived during the failed attempt outranks that attempt's
// refusal: the loop tries once more with the current connector, and only a
// refusal from that fresh attempt ends it.
func (router *Router) reattachFinal(subject string, state *reattachState, err error) bool {
	_, refused := enrollmentRefusal(err)
	router.mu.Lock()
	defer router.mu.Unlock()
	if errors.Is(err, errRouterClosed) || router.closed {
		router.endReattachLocked(subject, state)
		return true
	}
	if state.rerun && router.current == subject {
		state.rerun = false
		return false
	}
	if refused || router.current != subject {
		router.endReattachLocked(subject, state)
		return true
	}
	return false
}

func (router *Router) endReattach(subject string, state *reattachState) {
	router.mu.Lock()
	defer router.mu.Unlock()
	router.endReattachLocked(subject, state)
}

func (router *Router) endReattachLocked(subject string, state *reattachState) {
	if router.reattaching[subject] == state {
		delete(router.reattaching, subject)
	}
}

func (router *Router) currentSubject() string {
	router.mu.Lock()
	defer router.mu.Unlock()
	return router.current
}

// switchTo records that Claude now shows subject and retires the previous
// attachment, which takes that member offline and stops its pump. The
// retirement is recorded before the lock is released, so no new pump can
// start until it completes; this call only waits for it within a bound.
func (router *Router) switchTo(ctx context.Context, subject string) error {
	router.mu.Lock()
	if router.closed {
		router.mu.Unlock()
		return errRouterClosed
	}
	if subject == router.current {
		router.mu.Unlock()
		return nil
	}
	router.current = subject
	var record *retirement
	if router.active != nil {
		record = router.retireLocked(router.active)
		router.active = nil
	}
	router.mu.Unlock()
	if record == nil {
		return nil
	}
	closeCtx, cancel := context.WithTimeout(ctx, closeTimeout)
	defer cancel()
	return record.wait(closeCtx)
}

// hookOrigin rejects calls the model made to a hook-only entry point: model
// tool calls carry Claude's claudecode/toolUseId metadata, hook calls do not
// (P4 evidence on the tested path). Under P6's relaxed threat model this
// stops ordinary model use; an origin the SDK cannot distinguish (an explicit
// null _meta, never observed) is an accepted residual risk.
func hookOrigin(request *mcp.CallToolRequest) error {
	if request != nil && request.Params != nil && request.Params.Meta != nil {
		if _, model := request.Params.Meta["claudecode/toolUseId"]; model {
			return errors.New("this Teamup entry point is for Claude's lifecycle hooks, not model use")
		}
	}
	return nil
}

// Tool inputs: the shared request plus the required Claude session_id.
type sessionInput struct {
	SessionID string `json:"session_id" jsonschema:"your Claude session ID, from the latest 'Teamup session_id' context line"`
}
type sessionHistoryInput struct {
	SessionID string `json:"session_id" jsonschema:"your Claude session ID, from the latest 'Teamup session_id' context line"`
	connectorchat.HistoryRequest
}
type sessionInboxInput struct {
	SessionID string `json:"session_id" jsonschema:"your Claude session ID, from the latest 'Teamup session_id' context line"`
	connectorchat.MailboxRequest
}
type sessionMessageInput struct {
	SessionID string `json:"session_id" jsonschema:"your Claude session ID, from the latest 'Teamup session_id' context line"`
	connectorchat.MessageRequest
}
type sessionSnapshotInput struct {
	SessionID string `json:"session_id" jsonschema:"your Claude session ID, from the latest 'Teamup session_id' context line"`
	connectorchat.SnapshotRequest
}
type sessionInstructionsInput struct {
	SessionID string `json:"session_id" jsonschema:"your Claude session ID, from the latest 'Teamup session_id' context line"`
	connectorchat.ReadInstructionsRequest
}
type sessionSendInput struct {
	SessionID string `json:"session_id" jsonschema:"your Claude session ID, from the latest 'Teamup session_id' context line"`
	connectorchat.SendRequest
}
type sessionCreateChannelInput struct {
	SessionID string `json:"session_id" jsonschema:"your Claude session ID, from the latest 'Teamup session_id' context line"`
	connectorchat.CreateChannelInput
}
type sessionUpdateChannelInput struct {
	SessionID string `json:"session_id" jsonschema:"your Claude session ID, from the latest 'Teamup session_id' context line"`
	connectorchat.UpdateChannelInput
}
type sessionSetInstructionInput struct {
	SessionID string `json:"session_id" jsonschema:"your Claude session ID, from the latest 'Teamup session_id' context line"`
	connectorchat.SetInstructionInput
}
type sessionSetRoomInstructionsInput struct {
	SessionID string `json:"session_id" jsonschema:"your Claude session ID, from the latest Teamup session_id context line"`
	connectorchat.SetRoomInstructionsInput
}
type sessionSetChannelAgentsInput struct {
	SessionID string `json:"session_id" jsonschema:"your Claude session ID, from the latest 'Teamup session_id' context line"`
	connectorchat.SetChannelAgentsInput
}
type sessionArchiveChannelInput struct {
	SessionID string `json:"session_id" jsonschema:"your Claude session ID, from the latest 'Teamup session_id' context line"`
	connectorchat.ArchiveChannelInput
}
type sessionWorkerConversationInput struct {
	SessionID string `json:"session_id" jsonschema:"your Claude session ID, from the latest 'Teamup session_id' context line"`
	connectorchat.WorkerConversationInput
}
type sessionWorkerMessageInput struct {
	SessionID string `json:"session_id" jsonschema:"your Claude session ID, from the latest 'Teamup session_id' context line"`
	connectorchat.WorkerMessageInput
}
type sessionWorkerAddInput struct {
	SessionID string `json:"session_id" jsonschema:"your Claude session ID"`
	connectorchat.WorkerAddInput
}
type sessionWorkerRemoveInput struct {
	SessionID string `json:"session_id" jsonschema:"your Claude session ID"`
	connectorchat.WorkerRemoveInput
}
type sessionWorkerControlInput struct {
	SessionID string `json:"session_id" jsonschema:"your Claude session ID"`
	connectorchat.WorkerControlInput
}

// addSessionRoomAdminTool routes one room-administration tool to the
// conversation named by session_id, without passing session_id on.
func addSessionRoomAdminTool[Input any](server *mcp.Server, router *Router, name string, session func(Input) (string, any)) {
	mcp.AddTool(server, &mcp.Tool{Name: name, Description: connectorchat.RoomAdminToolDescription(name)},
		func(ctx context.Context, request *mcp.CallToolRequest, input Input) (*mcp.CallToolResult, any, error) {
			sessionID, inner := session(input)
			connector, err := router.resolve(sessionID)
			if err != nil {
				return nil, nil, err
			}
			raw, err := json.Marshal(inner)
			if err != nil {
				return nil, nil, err
			}
			return connector.roomAdmin(ctx, request, name, raw)
		})
}

type sessionAcknowledgeInput struct {
	SessionID string `json:"session_id" jsonschema:"your Claude session ID, from the latest 'Teamup session_id' context line"`
	connectorchat.AcknowledgeEntriesInput
}
type sessionReactInput struct {
	SessionID string `json:"session_id" jsonschema:"your Claude session ID, from the latest 'Teamup session_id' context line"`
	connectorchat.ReactInput
}
type sessionReactionsInput struct {
	SessionID string `json:"session_id" jsonschema:"your Claude session ID, from the latest 'Teamup session_id' context line"`
	connectorchat.ReactionsRequest
}
type sessionQuestionSubmitInput struct {
	SessionID string `json:"session_id" jsonschema:"your Claude session ID, from the latest 'Teamup session_id' context line"`
	connectorchat.QuestionBatchSubmitInput
}
type sessionQuestionWithdrawInput struct {
	SessionID string `json:"session_id" jsonschema:"your Claude session ID, from the latest 'Teamup session_id' context line"`
	connectorchat.QuestionBatchWithdrawInput
}
type sessionQuestionBatchesInput struct {
	SessionID string `json:"session_id" jsonschema:"your Claude session ID, from the latest 'Teamup session_id' context line"`
	connectorchat.QuestionBatchesRequest
}

// addSessionMailboxTool routes one rendered tool to the conversation named by
// session_id, without passing session_id on.
func addSessionMailboxTool[Input any](server *mcp.Server, router *Router, name, description string, session func(Input) (string, any)) {
	mcp.AddTool(server, &mcp.Tool{Name: name, Description: description},
		func(ctx context.Context, request *mcp.CallToolRequest, input Input) (*mcp.CallToolResult, any, error) {
			sessionID, inner := session(input)
			connector, err := router.resolve(sessionID)
			if err != nil {
				return nil, nil, err
			}
			return connector.mailboxEntry(ctx, request, name, inner)
		})
}

type sessionLeaveInput struct {
	SessionID string `json:"session_id" jsonschema:"your Claude session ID, from the latest Teamup session_id context line"`
	connectorchat.LeaveInput
}

// claudeJoinInput is the join input with session_id required, since Claude
// does not supply conversation identity per call (#41836).
type claudeJoinInput struct {
	SessionID      string `json:"session_id" jsonschema:"your Claude session ID, from the latest 'Teamup session_id' context line"`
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
	presentation       *settings.Settings              `json:"-"`
}

func (router *Router) NewServer() *mcp.Server {
	instructions := "Teamup is a local chatroom. Pass session_id on every Teamup tool call: use the value from the latest 'Teamup session_id' line in your context, or run `echo $CLAUDE_CODE_SESSION_ID`. A conversation must join once (join tool, or /teamup-join) before using the room. Current channel instructions arrive with your first Teamup tool result. Recipients and channel are explicit; messages have urgent, normal or low intent."
	server := mcp.NewServer(&claudeImplementation, &mcp.ServerOptions{Instructions: instructions, Capabilities: &mcp.ServerCapabilities{}})
	mcp.AddTool(server, &mcp.Tool{Name: "join", Description: "Join this Claude conversation to the Teamup room once. session_id is your Claude session ID; idempotency_key is a new key for this join (reuse it only to retry the same join)."}, router.joinResult)
	mcp.AddTool(server, &mcp.Tool{Name: "leave", Description: connectorchat.LeaveDescription},
		func(ctx context.Context, request *mcp.CallToolRequest, input sessionLeaveInput) (*mcp.CallToolResult, any, error) {
			if err := connectorchat.ValidateJoinKey(input.IdempotencyKey); err != nil {
				return nil, nil, err
			}
			connector, err := router.resolve(input.SessionID)
			if err != nil {
				return nil, nil, err
			}
			return connector.leave(ctx, request, input.LeaveInput)
		})
	mcp.AddTool(server, &mcp.Tool{Name: "status", Description: "Report this Claude conversation's Teamup membership and connectivity."},
		func(ctx context.Context, request *mcp.CallToolRequest, input sessionInput) (*mcp.CallToolResult, any, error) {
			connector, err := router.resolve(input.SessionID)
			if err != nil {
				return nil, nil, err
			}
			return connector.status(ctx, request, statusInput{})
		})
	mcp.AddTool(server, &mcp.Tool{Name: "session_check", Description: "Claude SessionStart hook entry: records the conversation Claude now shows in this process. Not for model use."}, router.sessionCheck)
	mcp.AddTool(server, &mcp.Tool{Name: "session_event", Description: "Claude lifecycle hook entry for Teamup availability. Not for model use."}, router.sessionEvent)
	mcp.AddTool(server, &mcp.Tool{Name: "room_snapshot", Description: connectorchat.MailboxToolDescription("room_snapshot")},
		func(ctx context.Context, request *mcp.CallToolRequest, input sessionSnapshotInput) (*mcp.CallToolResult, any, error) {
			connector, err := router.resolve(input.SessionID)
			if err != nil {
				return nil, nil, err
			}
			return connector.roomSnapshot(ctx, request, input.SnapshotRequest)
		})
	mcp.AddTool(server, &mcp.Tool{Name: "read_instructions", Description: connectorchat.MailboxToolDescription("read_instructions"), InputSchema: claudeRoomInstructionsSchema()},
		func(ctx context.Context, request *mcp.CallToolRequest, input sessionInstructionsInput) (*mcp.CallToolResult, any, error) {
			connector, err := router.resolve(input.SessionID)
			if err != nil {
				return nil, nil, err
			}
			return connector.readInstructions(ctx, request, input.ReadInstructionsRequest)
		})
	mcp.AddTool(server, &mcp.Tool{Name: "history", Description: connectorchat.MailboxToolDescription("history")},
		func(ctx context.Context, request *mcp.CallToolRequest, input sessionHistoryInput) (*mcp.CallToolResult, any, error) {
			connector, err := router.resolve(input.SessionID)
			if err != nil {
				return nil, nil, err
			}
			return connector.history(ctx, request, input.HistoryRequest)
		})
	mcp.AddTool(server, &mcp.Tool{Name: "inbox", Description: connectorchat.MailboxToolDescription("inbox")},
		func(ctx context.Context, request *mcp.CallToolRequest, input sessionInboxInput) (*mcp.CallToolResult, any, error) {
			connector, err := router.resolve(input.SessionID)
			if err != nil {
				return nil, nil, err
			}
			return connector.inbox(ctx, request, input.MailboxRequest)
		})
	mcp.AddTool(server, &mcp.Tool{Name: "message", Description: connectorchat.MailboxToolDescription("message")},
		func(ctx context.Context, request *mcp.CallToolRequest, input sessionMessageInput) (*mcp.CallToolResult, any, error) {
			connector, err := router.resolve(input.SessionID)
			if err != nil {
				return nil, nil, err
			}
			return connector.message(ctx, request, input.MessageRequest)
		})
	mcp.AddTool(server, &mcp.Tool{Name: "send", Description: connectorchat.MailboxToolDescription("send"), InputSchema: connectorchat.SendToolSchema[sessionSendInput]()},
		func(ctx context.Context, request *mcp.CallToolRequest, input sessionSendInput) (*mcp.CallToolResult, any, error) {
			connector, err := router.resolve(input.SessionID)
			if err != nil {
				return nil, nil, err
			}
			return connector.send(ctx, request, input.SendRequest)
		})
	mcp.AddTool(server, &mcp.Tool{Name: "acknowledge", Description: connectorchat.MailboxToolDescription("acknowledge")},
		func(ctx context.Context, request *mcp.CallToolRequest, input sessionAcknowledgeInput) (*mcp.CallToolResult, any, error) {
			connector, err := router.resolve(input.SessionID)
			if err != nil {
				return nil, nil, err
			}
			return connector.acknowledge(ctx, request, input.AcknowledgeEntriesInput)
		})
	for _, name := range []string{connectorchat.ToolReactAdd, connectorchat.ToolReactRemove} {
		mcp.AddTool(server, &mcp.Tool{Name: name, Description: connectorchat.ReactionToolDescription(name)},
			func(ctx context.Context, request *mcp.CallToolRequest, input sessionReactInput) (*mcp.CallToolResult, any, error) {
				connector, err := router.resolve(input.SessionID)
				if err != nil {
					return nil, nil, err
				}
				return connector.mailboxEntry(ctx, request, name, input.ReactInput)
			})
	}
	mcp.AddTool(server, &mcp.Tool{Name: connectorchat.ToolReactions, Description: connectorchat.ReactionToolDescription(connectorchat.ToolReactions)},
		func(ctx context.Context, request *mcp.CallToolRequest, input sessionReactionsInput) (*mcp.CallToolResult, any, error) {
			connector, err := router.resolve(input.SessionID)
			if err != nil {
				return nil, nil, err
			}
			return connector.reactions(ctx, request, input.ReactionsRequest)
		})
	addSessionMailboxTool(server, router, connectorchat.ToolQuestionBatchSubmit, connectorchat.QuestionBatchToolDescription(connectorchat.ToolQuestionBatchSubmit),
		func(input sessionQuestionSubmitInput) (string, any) {
			return input.SessionID, input.QuestionBatchSubmitInput
		})
	addSessionMailboxTool(server, router, connectorchat.ToolQuestionBatchWithdraw, connectorchat.QuestionBatchToolDescription(connectorchat.ToolQuestionBatchWithdraw),
		func(input sessionQuestionWithdrawInput) (string, any) {
			return input.SessionID, input.QuestionBatchWithdrawInput
		})
	addSessionMailboxTool(server, router, connectorchat.ToolQuestionBatches, connectorchat.QuestionBatchToolDescription(connectorchat.ToolQuestionBatches),
		func(input sessionQuestionBatchesInput) (string, any) {
			return input.SessionID, input.QuestionBatchesRequest
		})
	addSessionRoomAdminTool(server, router, connectorchat.ToolCreateChannel, func(input sessionCreateChannelInput) (string, any) { return input.SessionID, input.CreateChannelInput })
	addSessionRoomAdminTool(server, router, connectorchat.ToolUpdateChannel, func(input sessionUpdateChannelInput) (string, any) { return input.SessionID, input.UpdateChannelInput })
	addSessionRoomAdminTool(server, router, connectorchat.ToolSetInstruction, func(input sessionSetInstructionInput) (string, any) {
		return input.SessionID, input.SetInstructionInput
	})
	addSessionRoomAdminTool(server, router, connectorchat.ToolSetRoomInstructions, func(input sessionSetRoomInstructionsInput) (string, any) {
		return input.SessionID, input.SetRoomInstructionsInput
	})
	addSessionRoomAdminTool(server, router, connectorchat.ToolSetChannelAgents, func(input sessionSetChannelAgentsInput) (string, any) {
		return input.SessionID, input.SetChannelAgentsInput
	})
	addSessionRoomAdminTool(server, router, connectorchat.ToolArchiveChannel, func(input sessionArchiveChannelInput) (string, any) {
		return input.SessionID, input.ArchiveChannelInput
	})
	addSessionRoomAdminTool(server, router, connectorchat.ToolWorkerConversation, func(input sessionWorkerConversationInput) (string, any) {
		return input.SessionID, input.WorkerConversationInput
	})
	addSessionRoomAdminTool(server, router, connectorchat.ToolWorkerMessage, func(input sessionWorkerMessageInput) (string, any) {
		return input.SessionID, input.WorkerMessageInput
	})
	addSessionRoomAdminTool(server, router, connectorchat.ToolWorkerAdd, func(input sessionWorkerAddInput) (string, any) { return input.SessionID, input.WorkerAddInput })
	addSessionRoomAdminTool(server, router, connectorchat.ToolWorkerRemove, func(input sessionWorkerRemoveInput) (string, any) { return input.SessionID, input.WorkerRemoveInput })
	addSessionRoomAdminTool(server, router, connectorchat.ToolWorkerClear, func(input sessionWorkerControlInput) (string, any) { return input.SessionID, input.WorkerControlInput })
	addSessionRoomAdminTool(server, router, connectorchat.ToolWorkerCompact, func(input sessionWorkerControlInput) (string, any) { return input.SessionID, input.WorkerControlInput })
	return server
}

func (router *Router) join(ctx context.Context, _ *mcp.CallToolRequest, input claudeJoinInput) (*mcp.CallToolResult, joinOutput, error) {
	if err := connectorchat.ValidateJoinKey(input.IdempotencyKey); err != nil {
		return nil, joinOutput{}, err
	}
	subject, err := validSessionID(input.SessionID)
	if err != nil {
		return nil, joinOutput{}, err
	}
	router.mu.Lock()
	if router.closed {
		router.mu.Unlock()
		return nil, joinOutput{}, errRouterClosed
	}
	if subject != router.current {
		router.mu.Unlock()
		return nil, joinOutput{}, notCurrentError(subject)
	}
	router.joins.Add(1)
	router.mu.Unlock()
	defer router.joins.Done()
	// Router close cancels an in-flight enrollment; one already committed is
	// still reported honestly below.
	enrollCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(router.ctx, cancel)
	defer stop()
	// The on-demand server may be idle-stopping when a join arrives. That
	// refusal is definite and the key is idempotent, so retry briefly; the
	// next attempt's ensure starts the server again.
	var result localroom.JoinResult
	for attempt := 0; ; attempt++ {
		result, err = router.enroll(enrollCtx, subject, input.IdempotencyKey)
		if err == nil || !router.stopping(err) || attempt == maxJoinAttempts-1 {
			break
		}
		timer := time.NewTimer(router.joinBackoff(attempt))
		select {
		case <-enrollCtx.Done():
			timer.Stop()
			return nil, joinOutput{}, enrollCtx.Err()
		case <-timer.C:
		}
	}
	if err != nil {
		return nil, joinOutput{}, err
	}
	output := joinOutput{Outcome: string(result.Outcome), Replayed: result.Replayed, MemberID: result.MemberID, AuthorityEpoch: result.AuthorityEpoch, EnrollmentRevision: result.EnrollmentRevision}
	if result.Outcome != localroom.JoinEnrolled {
		return nil, output, nil
	}
	output.RoomInstructions = result.RoomInstructions
	if result.RoomInstructions != nil && result.RoomInstructions.Revision > 0 {
		output.Guidance = roomMemoryGuidance
	}
	router.mu.Lock()
	owner := router.pins[subject]
	if owner == nil {
		owner, _ = connectorchat.NewPinOwner(nil)
		router.pins[subject] = owner
	}
	changed, pinErr := owner.ApplyJoin(connectorchat.PinnedMember{MemberID: result.MemberID, AuthorityEpoch: result.AuthorityEpoch}, result.Replayed)
	var retired *retirement
	if pinErr == nil && changed && subject == router.current && router.active != nil {
		retired = router.retireLocked(router.active)
		router.active = nil
	}
	router.mu.Unlock()
	if pinErr != nil {
		return nil, output, pinErr
	}
	if retired != nil {
		if err := retired.wait(enrollCtx); err != nil {
			output.Outcome, output.Reason = "joined_offline", err.Error()
			return nil, output, nil
		}
	}
	connector, err := router.resolve(subject)
	if err != nil {
		output.Outcome, output.Reason = "joined_offline", err.Error()
		return nil, output, nil
	}
	if !result.Replayed {
		connector.clearRefusal()
	}
	ready, err := connector.readyBYOCWithSettings(enrollCtx)
	if err != nil {
		output.Outcome, output.Reason = "joined_offline", err.Error()
		return nil, output, nil
	}
	output.presentation = &ready.settings
	output.Outcome = "joined_ready"
	return nil, output, nil
}

func (router *Router) sessionCheck(ctx context.Context, request *mcp.CallToolRequest, input sessionCheckInput) (*mcp.CallToolResult, sessionCheckOutput, error) {
	if err := hookOrigin(request); err != nil {
		return nil, sessionCheckOutput{}, err
	}
	subject, err := canonicalSubject(input.NativeSubject)
	if err != nil || subject != input.NativeSubject {
		return nil, sessionCheckOutput{}, errors.New("native_subject must be a canonical Claude session UUID")
	}
	if err := router.switchTo(ctx, subject); err != nil {
		return nil, sessionCheckOutput{}, fmt.Errorf("taking the previous Claude conversation offline was incomplete: %w", err)
	}
	router.reattach(subject)
	return nil, sessionCheckOutput{Matched: true, NativeSubject: subject}, nil
}

func (router *Router) sessionEvent(ctx context.Context, request *mcp.CallToolRequest, input sessionEventInput) (*mcp.CallToolResult, sessionEventOutput, error) {
	if err := hookOrigin(request); err != nil {
		return nil, sessionEventOutput{}, err
	}
	subject, err := canonicalSubject(input.NativeSubject)
	if err != nil || subject != input.NativeSubject {
		return nil, sessionEventOutput{}, errors.New("native_subject must be a canonical Claude session UUID")
	}
	if input.Event == "user_prompt_submit" && input.Prompt == nil {
		return nil, sessionEventOutput{}, errors.New("prompt is required for user_prompt_submit")
	}
	if _, err := claudeEventStatus(input.Event, input.Error); err != nil {
		return nil, sessionEventOutput{}, err
	}
	router.mu.Lock()
	connector := router.active
	current := router.current
	router.mu.Unlock()
	if subject != current || connector == nil || !connector.hasRoom() {
		// Lifecycle hooks never create an attachment, and an event for a
		// conversation the process no longer shows changes nothing.
		return nil, sessionEventOutput{Observed: false, Root: input.AgentID == ""}, nil
	}
	return connector.sessionEvent(ctx, request, input)
}

// Close retires the current attachment, cancels in-flight joins, and waits,
// within ctx, for every retirement and join. A Close that times out leaves the
// retirements in place, so a repeated or concurrent Close waits for the same
// completion and reports the same cleanup outcome.
func (router *Router) Close(ctx context.Context) error {
	router.mu.Lock()
	router.closed = true
	if router.active != nil {
		router.retireLocked(router.active)
		router.active = nil
	}
	records := append([]*retirement(nil), router.retirements...)
	router.mu.Unlock()
	router.cancel()
	var errs []error
	for _, record := range records {
		errs = append(errs, record.wait(ctx))
	}
	router.reattachOnce.Do(func() {
		router.reattachesEnd = make(chan struct{})
		go func() { router.reattaches.Wait(); close(router.reattachesEnd) }()
	})
	select {
	case <-router.reattachesEnd:
	default:
		select {
		case <-router.reattachesEnd:
		case <-ctx.Done():
			errs = append(errs, fmt.Errorf("Teamup reattach did not stop: %w", ctx.Err()))
		}
	}
	router.joinsOnce.Do(func() {
		router.joinsDone = make(chan struct{})
		go func() { router.joins.Wait(); close(router.joinsDone) }()
	})
	select {
	case <-router.joinsDone:
	default:
		select {
		case <-router.joinsDone:
		case <-ctx.Done():
			errs = append(errs, fmt.Errorf("Teamup join did not finish: %w", ctx.Err()))
		}
	}
	return errors.Join(errs...)
}

func (router *Router) Run(ctx context.Context, input io.Reader, output io.Writer) error {
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), closeTimeout)
		defer cancel()
		_ = router.Close(closeCtx)
	}()
	transport := &mcp.IOTransport{Reader: io.NopCloser(input), Writer: nopWriteCloser{output}, MaxLineLength: -1}
	// The startup conversation is known from Claude's environment, so its
	// joined member comes back when this process starts. Not on MCP
	// initialization: the modern protocol has no initialized notification.
	router.reattach(router.currentSubject())
	return router.NewServer().Run(ctx, transport)
}
