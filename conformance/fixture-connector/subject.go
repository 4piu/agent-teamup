package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

var validGates = map[string]bool{
	"before_start": true, "after_start_commit": true, "before_native_effect": true,
	"after_native_effect": true, "before_finish": true,
	"after_page": true, "after_all_pages": true, "after_finish_commit": true,
}

type pausedGate struct {
	requestID string
	release   chan struct{}
	reached   bool
}

type fixtureSubject struct {
	name, displayName, handle, memberID string
	memberEpoch                         int64
	client                              *publicClient
	ledger                              *effectLedger
	output                              *controlWriter
	ctx                                 context.Context
	cancel                              context.CancelFunc
	wake                                chan struct{}
	done                                chan struct{}
	mu                                  sync.Mutex
	cursor                              int64
	gates                               map[string]*pausedGate
	support                             nativeSupport
	status                              string
	execMu                              sync.Mutex
	owners                              map[string]*inputOwner
	startSequence                       int64
	startMode, nativeOutcome            string
	retryDeferred                       bool
	observedPaused                      bool
	observedStatus                      string
	available, activeTurn               bool
	finishMode                          string
	channelIDs                          []string
	instructions                        []instructionDocument
}

type instructionDocument struct {
	ChannelID string `json:"channel_id"`
	Text      string `json:"text"`
	Revision  int64  `json:"revision"`
}

func attachSubject(parent context.Context, client *publicClient, ledger *effectLedger, output *controlWriter, name, displayName, joinKey string) (*fixtureSubject, error) {
	return attachSubjectPinned(parent, client, ledger, output, name, displayName, joinKey, nil, func(membershipPin) {})
}

type membershipPin struct {
	MemberID       string `json:"member_id"`
	AuthorityEpoch int64  `json:"authority_epoch"`
}

func attachSubjectPinned(parent context.Context, client *publicClient, ledger *effectLedger, output *controlWriter, name, displayName, joinKey string, pin *membershipPin, remember func(membershipPin)) (*fixtureSubject, error) {
	// An explicit join (enrollment only), then the reattach-only bootstrap.
	if joinKey != "" {
		joinBody, _ := json.Marshal(map[string]any{"adapter_id": "fixture.local", "adapter_version": "1",
			"subject_namespace": "fixture", "subject_value": name, "display_name": displayName,
			"idempotency_key": joinKey})
		var joined struct {
			Outcome  string `json:"outcome"`
			Replayed bool   `json:"replayed"`
			Member   struct {
				ID             string `json:"id"`
				AuthorityEpoch int64  `json:"authority_epoch"`
			} `json:"member"`
		}
		if err := client.requestHeaders(parent, http.MethodPost, "/v1/sessions/agent:join", joinBody, "", useHeaders(nil), &joined); err != nil {
			return nil, err
		}
		if joined.Outcome != "enrolled" {
			return nil, fmt.Errorf("agent join outcome %q", joined.Outcome)
		}
		selected := membershipPin{MemberID: joined.Member.ID, AuthorityEpoch: joined.Member.AuthorityEpoch}
		if selected.MemberID == "" || selected.AuthorityEpoch < 1 {
			return nil, errors.New("incomplete fixture join identity")
		}
		if joined.Replayed && pin != nil && *pin != selected {
			return nil, errors.New("replayed join cannot replace fixture membership pin")
		}
		if !joined.Replayed {
			pin = &selected
			remember(selected)
		}
	}
	request := map[string]any{"adapter_id": "fixture.local", "adapter_version": "1", "subject_namespace": "fixture", "subject_value": name, "display_name": displayName}
	if pin != nil {
		request["pinned_member"] = *pin
	}
	body, _ := json.Marshal(request)
	var response struct {
		SessionHandle string `json:"session_handle"`
		Member        struct {
			ID             string `json:"id"`
			AuthorityEpoch int64  `json:"authority_epoch"`
		} `json:"member"`
		ChannelIDs   []string              `json:"channel_ids"`
		Instructions []instructionDocument `json:"instructions"`
	}
	if err := client.requestHeaders(parent, http.MethodPost, "/v1/sessions/agent", body, "", useHeaders(nil), &response); err != nil {
		return nil, err
	}
	if response.SessionHandle == "" || response.Member.ID == "" || response.Member.AuthorityEpoch < 1 {
		return nil, errors.New("incomplete agent bootstrap response")
	}
	selected := membershipPin{MemberID: response.Member.ID, AuthorityEpoch: response.Member.AuthorityEpoch}
	if pin != nil && *pin != selected {
		_ = client.request(parent, http.MethodDelete, "/v1/session", nil, response.SessionHandle, nil)
		return nil, errors.New("fixture bootstrap returned a different membership incarnation")
	}
	remember(selected)
	ctx, cancel := context.WithCancel(parent)
	subject := &fixtureSubject{name: name, displayName: displayName, handle: response.SessionHandle,
		memberID: response.Member.ID, memberEpoch: response.Member.AuthorityEpoch, client: client, ledger: ledger, output: output, ctx: ctx, cancel: cancel,
		wake: make(chan struct{}, 1), done: make(chan struct{}), gates: make(map[string]*pausedGate),
		available: true, activeTurn: true, owners: make(map[string]*inputOwner), finishMode: "normal", startMode: "normal", nativeOutcome: "succeeded", retryDeferred: true,
		channelIDs: append([]string(nil), response.ChannelIDs...), instructions: append([]instructionDocument(nil), response.Instructions...)}
	go subject.run()
	go subject.heartbeat()
	go subject.events()
	return subject, nil
}

