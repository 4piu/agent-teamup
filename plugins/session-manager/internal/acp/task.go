package acp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// PromptTask retains one native turn after individual callers stop waiting.
// All mutable fields are protected by its controller's mutex.
type PromptTask struct {
	captureReply       bool
	reply              string
	replyTruncated     bool
	finishedAt         time.Time
	controller         *Controller
	sessionID          string
	id                 int64
	responses          chan response
	done               chan struct{}
	retired            chan struct{}
	started            chan struct{}
	startedClosed      bool
	result             PromptResult
	err                error
	finished           bool
	settled            bool
	submitted          bool
	cancellationReason string
	cancelPending      bool
	deadline           *time.Timer
}

func (controller *Controller) StartPrompt(ctx context.Context, sessionID, text string, options PromptOptions) (*PromptTask, error) {
	if !canonicalSessionID.MatchString(sessionID) || text == "" || strings.IndexByte(text, 0) >= 0 || options.Timeout < 0 {
		return nil, &ControllerError{Kind: ErrorProtocol, Operation: "session/prompt", Message: "invalid prompt session, text or timeout", DefiniteNoEffect: true}
	}
	controller.mu.Lock()
	defer controller.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, &ControllerError{Kind: ErrorTimeout, Operation: "session/prompt", Message: err.Error(), DefiniteNoEffect: true, Cause: err}
	}
	if controller.terminal != nil || controller.closing {
		return nil, &ControllerError{Kind: ErrorTransport, Operation: "session/prompt", Message: "controller communication failed", DefiniteNoEffect: true, Cause: controller.terminal}
	}
	if controller.tasks[sessionID] != nil {
		return nil, &ControllerError{Kind: ErrorProtocol, Operation: "session/prompt", Message: "session already has an unresolved prompt task", DefiniteNoEffect: true}
	}
	encoded, err := json.Marshal(envelope{JSONRPC: "2.0", ID: mustJSON(controller.nextID), Method: "session/prompt", Params: mustJSON(map[string]any{
		"sessionId": sessionID, "prompt": []map[string]string{{"type": "text", "text": text}},
	})})
	if err != nil || len(encoded)+1 > maximumLine {
		return nil, &ControllerError{Kind: ErrorProtocol, Operation: "session/prompt", Message: "prompt exceeds ACP frame size limit", DefiniteNoEffect: true, Cause: err}
	}
	task := &PromptTask{captureReply: options.CaptureReply, controller: controller, sessionID: sessionID, id: controller.nextID, responses: make(chan response, 1), done: make(chan struct{}), retired: make(chan struct{}), started: make(chan struct{})}
	controller.nextID++
	controller.pending[task.id] = task.responses
	controller.tasks[sessionID] = task
	if controller.active == 0 {
		controller.idle = make(chan struct{})
	}
	controller.active++
	if options.Timeout > 0 {
		task.deadline = time.AfterFunc(options.Timeout, func() { task.requestCancel("deadline") })
	}
	go task.follow()
	go task.submit(text)
	return task, nil
}

// Started closes at the first session/update the agent sends after this
// prompt was submitted: the earliest native sign that the turn began.
func (task *PromptTask) Started() <-chan struct{} { return task.started }

// Retired closes when the session admits its next prompt.
func (task *PromptTask) Retired() <-chan struct{} { return task.retired }

// Wait limits only this caller's wait; the task and response listener survive.
func (task *PromptTask) Wait(ctx context.Context) (PromptResult, error) {
	select {
	case <-task.done:
		return task.outcome()
	default:
	}
	select {
	case <-task.done:
		return task.outcome()
	case <-ctx.Done():
		controller := task.controller
		controller.mu.Lock()
		finished := task.finished
		controller.mu.Unlock()
		if finished {
			return task.outcome()
		}
		return PromptResult{}, &ControllerError{Kind: ErrorTimeout, Operation: "session/prompt", Message: ctx.Err().Error(), OutcomeUnknown: true, Cause: ctx.Err()}
	}
}

// Cancel joins one cancellation request. Its context does not stop cleanup.
func (task *PromptTask) Cancel(ctx context.Context) (PromptResult, error) {
	task.requestCancel("explicit")
	return task.Wait(ctx)
}

