package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Test gates around the one native side effect this fixture has: submitting
// a content-free wake-up to its simulated harness.
var validGates = map[string]bool{"before_wake_effect": true, "after_wake_effect": true}

type pausedGate struct {
	requestID string
	release   chan struct{}
	reached   bool
}

type fixtureSubject struct {
	name, displayName, handle, memberID, sessionID string
	memberEpoch                                    int64
	client                                         *publicClient
	stream                                         *http.Client // event stream: no whole-request timeout
	ledger                                         *effectLedger
	output                                         *controlWriter
	ctx                                            context.Context
	cancel                                         context.CancelFunc
	done                                           chan struct{} // closed when the stream reader and submitter exit
	ready                                          chan struct{} // closed when the event stream is registered
	readyOnce                                      sync.Once
	queued                                         chan struct{}
	mu                                             sync.Mutex
	pending                                        []wakeFrame // received wake-ups awaiting native submission, in order
	published                                      bool        // native submission starts with the first status publish
	cursor                                         int64
	gates                                          map[string]*pausedGate
	support                                        nativeSupport
	status                                         string
	wakeMode                                       string // empty: derived from support
	available, activeTurn                          bool
	channelIDs                                     []string
	instructions                                   []instructionDocument
}

type instructionDocument struct {
	ChannelID string `json:"channel_id"`
	Text      string `json:"text"`
	Revision  int64  `json:"revision"`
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
		Session       struct {
			ID string `json:"id"`
		} `json:"session"`
		Member struct {
			ID             string `json:"id"`
			AuthorityEpoch int64  `json:"authority_epoch"`
		} `json:"member"`
		ChannelIDs   []string              `json:"channel_ids"`
		Instructions []instructionDocument `json:"instructions"`
	}
	if err := client.requestHeaders(parent, http.MethodPost, "/v1/sessions/agent", body, "", useHeaders(nil), &response); err != nil {
		return nil, err
	}
	if response.SessionHandle == "" || response.Session.ID == "" || response.Member.ID == "" || response.Member.AuthorityEpoch < 1 {
		return nil, errors.New("incomplete agent bootstrap response")
	}
	selected := membershipPin{MemberID: response.Member.ID, AuthorityEpoch: response.Member.AuthorityEpoch}
	if pin != nil && *pin != selected {
		_ = client.request(parent, http.MethodDelete, "/v1/session", nil, response.SessionHandle, nil)
		return nil, errors.New("fixture bootstrap returned a different membership incarnation")
	}
	remember(selected)
	ctx, cancel := context.WithCancel(parent)
	subject := &fixtureSubject{name: name, displayName: displayName, handle: response.SessionHandle, sessionID: response.Session.ID,
		memberID: response.Member.ID, memberEpoch: response.Member.AuthorityEpoch, client: client,
		stream: &http.Client{Transport: client.http.Transport}, ledger: ledger, output: output, ctx: ctx, cancel: cancel,
		gates: make(map[string]*pausedGate), available: true, activeTurn: true,
		channelIDs: append([]string(nil), response.ChannelIDs...), instructions: append([]instructionDocument(nil), response.Instructions...)}
	subject.start()
	// A wake-up goes only to a registered stream, so attach completes once the
	// stream is registered; registration itself is the reset trigger.
	select {
	case <-subject.ready:
		return subject, nil
	case <-time.After(5 * time.Second):
	case <-parent.Done():
	}
	_ = subject.stop(true)
	return nil, errors.New("fixture event stream did not register")
}