type nativeSupport struct {
	Start     bool `json:"start"`
	Queue     bool `json:"queue"`
	Steer     bool `json:"steer"`
	Interrupt bool `json:"interrupt"`
}

type fixtureReason struct {
	Code    string     `json:"code"`
	Summary string     `json:"summary"`
	RetryAt *time.Time `json:"retry_at"`
}

func (subject *fixtureSubject) publish(status string, support nativeSupport, reason *fixtureReason) (any, error) {
	body, _ := json.Marshal(map[string]any{"status": status, "native_support": support, "reason": reason,
		"observed_at": time.Now().UTC().Format(time.RFC3339Nano)})
	var response map[string]any
	if err := subject.client.request(subject.ctx, http.MethodPut, "/v1/session/agent-status", body, subject.handle, &response); err != nil {
		return nil, err
	}
	subject.mu.Lock()
	subject.support, subject.status, subject.retryDeferred = support, status, true
	subject.mu.Unlock()
	subject.signal()
	return map[string]any{"member_id": subject.memberID, "status": status, "native_support": support}, nil
}

func (subject *fixtureSubject) pause(requestID, gate, deliveryID string) error {
	if !validGates[gate] {
		return errors.New("invalid fixture gate")
	}
	key := gateKey(gate, deliveryID)
	subject.mu.Lock()
	defer subject.mu.Unlock()
	if _, exists := subject.gates[key]; exists {
		return errors.New("fixture gate is already paused")
	}
	subject.gates[key] = &pausedGate{requestID: requestID, release: make(chan struct{})}
	return nil
}

func (subject *fixtureSubject) release(gate, deliveryID string) error {
	if !validGates[gate] {
		return errors.New("invalid fixture gate")
	}
	key := gateKey(gate, deliveryID)
	subject.mu.Lock()
	paused := subject.gates[key]
	if paused != nil {
		delete(subject.gates, key)
		close(paused.release)
	}
	subject.mu.Unlock()
	if paused == nil {
		return errors.New("fixture gate is not paused")
	}
	return nil
}

func gateKey(gate, delivery string) string { return gate + "\x00" + delivery }

func (subject *fixtureSubject) waitGate(gate, deliveryID string) error {
	subject.mu.Lock()
	key := gateKey(gate, deliveryID)
	paused := subject.gates[key]
	if paused == nil {
		key = gateKey(gate, "")
		paused = subject.gates[key]
	}
	if paused == nil {
		subject.mu.Unlock()
		return nil
	}
	if !paused.reached {
		paused.reached = true
		_ = subject.output.write(controlEnvelope{Type: "event", RequestID: paused.requestID,
			Subject: subject.name, Event: "gate_reached", Gate: gate, Delivery: deliveryID})
	}
	release := paused.release
	subject.mu.Unlock()
	select {
	case <-subject.ctx.Done():
		return subject.ctx.Err()
	case <-release:
		return nil
	}
}

func (subject *fixtureSubject) setNative(available, activeTurn *bool, finishMode string) (any, error) {
	if finishMode != "" && finishMode != "normal" && finishMode != "drop_response_exit" && finishMode != "drop_response_retry" {
		return nil, errors.New("invalid finish mode")
	}
	subject.mu.Lock()
	defer subject.mu.Unlock()
	if available != nil {
		subject.available = *available
	}
	if activeTurn != nil {
		subject.activeTurn = *activeTurn
	}
	if finishMode != "" {
		subject.finishMode = finishMode
	}
	return map[string]any{"available": subject.available, "active_turn": subject.activeTurn,
		"finish_mode": subject.finishMode}, nil
}