func (task *PromptTask) outcome() (PromptResult, error) {
	task.controller.mu.Lock()
	defer task.controller.mu.Unlock()
	return task.result, task.err
}

func (task *PromptTask) submit(text string) {
	controller := task.controller
	controller.writeMu.Lock()
	controller.mu.Lock()
	if task.finished || task.cancellationReason != "" || controller.terminal != nil || controller.closing {
		if !task.finished {
			task.finishLocked(PromptResult{}, &ControllerError{Kind: ErrorTransport, Operation: "session/prompt", Message: "controller failed before submission", DefiniteNoEffect: true, Cause: controller.terminal}, true)
		}
		controller.mu.Unlock()
		controller.writeMu.Unlock()
		return
	}
	task.submitted = true
	controller.mu.Unlock()
	err := controller.writeLocked(envelope{JSONRPC: "2.0", ID: mustJSON(task.id), Method: "session/prompt", Params: mustJSON(map[string]any{
		"sessionId": task.sessionID, "prompt": []map[string]string{{"type": "text", "text": text}},
	})})
	controller.writeMu.Unlock()
	if err != nil {
		controller.fail(err)
	}
}

func (task *PromptTask) follow() {
	controller := task.controller
	select {
	case outcome := <-task.responses:
		task.complete(outcome)
		return
	case <-task.done:
		return
	case <-controller.cleanupDone:
		// Cleanup can fail without faulting the stream or observing exit.
		// Its failure is itself a result for callers, not proof of liveness.
		select {
		case outcome := <-task.responses:
			task.complete(outcome)
			return
		default:
		}
	case <-controller.faulted:
		// Prefer terminal RPC evidence already delivered before the fault.
		select {
		case outcome := <-task.responses:
			task.complete(outcome)
			return
		default:
		}
		controller.requestCleanup()
	case <-controller.done:
		select {
		case outcome := <-task.responses:
			task.complete(outcome)
			return
		default:
		}
	}
	select {
	case outcome := <-task.responses:
		task.complete(outcome)
		return
	case <-controller.done:
		select {
		case outcome := <-task.responses:
			task.complete(outcome)
			return
		default:
		}
		controller.mu.Lock()
		task.finishLocked(PromptResult{}, &ControllerError{Kind: ErrorTransport, Operation: "session/prompt", Message: "owned controller stopped without a terminal prompt response", OutcomeUnknown: task.submitted, DefiniteNoEffect: !task.submitted, Cause: controller.terminal}, true)
		controller.mu.Unlock()
	case <-controller.cleanupDone:
		select {
		case outcome := <-task.responses:
			task.complete(outcome)
			return
		default:
		}
		controller.mu.Lock()
		if controller.cleanupErr != nil {
			controller.closing = true
			task.finishLocked(PromptResult{}, &ControllerError{Kind: ErrorTransport, Operation: "session/prompt", Message: "owned controller cleanup failed; prompt liveness remains unresolved", OutcomeUnknown: task.submitted, Cause: controller.cleanupErr}, false)
			controller.mu.Unlock()
			// Preserve the returned failure while continuing to consume evidence.
			select {
			case outcome := <-task.responses:
				task.complete(outcome)
			case <-controller.done:
				controller.mu.Lock()
				task.finishLocked(PromptResult{}, nil, true)
				controller.mu.Unlock()
			}
			return
		}
		controller.mu.Unlock()
		<-controller.done
		controller.mu.Lock()
		task.finishLocked(PromptResult{}, &ControllerError{Kind: ErrorTransport, Operation: "session/prompt", Message: "owned controller stopped without a terminal prompt response", OutcomeUnknown: task.submitted, DefiniteNoEffect: !task.submitted, Cause: controller.terminal}, true)
		controller.mu.Unlock()
	}
}