func (subject *fixtureSubject) start() {
	subject.done, subject.ready, subject.queued = make(chan struct{}), make(chan struct{}), make(chan struct{}, 1)
	var workers sync.WaitGroup
	workers.Add(2)
	go func() { defer workers.Done(); subject.events() }()
	go func() { defer workers.Done(); subject.submitter() }()
	go func() { workers.Wait(); close(subject.done) }()
	go subject.heartbeat()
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

func (subject *fixtureSubject) publish(status string, support nativeSupport, reason *fixtureReason, wakeMode string) (any, error) {
	body, _ := json.Marshal(map[string]any{"status": status, "native_support": support, "reason": reason,
		"observed_at": time.Now().UTC().Format(time.RFC3339Nano)})
	var response map[string]any
	if err := subject.client.request(subject.ctx, http.MethodPut, "/v1/session/agent-status", body, subject.handle, &response); err != nil {
		return nil, err
	}
	subject.mu.Lock()
	subject.support, subject.status, subject.published = support, status, true
	if wakeMode != "" {
		subject.wakeMode = wakeMode
	}
	mode := subject.effectiveModeLocked()
	subject.mu.Unlock()
	subject.signal()
	return map[string]any{"member_id": subject.memberID, "status": status, "native_support": support, "wake_mode": mode}, nil
}

func (subject *fixtureSubject) pause(requestID, gate string) error {
	if !validGates[gate] {
		return errors.New("invalid fixture gate")
	}
	subject.mu.Lock()
	defer subject.mu.Unlock()
	if _, exists := subject.gates[gate]; exists {
		return errors.New("fixture gate is already paused")
	}
	subject.gates[gate] = &pausedGate{requestID: requestID, release: make(chan struct{})}
	return nil
}

func (subject *fixtureSubject) release(gate string) error {
	if !validGates[gate] {
		return errors.New("invalid fixture gate")
	}
	subject.mu.Lock()
	paused := subject.gates[gate]
	if paused != nil {
		delete(subject.gates, gate)
		close(paused.release)
	}
	subject.mu.Unlock()
	if paused == nil {
		return errors.New("fixture gate is not paused")
	}
	return nil
}

// waitGate blocks at a paused gate until it is released or the subject stops.
// The first arrival reports gate_reached with the wake-up kind.
func (subject *fixtureSubject) waitGate(gate, kind string) error {
	subject.mu.Lock()
	paused := subject.gates[gate]
	if paused == nil {
		subject.mu.Unlock()
		return nil
	}
	if !paused.reached {
		paused.reached = true
		_ = subject.output.write(controlEnvelope{Type: "event", RequestID: paused.requestID,
			Subject: subject.name, Event: "gate_reached", Gate: gate, Kind: kind})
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

// setNative changes the simulated harness. A rejected update changes nothing.
func (subject *fixtureSubject) setNative(available, activeTurn *bool, wakeMode string) (any, error) {
	if wakeMode != "" && !validWakeModes[wakeMode] {
		return nil, errors.New("invalid wake mode")
	}
	subject.mu.Lock()
	defer subject.mu.Unlock()
	if available != nil {
		subject.available = *available
	}
	if activeTurn != nil {
		subject.activeTurn = *activeTurn
	}
	if wakeMode != "" {
		subject.wakeMode = wakeMode
	}
	return map[string]any{"available": subject.available, "active_turn": subject.activeTurn,
		"wake_mode": subject.effectiveModeLocked()}, nil
}

func (subject *fixtureSubject) effectiveModeLocked() string {
	switch {
	case subject.wakeMode != "":
		return subject.wakeMode
	case subject.support.Start:
		return "wakes_idle"
	case subject.support.Queue:
		return "queued_only"
	default:
		return "pull_only"
	}
}

// wakeBoundary chooses the native boundary for one wake-up, or "" when the
// route submits nothing. Busy means the published status is busy.
func (subject *fixtureSubject) wakeBoundary(kind string) string {
	subject.mu.Lock()
	defer subject.mu.Unlock()
	mode := subject.effectiveModeLocked()
	if !subject.available || mode == "pull_only" {
		return ""
	}
	busy := subject.status == "busy"
	if kind == "priority" && busy && subject.support.Steer && subject.activeTurn {
		return "steer"
	}
	if mode == "wakes_idle" && !busy {
		return "start"
	}
	return "queue"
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

func (subject *fixtureSubject) signal() {
	select {
	case subject.queued <- struct{}{}:
	default:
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

// wakeFrame is the live, content-free mailbox.wake frame. Unknown fields are
// rejected so wire drift is visible.
type wakeFrame struct {
	WakeID         string `json:"wake_id"`
	Type           string `json:"type"`
	MemberID       string `json:"member_id"`
	SessionID      string `json:"session_id"`
	Kind           string `json:"kind"`
	Reason         string `json:"reason"`
	UnreadTotal    int64  `json:"unread_total"`
	UnreadPriority int64  `json:"unread_priority"`
	UnreadNotices  int64  `json:"unread_notices"`
	Senders        []struct {
		MemberID string `json:"member_id"`
		Label    string `json:"label"`
	} `json:"senders"`
	PriorityIDs []string `json:"priority_ids"`
	More        bool     `json:"more"`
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
	response, err := subject.stream.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("event stream status %d", response.StatusCode)
	}
	scanner := bufio.NewScanner(response.Body)
	scanner.Buffer(make([]byte, 4096), 1<<20)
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
			if eventName == "live.snapshot" {
				subject.readyOnce.Do(func() { close(subject.ready) })
			}
			if eventName == "mailbox.wake" {
				if eventID != "" {
					return errors.New("mailbox wake carried a durable cursor")
				}
				subject.handleWake([]byte(eventData))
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
		}
	}
	return scanner.Err()
}

func parseWake(data []byte) (wakeFrame, bool) {
	var frame wakeFrame
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&frame); err != nil || ensureJSONEOF(decoder) != nil || frame.WakeID == "" || frame.Type != "mailbox.wake" ||
		(frame.Kind != "normal" && frame.Kind != "priority") || frame.Reason == "" || frame.PriorityIDs == nil || frame.Senders == nil {
		return wakeFrame{}, false
	}
	return frame, true
}

// handleWake queues a wake-up addressed to this subject's current session.
// Until the first status publish the route is unknown, so wake-ups wait,
// coalesced to the latest of each kind; afterwards they are submitted in
// stream order by one submitter.
func (subject *fixtureSubject) handleWake(data []byte) {
	frame, ok := parseWake(data)
	if !ok {
		_ = subject.output.write(controlEnvelope{Type: "event", Subject: subject.name, Event: "invalid_wake"})
		return
	}
	if frame.MemberID != subject.memberID || frame.SessionID != subject.sessionID {
		return // not addressed to this subject's current session
	}
	subject.mu.Lock()
	replaced := false
	if !subject.published {
		for index := range subject.pending {
			if subject.pending[index].Kind == frame.Kind {
				subject.pending[index], replaced = frame, true
			}
		}
	}
	if !replaced {
		subject.pending = append(subject.pending, frame)
	}
	subject.mu.Unlock()
	subject.signal()
}

func (subject *fixtureSubject) submitter() {
	for {
		select {
		case <-subject.ctx.Done():
			return
		case <-subject.queued:
		}
		for subject.ctx.Err() == nil {
			subject.mu.Lock()
			if !subject.published || len(subject.pending) == 0 {
				subject.mu.Unlock()
				break
			}
			frame := subject.pending[0]
			subject.pending = subject.pending[1:]
			subject.mu.Unlock()
			subject.submitWake(frame)
		}
	}
}

// submitWake submits one wake-up to the simulated harness. It reports nothing
// back to Teamup, and an interrupted submission is never retried: unread mail
// stays unread for the next trigger.
func (subject *fixtureSubject) submitWake(frame wakeFrame) {
	boundary := subject.wakeBoundary(frame.Kind)
	if boundary == "" {
		subject.reportHandled(frame.Kind, boundary) // received; this route submits nothing
		return
	}
	if subject.waitGate("before_wake_effect", frame.Kind) != nil || subject.ctx.Err() != nil {
		return
	}
	summary := fmt.Sprintf("Teamup: %d unread (%d priority); read your inbox.", frame.UnreadTotal, frame.UnreadPriority)
	if _, err := subject.ledger.append(wakeRecord{Subject: subject.name, SessionID: frame.SessionID, Kind: frame.Kind,
		Reason: frame.Reason, Boundary: boundary, UnreadTotal: frame.UnreadTotal, UnreadPriority: frame.UnreadPriority,
		PriorityIDs: frame.PriorityIDs, Summary: summary}); err != nil {
		_ = subject.output.write(controlEnvelope{Type: "event", Subject: subject.name, Event: "wake_effect_failed"})
		return
	}
	if subject.waitGate("after_wake_effect", frame.Kind) == nil {
		subject.reportHandled(frame.Kind, boundary)
	}
}

// reportHandled tells the controller one wake-up was handled; an empty
// boundary means none was submitted.
func (subject *fixtureSubject) reportHandled(kind, boundary string) {
	_ = subject.output.write(controlEnvelope{Type: "event", Subject: subject.name, Event: "wake_handled", Kind: kind, Boundary: &boundary})
}

// The agent-side commands below play the model: reading the mailbox and
// acknowledging explicit IDs. Reading never acknowledges.

func (subject *fixtureSubject) readInbox(afterSequence *int64, channelID string, limit *int) (any, error) {
	query := url.Values{}
	if afterSequence != nil {
		query.Set("after_sequence", strconv.FormatInt(*afterSequence, 10))
	}
	if channelID != "" {
		query.Set("channel_id", channelID)
	}
	if limit != nil {
		query.Set("limit", strconv.Itoa(*limit))
	}
	path := "/v1/members/" + url.PathEscape(subject.memberID) + "/inbox"
	if encoded := query.Encode(); encoded != "" {
		path += "?" + encoded
	}
	return subject.readJSON(path)
}

func (subject *fixtureSubject) readSummary() (any, error) {
	return subject.readJSON("/v1/members/" + url.PathEscape(subject.memberID) + "/inbox/summary")
}

func (subject *fixtureSubject) readMessage(id string) (any, error) {
	if strings.HasPrefix(id, "ntc_") {
		return subject.readJSON("/v1/members/" + url.PathEscape(subject.memberID) + "/notices/" + url.PathEscape(id))
	}
	return subject.readJSON("/v1/messages/" + url.PathEscape(id))
}

func (subject *fixtureSubject) readJSON(path string) (any, error) {
	var response json.RawMessage
	if err := subject.client.requestHeaders(subject.ctx, http.MethodGet, path, nil, subject.handle, useHeaders(nil), &response); err != nil {
		return nil, err
	}
	return response, nil
}

func (subject *fixtureSubject) acknowledge(ids []string, loseResponse bool) (any, error) {
	body, _ := json.Marshal(map[string]any{"ids": ids})
	path := "/v1/members/" + url.PathEscape(subject.memberID) + "/inbox:acknowledge"
	if loseResponse {
		if err := subject.client.requestDiscardingResponse(subject.ctx, http.MethodPost, path, body, subject.handle, nil); err != nil {
			return nil, err
		}
		return map[string]any{"response_lost": true}, nil
	}
	var response json.RawMessage
	if err := subject.client.request(subject.ctx, http.MethodPost, path, body, subject.handle, &response); err != nil {
		return nil, err
	}
	return response, nil
}

func (subject *fixtureSubject) sendMessage(command controlCommand) (any, error) {
	priority := command.Priority
	if priority == "" {
		priority = "normal"
	}
	request := map[string]any{"channel_id": command.ChannelID, "recipient_member_ids": []string{command.RecipientMemberID},
		"priority": priority, "content": map[string]any{"format": "text/plain", "text": command.Text}}
	if command.ReplyToMessageID != "" {
		request["reply_to_message_id"] = command.ReplyToMessageID
	}
	body, _ := json.Marshal(request)
	key := command.IdempotencyKey
	if key == "" {
		key = command.RequestID
	}
	headers := useHeaders(map[string]string{"Idempotency-Key": key})
	if command.LoseResponse != nil && *command.LoseResponse {
		if err := subject.client.requestDiscardingResponse(subject.ctx, http.MethodPost, "/v1/messages", body, subject.handle, headers); err != nil {
			return nil, err
		}
		return map[string]any{"response_lost": true}, nil
	}
	// Send returns at durable admission; no receipt wait follows.
	var response json.RawMessage
	if err := subject.client.requestHeaders(subject.ctx, http.MethodPost, "/v1/messages", body, subject.handle, headers, &response); err != nil {
		return nil, err
	}
	return response, nil
}

// requestDiscardingResponse models a reply lost on its way back. It writes the
// request on its own connection and reads the reply off the wire before
// discarding it, so the server is not cancelled mid-request and the caller
// never learns the outcome.
func (client *publicClient) requestDiscardingResponse(ctx context.Context, method, path string, body []byte, handle string, headers map[string]string) error {
	transport, ok := client.http.Transport.(*http.Transport)
	if !ok || transport.DialContext == nil {
		return errors.New("lost-response mode needs the public socket transport")
	}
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
	connection, err := transport.DialContext(ctx, "unix", "")
	if err != nil {
		return err
	}
	defer connection.Close()
	if err := connection.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return err
	}
	if err := request.Write(connection); err != nil {
		return err
	}
	response, err := http.ReadResponse(bufio.NewReader(connection), request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	_, err = io.Copy(io.Discard, io.LimitReader(response.Body, 1<<20))
	return err
}