func (subject *fixtureSubject) setModes(startMode, outcome string) error {
	if startMode != "" && startMode != "normal" && startMode != "drop_response_retry" {
		return errors.New("invalid start mode")
	}
	if outcome != "" && outcome != "succeeded" && outcome != "failed" && outcome != "deferred" && outcome != "outcome_unknown" {
		return errors.New("invalid native outcome")
	}
	subject.mu.Lock()
	defer subject.mu.Unlock()
	if startMode != "" {
		subject.startMode = startMode
	}
	if outcome != "" {
		subject.nativeOutcome = outcome
	}
	return nil
}

func (subject *fixtureSubject) stop(clean bool) error {
	if clean && subject.handle != "" {
		if err := subject.client.request(context.Background(), http.MethodDelete, "/v1/session", nil, subject.handle, nil); err != nil {
			return err
		}
	}
	subject.cancel()
	select {
	case <-subject.done:
	case <-time.After(time.Second):
	}
	return nil
}

func (subject *fixtureSubject) run() {
	defer close(subject.done)
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-subject.ctx.Done():
			return
		case <-subject.wake:
		case <-ticker.C:
		}
		_ = subject.executePending()
	}
}

func (subject *fixtureSubject) signal() {
	select {
	case subject.wake <- struct{}{}:
	default:
	}
}

func (subject *fixtureSubject) heartbeat() {
	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-subject.ctx.Done():
			return
		case <-ticker.C:
			if err := subject.client.request(subject.ctx, http.MethodPost, "/v1/session:heartbeat", nil, subject.handle, nil); err != nil {
				return
			}
		}
	}
}

func (subject *fixtureSubject) events() {
	for subject.ctx.Err() == nil {
		if err := subject.readEvents(); err != nil {
			select {
			case <-subject.ctx.Done():
				return
			case <-time.After(25 * time.Millisecond):
			}
		}
	}
}

func (subject *fixtureSubject) readEvents() error {
	subject.mu.Lock()
	cursor := subject.cursor
	subject.mu.Unlock()
	request, err := http.NewRequestWithContext(subject.ctx, http.MethodGet,
		"http://teamup.local/v1/events?after_sequence="+strconv.FormatInt(cursor, 10), nil)
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "TeamupSession "+subject.handle)
	request.Header.Set("Accept", "text/event-stream")
	response, err := subject.client.http.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("event stream status %d", response.StatusCode)
	}
	scanner := bufio.NewScanner(response.Body)
	var eventID, eventName, eventData string
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case strings.HasPrefix(line, "id: "):
			eventID = strings.TrimPrefix(line, "id: ")
		case strings.HasPrefix(line, "event: "):
			eventName = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			eventData = strings.TrimPrefix(line, "data: ")
		case line == "":
			if eventName == "live.member" {
				var member struct {
					ID     string `json:"id"`
					Status string `json:"status"`
					Paused bool   `json:"delivery_paused"`
				}
				if err := json.Unmarshal([]byte(eventData), &member); err != nil {
					return err
				}
				if member.ID == subject.memberID {
					subject.mu.Lock()
					if subject.observedPaused && !member.Paused || member.Status == "idle" && subject.observedStatus != "idle" {
						subject.retryDeferred = true
					}
					subject.observedPaused, subject.observedStatus = member.Paused, member.Status
					subject.mu.Unlock()
				}
			}
			if eventID != "" {
				value, parseErr := strconv.ParseInt(eventID, 10, 64)
				if parseErr != nil || value < cursor {
					return errors.New("invalid durable event cursor")
				}
				cursor = value
				subject.mu.Lock()
				subject.cursor = value
				subject.mu.Unlock()
			}
			eventID, eventName, eventData = "", "", ""
			subject.signal()
		}
	}
	return scanner.Err()
}

type deliveryDocument struct {
	ID       string `json:"id"`
	State    string `json:"state"`
	Revision int64  `json:"revision"`
}
type inputDocument struct {
	ID            string `json:"id"`
	Kind          string `json:"kind"`
	Priority      string `json:"priority"`
	State         string `json:"state"`
	Revision      int64  `json:"revision"`
	DeliveryCount int    `json:"delivery_count"`
}
type startResponse struct {
	Input    *inputDocument `json:"input"`
	Replayed bool           `json:"idempotency_replayed"`
}
type inputMessage struct {
	Index      int64           `json:"index"`
	DeliveryID string          `json:"delivery_id"`
	Message    json.RawMessage `json:"message"`
}
type inputOwner struct {
	input    inputDocument
	invoked  bool
	messages []inputMessage
	finish   []byte
}