func (task *PromptTask) complete(outcome response) {
	controller := task.controller
	controller.mu.Lock()
	defer controller.mu.Unlock()
	if outcome.fault != nil {
		message := strings.TrimSpace(outcome.fault.Message)
		if message == "" || len(message) > 512 {
			message = "ACP prompt was rejected"
		}
		task.finishLocked(PromptResult{}, &ControllerError{Kind: ErrorRemote, Operation: "session/prompt", Message: message, Code: outcome.fault.Code, OutcomeUnknown: true}, true)
		return
	}
	var result struct {
		StopReason string `json:"stopReason"`
	}
	err := json.Unmarshal(outcome.result, &result)
	switch result.StopReason {
	case "end_turn", "max_tokens", "max_turn_requests", "refusal", "cancelled":
	default:
		err = errors.Join(err, errors.New("invalid or omitted stopReason"))
	}
	if err != nil {
		task.finishLocked(PromptResult{}, &ControllerError{Kind: ErrorProtocol, Operation: "session/prompt", Message: "invalid terminal prompt response", OutcomeUnknown: true, Cause: err}, true)
		return
	}
	resultValue := PromptResult{SessionID: task.sessionID, StopReason: result.StopReason, CancelRequested: task.cancellationReason}
	if result.StopReason == "cancelled" {
		resultValue.CancellationReason = task.cancellationReason
	}
	task.finishLocked(resultValue, nil, true)
}

func (task *PromptTask) finishLocked(result PromptResult, err error, settled bool) {
	if task.finished {
		if settled && !task.settled {
			task.settled = true
			delete(task.controller.pending, task.id)
			task.retireLocked()
		}
		return
	}
	task.result, task.err, task.finished, task.settled = result, err, true, settled
	task.finishedAt = time.Now()
	if task.deadline != nil {
		task.deadline.Stop()
	}
	if settled {
		delete(task.controller.pending, task.id)
	}
	close(task.done)
	task.retireLocked()
}

func (task *PromptTask) retireLocked() {
	controller := task.controller
	if task.settled && !task.cancelPending && controller.tasks[task.sessionID] == task {
		delete(controller.tasks, task.sessionID)
		close(task.retired)
		controller.active--
		if controller.active == 0 {
			close(controller.idle)
		}
	}
}

func (task *PromptTask) requestCancel(reason string) {
	controller := task.controller
	controller.mu.Lock()
	if task.finished || task.cancellationReason != "" {
		controller.mu.Unlock()
		return
	}
	task.cancellationReason = reason
	if !task.submitted {
		cause := context.Canceled
		if reason == "deadline" {
			cause = context.DeadlineExceeded
		}
		task.finishLocked(PromptResult{}, &ControllerError{Kind: ErrorTimeout, Operation: "session/prompt", Message: "prompt cancelled before submission", DefiniteNoEffect: true, Cause: cause}, true)
		controller.mu.Unlock()
		return
	}
	task.cancelPending = true
	controller.mu.Unlock()
	// The grace includes a blocked write and is independent of caller contexts.
	go func() {
		timer := time.NewTimer(controller.cancellationGrace)
		defer timer.Stop()
		select {
		case <-timer.C:
			task.escalateCancellation()
		case <-controller.done:
		case <-task.retired:
		}
	}()
	go func() {
		controller.writeMu.Lock()
		controller.mu.Lock()
		send := !task.finished && controller.terminal == nil && !controller.closing
		controller.mu.Unlock()
		var err error
		if send {
			err = controller.writeLocked(envelope{JSONRPC: "2.0", Method: "session/cancel", Params: mustJSON(map[string]string{"sessionId": task.sessionID})})
		}
		controller.writeMu.Unlock()
		controller.mu.Lock()
		task.cancelPending = false
		task.retireLocked()
		controller.mu.Unlock()
		if err != nil {
			controller.fail(err)
		}
	}()
}

func (controller *Controller) requestCleanup() {
	controller.mu.Lock()
	defer controller.mu.Unlock()
	controller.requestCleanupLocked()
}

func (task *PromptTask) escalateCancellation() {
	controller := task.controller
	controller.mu.Lock()
	defer controller.mu.Unlock()
	if controller.tasks[task.sessionID] == task && (!task.settled || task.cancelPending) {
		// Fence admission in the same critical section as the retained-task
		// decision; an old grace timer must never stop a successor task.
		controller.requestCleanupLocked()
	}
}

func (controller *Controller) requestCleanupLocked() {
	controller.closing = true
	controller.cleanupOnce.Do(func() {
		go func() {
			err := controller.Close(context.Background())
			controller.mu.Lock()
			controller.cleanupErr = err
			controller.mu.Unlock()
			close(controller.cleanupDone)
		}()
	})
}