func (subject *fixtureSubject) executePending() error {
	subject.execMu.Lock()
	defer subject.execMu.Unlock()
	subject.mu.Lock()
	retry := subject.retryDeferred
	subject.mu.Unlock()
	if !retry {
		return nil
	}
	path := "/v1/deliveries?recipient_member_id=" + url.QueryEscape(subject.memberID) + "&state=pending&limit=100"
	var page struct {
		Deliveries []deliveryDocument `json:"deliveries"`
	}
	if err := subject.client.request(subject.ctx, http.MethodGet, path, nil, subject.handle, &page); err != nil {
		return err
	}
	if len(page.Deliveries) == 0 {
		return nil
	}
	delivery := page.Deliveries[0]
	if err := subject.waitGate("before_start", delivery.ID); err != nil {
		return err
	}
	key := subject.newStartKey()
	started, err := subject.start(delivery, "live", key)
	if err != nil {
		var failure *apiFailure
		if !errors.As(err, &failure) || failure.Status != http.StatusConflict {
			return err
		}
		started, err = subject.start(delivery, "backlog", subject.newStartKey())
	}
	if err != nil {
		return err
	}
	if started == nil || started.Input == nil {
		return nil
	}
	return subject.completeStarted(delivery.ID, *started)
}
func (subject *fixtureSubject) newStartKey() string {
	subject.mu.Lock()
	defer subject.mu.Unlock()
	subject.startSequence++
	return fmt.Sprintf("fixture-%s-%d-%d", subject.name, time.Now().UnixNano(), subject.startSequence)
}
func (subject *fixtureSubject) start(delivery deliveryDocument, kind, key string) (*startResponse, error) {
	request := map[string]any{"kind": kind}
	if kind == "live" {
		request["delivery_id"], request["expected_revision"] = delivery.ID, delivery.Revision
	}
	body, _ := json.Marshal(request)
	subject.mu.Lock()
	mode := subject.startMode
	subject.startMode = "normal"
	subject.mu.Unlock()
	if mode == "drop_response_retry" {
		if err := subject.client.writeRequestWithoutResponse(subject.ctx, http.MethodPost, "/v1/session/delivery-inputs:start", body, subject.handle, map[string]string{"Idempotency-Key": key}); err != nil {
			return nil, err
		}
	}
	var result startResponse
	err := subject.client.requestHeaders(subject.ctx, http.MethodPost, "/v1/session/delivery-inputs:start", body, subject.handle, map[string]string{"Idempotency-Key": key}, &result)
	if err != nil {
		return nil, err
	}
	if result.Input == nil {
		return nil, nil
	}
	return &result, nil
}

// Called only under execMu. Recovering a start response never grants a second
// invocation: every input converges on its existing local owner.
func (subject *fixtureSubject) completeStarted(deliveryID string, started startResponse) error {
	input := *started.Input
	if input.State != "executing" {
		return nil
	}
	subject.mu.Lock()
	owner := subject.owners[input.ID]
	if owner == nil {
		if len(subject.owners) >= 4096 {
			subject.mu.Unlock()
			return errors.New("fixture ownership record limit reached")
		}
		owner = &inputOwner{input: input}
		subject.owners[input.ID] = owner
	}
	subject.mu.Unlock()
	if owner.finish != nil {
		_, err := subject.finish(owner)
		return err
	}
	if owner.invoked {
		return errors.New("input invocation is unresolved; refusing a second native effect")
	}
	if err := subject.waitGate("after_start_commit", deliveryID); err != nil {
		return err
	}
	owner.messages = nil
	var after int64
	for {
		var page struct {
			InputID        string         `json:"input_id"`
			Messages       []inputMessage `json:"messages"`
			NextAfterIndex *int64         `json:"next_after_index"`
		}
		path := fmt.Sprintf("/v1/delivery-inputs/%s/messages?after_index=%d&limit=2", url.PathEscape(input.ID), after)
		if err := subject.client.request(subject.ctx, http.MethodGet, path, nil, subject.handle, &page); err != nil {
			return err
		}
		if page.InputID != input.ID {
			return errors.New("input page ownership mismatch")
		}
		for _, message := range page.Messages {
			if message.Index != int64(len(owner.messages)+1) || !json.Valid(message.Message) {
				return errors.New("invalid input page order or original envelope")
			}
			owner.messages = append(owner.messages, message)
		}
		if err := subject.waitGate("after_page", deliveryID); err != nil {
			return err
		}
		if page.NextAfterIndex == nil {
			break
		}
		if *page.NextAfterIndex <= after {
			return errors.New("non-progressing input page")
		}
		after = *page.NextAfterIndex
	}
	if len(owner.messages) != input.DeliveryCount {
		return errors.New("incomplete input snapshot; refusing native submission")
	}
	if err := subject.waitGate("after_all_pages", deliveryID); err != nil {
		return err
	}
	if err := subject.waitGate("before_native_effect", deliveryID); err != nil {
		return err
	}
	subject.mu.Lock()
	available, active := subject.available, subject.activeTurn
	support, status, outcome := subject.support, subject.status, subject.nativeOutcome
	subject.mu.Unlock()
	boundary := "accepted"
	var reason *fixtureReason
	var priorityResult any
	var correlation any
	if !available {
		outcome = "failed"
	}
	if outcome == "succeeded" {
		if input.Kind == "live" && input.Priority == "priority" && status == "busy" {
			if support.Steer && active {
				boundary, priorityResult = "steered", map[string]any{"action": "steer", "outcome": "applied", "reason": nil}
			} else if support.Interrupt {
				boundary, priorityResult = "interrupted_and_accepted", map[string]any{"action": "interrupt", "outcome": "applied", "reason": nil}
			} else if support.Queue {
				boundary = "native_queue"
			} else {
				outcome = "deferred"
			}
		} else if status == "busy" && support.Queue {
			boundary = "native_queue"
		} else if !support.Start {
			if support.Queue {
				boundary = "native_queue"
			} else {
				outcome = "deferred"
			}
		}
	}
	switch outcome {
	case "succeeded", "outcome_unknown":
		// Persisting the observation is the model-free native acceptance seam.
		// Set begun first so a local write error cannot authorize a second effect.
		owner.invoked = true
		record, err := subject.ledger.append(subject.name, input.ID, boundary, owner.messages)
		if err != nil {
			return err
		}
		correlation = fmt.Sprintf("fixture-input-%d", record.Sequence)
		if outcome == "outcome_unknown" {
			boundary, priorityResult = "unknown", nil
			reason = &fixtureReason{Code: "native_outcome_unknown", Summary: "The fixture lost proof after native submission."}
		}
	case "failed", "deferred":
		boundary = "no_input_effect"
		reason = &fixtureReason{Code: "native_unavailable", Summary: "The fixture proved no native input effect."}
	default:
		return errors.New("unexpected fixture outcome")
	}
	if err := subject.waitGate("after_native_effect", deliveryID); err != nil {
		return err
	}
	if err := subject.waitGate("before_finish", deliveryID); err != nil {
		return err
	}
	proof, _ := json.Marshal(map[string]any{"expected_revision": input.Revision, "outcome": outcome, "boundary": boundary,
		"reason": reason, "priority_result": priorityResult, "native_correlation": correlation})
	subject.mu.Lock()
	owner.finish = proof
	mode := subject.finishMode
	subject.finishMode = "normal"
	if outcome == "deferred" {
		subject.retryDeferred = false
	}
	subject.mu.Unlock()
	path := "/v1/delivery-inputs/" + input.ID + ":finish"
	if mode == "drop_response_exit" || mode == "drop_response_retry" {
		if err := subject.client.writeRequestWithoutResponse(subject.ctx, http.MethodPost, path, owner.finish, subject.handle, nil); err != nil {
			return err
		}
		if mode == "drop_response_exit" {
			exitProcess(0)
			return nil
		}
	}
	response, err := subject.finish(owner)
	if err != nil {
		return err
	}
	if mode == "drop_response_retry" {
		// The discarded request and its retry may be processed in either order.
		// An additional equivalent readback orders the replay observation.
		response, err = subject.finish(owner)
		if err != nil {
			return err
		}
	}
	if outcome == "deferred" {
		// A fence may turn the original no-input handback into failure. Its
		// resolved receipt then retains no backlog that needs suppression.
		if input, ok := response["input"].(map[string]any); ok {
			if receipt, ok := input["receipt"].(map[string]any); ok && receipt["outcome"] == "failed" {
				subject.mu.Lock()
				subject.retryDeferred = true
				subject.mu.Unlock()
			}
		}
	}
	encoded, _ := json.Marshal(response)
	_ = subject.output.write(controlEnvelope{Type: "event", Subject: subject.name, Event: "input_finished", Delivery: deliveryID, InputID: input.ID, Result: encoded})
	return subject.waitGate("after_finish_commit", deliveryID)
}
func (subject *fixtureSubject) finish(owner *inputOwner) (map[string]any, error) {
	var response map[string]any
	err := subject.client.request(subject.ctx, http.MethodPost, "/v1/delivery-inputs/"+owner.input.ID+":finish", owner.finish, subject.handle, &response)
	return response, err
}
func (subject *fixtureSubject) replayFinish(inputID string) (any, error) {
	// Equivalent reporting is safe while a newer input owns native execution.
	subject.mu.Lock()
	owner := subject.owners[inputID]
	if owner == nil || owner.finish == nil {
		subject.mu.Unlock()
		return nil, errors.New("no original finish assertion for this input")
	}
	copy := *owner
	subject.mu.Unlock()
	return subject.finish(&copy)
}
func (subject *fixtureSubject) raceStart(deliveryID string) (any, error) {
	// Run start requests concurrently, then converge native submission under
	// the same owner used by the automatic loop.
	var delivery deliveryDocument
	if err := subject.client.request(subject.ctx, http.MethodGet, "/v1/deliveries/"+url.PathEscape(deliveryID), nil, subject.handle, &delivery); err != nil {
		return nil, err
	}
	type result struct {
		response *startResponse
		err      error
	}
	results := make(chan result, 2)
	for range 2 {
		go func() {
			response, err := subject.start(delivery, "live", subject.newStartKey())
			results <- result{response, err}
		}()
	}
	count, conflicts := 0, 0
	var winner *startResponse
	for range 2 {
		result := <-results
		if result.err != nil {
			var failure *apiFailure
			if errors.As(result.err, &failure) && failure.Status == http.StatusConflict {
				conflicts++
				continue
			}
			return nil, result.err
		}
		if result.response != nil && result.response.Input != nil {
			count++
			winner = result.response
		}
	}
	if count != 1 || winner == nil {
		return nil, fmt.Errorf("race produced %d input responses and %d conflicts", count, conflicts)
	}
	go func() {
		subject.execMu.Lock()
		defer subject.execMu.Unlock()
		_ = subject.completeStarted(deliveryID, *winner)
	}()
	return map[string]any{"execute_responses": count, "conflicts": conflicts}, nil
}
func (subject *fixtureSubject) sendMessage(idempotencyKey, channelID, recipientID, text string) (any, error) {
	var snapshot struct {
		SendWaitTimeoutMS int64 `json:"send_wait_timeout_ms"`
	}
	if err := subject.client.requestHeaders(subject.ctx, http.MethodGet, "/v1/snapshot", nil, subject.handle, useHeaders(nil), &snapshot); err != nil {
		return nil, err
	}
	if snapshot.SendWaitTimeoutMS <= 0 || snapshot.SendWaitTimeoutMS > int64((time.Duration(1<<63-1)-5*time.Second)/time.Millisecond) {
		return nil, errors.New("invalid public send wait budget")
	}
	clientCopy, httpCopy := *subject.client, *subject.client.http
	httpCopy.Timeout = time.Duration(snapshot.SendWaitTimeoutMS)*time.Millisecond + 5*time.Second
	clientCopy.http = &httpCopy
	body, _ := json.Marshal(map[string]any{"channel_id": channelID, "recipient_member_ids": []string{recipientID},
		"priority": "normal", "content": map[string]any{"format": "text/plain", "text": text}})
	var response map[string]any
	if err := clientCopy.requestHeaders(subject.ctx, http.MethodPost, "/v1/messages", body, subject.handle,
		useHeaders(map[string]string{"Idempotency-Key": idempotencyKey}), &response); err != nil {
		return nil, err
	}
	return response, nil
}
func (client *publicClient) writeRequestWithoutResponse(ctx context.Context, method, path string, body []byte, handle string, headers map[string]string) error {
	request, err := http.NewRequestWithContext(ctx, method, "http://teamup.local"+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	request.Host = "teamup.local"
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "TeamupSession "+handle)
	request.Header.Set(intentHeader, intentPassive)
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	connection, err := client.http.Transport.(*http.Transport).DialContext(ctx, "unix", "")
	if err != nil {
		return err
	}
	defer connection.Close()
	return request.Write(connection)
}
