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
}

type pausedGate struct {
	requestID string
	release   chan struct{}
	reached   bool
}

type fixtureSubject struct {
	name, displayName, handle, memberID string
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
	methods                             []string
	available, activeTurn               bool
	finishMode                          string
	observedStart                       map[string]struct{}
	channelIDs                          []string
	instructions                        []instructionDocument
}

type instructionDocument struct {
	ChannelID string `json:"channel_id"`
	Text      string `json:"text"`
	Revision  int64  `json:"revision"`
}

func attachSubject(parent context.Context, client *publicClient, ledger *effectLedger, output *controlWriter, name, displayName string) (*fixtureSubject, error) {
	body, _ := json.Marshal(map[string]any{"adapter_id": "fixture.local", "adapter_version": "1",
		"subject_namespace": "fixture", "subject_value": name, "display_name": displayName})
	var response struct {
		SessionHandle string `json:"session_handle"`
		Member        struct {
			ID string `json:"id"`
		} `json:"member"`
		ChannelIDs   []string              `json:"channel_ids"`
		Instructions []instructionDocument `json:"instructions"`
	}
	if err := client.request(parent, http.MethodPost, "/v1/sessions/agent", body, "", &response); err != nil {
		return nil, err
	}
	if response.SessionHandle == "" || response.Member.ID == "" {
		return nil, errors.New("incomplete agent bootstrap response")
	}
	ctx, cancel := context.WithCancel(parent)
	subject := &fixtureSubject{name: name, displayName: displayName, handle: response.SessionHandle,
		memberID: response.Member.ID, client: client, ledger: ledger, output: output, ctx: ctx, cancel: cancel,
		wake: make(chan struct{}, 1), done: make(chan struct{}), gates: make(map[string]*pausedGate),
		available: true, activeTurn: true, observedStart: make(map[string]struct{}), finishMode: "normal",
		channelIDs: append([]string(nil), response.ChannelIDs...), instructions: append([]instructionDocument(nil), response.Instructions...)}
	go subject.run()
	go subject.heartbeat()
	go subject.events()
	return subject, nil
}

func (subject *fixtureSubject) publish(methodNames []string) (any, error) {
	methods, err := canonicalMethods(methodNames)
	if err != nil {
		return nil, err
	}
	documents := make([]map[string]any, 0, len(methods))
	for _, method := range methods {
		documents = append(documents, methodDocument(method))
	}
	body, _ := json.Marshal(map[string]any{"methods": documents,
		"availability": map[string]any{"state": "available", "evidence_at": time.Now().UTC().Format(time.RFC3339Nano)},
		"work_state":   "idle"})
	var response map[string]any
	if err := subject.client.request(subject.ctx, http.MethodPut, "/v1/session/agent-status", body, subject.handle, &response); err != nil {
		return nil, err
	}
	subject.mu.Lock()
	subject.methods = methods
	subject.mu.Unlock()
	subject.signal()
	return map[string]any{"member_id": subject.memberID, "methods": methods}, nil
}

func methodDocument(name string) map[string]any {
	base := map[string]any{"contract_version": 1, "maximum_arguments_bytes": 4096}
	switch name {
	case "queue":
		base["method_id"], base["display_label"] = "fixture/queue", "Fixture queue"
		base["arguments_schema"] = map[string]any{"type": "object", "required": []string{"value"},
			"properties": map[string]any{"value": map[string]any{"type": "string", "maxLength": 1024}}, "additionalProperties": false}
		base["result_schema"] = ledgerResultSchema()
		base["success_boundary"] = "The fixture effect ledger is synced with one unique queue record."
	case "steer":
		base["method_id"], base["display_label"] = "fixture/steer", "Fixture steer"
		base["arguments_schema"] = map[string]any{"type": "object", "required": []string{"instruction"},
			"properties": map[string]any{"instruction": map[string]any{"type": "string", "maxLength": 1024}}, "additionalProperties": false}
		base["result_schema"] = ledgerResultSchema()
		base["success_boundary"] = "The fixture effect ledger is synced with acceptance into the active turn."
	case "definite-unavailable":
		base["method_id"], base["display_label"] = "fixture/definite-unavailable", "Fixture definite unavailable"
		base["arguments_schema"] = map[string]any{"type": "object", "additionalProperties": false}
		base["success_boundary"] = "This fixture method never succeeds and proves no effect."
	}
	return base
}

func ledgerResultSchema() map[string]any {
	return map[string]any{"type": "object", "required": []string{"ledger_sequence"},
		"properties": map[string]any{"ledger_sequence": map[string]any{"type": "integer", "minimum": 1}}, "additionalProperties": false}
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
	if finishMode != "" && finishMode != "normal" && finishMode != "drop_response_exit" {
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
	var eventID string
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case strings.HasPrefix(line, "id: "):
			eventID = strings.TrimPrefix(line, "id: ")
		case line == "":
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
			eventID = ""
			subject.signal()
		}
	}
	return scanner.Err()
}

type deliveryDocument struct {
	ID              string          `json:"id"`
	MethodID        string          `json:"method_id"`
	ContractVersion int64           `json:"contract_version"`
	Arguments       json.RawMessage `json:"arguments"`
	State           string          `json:"state"`
	Revision        int64           `json:"revision"`
}

func (subject *fixtureSubject) executePending() error {
	path := "/v1/deliveries?recipient_member_id=" + url.QueryEscape(subject.memberID) + "&state=pending&limit=100"
	var page struct {
		Deliveries []deliveryDocument `json:"deliveries"`
	}
	if err := subject.client.request(subject.ctx, http.MethodGet, path, nil, subject.handle, &page); err != nil {
		return err
	}
	for _, delivery := range page.Deliveries {
		if err := subject.execute(delivery); err != nil && !errors.Is(err, context.Canceled) {
			return err
		}
	}
	return nil
}

func (subject *fixtureSubject) execute(delivery deliveryDocument) error {
	if err := subject.waitGate("before_start", delivery.ID); err != nil {
		return err
	}
	started, err := subject.start(delivery)
	if err != nil {
		return err
	}
	if started == nil {
		return nil
	}
	return subject.completeStarted(delivery, *started)
}

type startResponse struct {
	Disposition string           `json:"disposition"`
	Delivery    deliveryDocument `json:"delivery"`
}

func (subject *fixtureSubject) start(delivery deliveryDocument) (*startResponse, error) {
	body, _ := json.Marshal(map[string]any{"expected_revision": delivery.Revision})
	var started struct {
		Disposition string           `json:"disposition"`
		Delivery    deliveryDocument `json:"delivery"`
	}
	err := subject.client.request(subject.ctx, http.MethodPost, "/v1/deliveries/"+delivery.ID+":start", body, subject.handle, &started)
	if err != nil {
		var failure *apiFailure
		if errors.As(err, &failure) && (failure.Status == http.StatusConflict || failure.Status == http.StatusUnauthorized) {
			return nil, nil
		}
		return nil, err
	}
	if started.Disposition != "execute" {
		return nil, nil
	}
	return &startResponse{Disposition: started.Disposition, Delivery: started.Delivery}, nil
}

func (subject *fixtureSubject) completeStarted(delivery deliveryDocument, started startResponse) error {
	subject.mu.Lock()
	subject.observedStart[delivery.ID] = struct{}{}
	subject.mu.Unlock()
	if err := subject.waitGate("after_start_commit", delivery.ID); err != nil {
		return err
	}
	if err := subject.waitGate("before_native_effect", delivery.ID); err != nil {
		return err
	}
	outcome, code, summary := "succeeded", "effect_recorded", "The fixture synced its native effect ledger."
	var result map[string]any
	subject.mu.Lock()
	_, observed := subject.observedStart[delivery.ID]
	available, activeTurn := subject.available, subject.activeTurn
	subject.mu.Unlock()
	if !observed {
		return errors.New("refusing effect before executing commit observation")
	}
	switch delivery.MethodID {
	case "fixture/definite-unavailable":
		outcome, code, summary = "failed", "native_unavailable", "The fixture proved that no native effect occurred."
	case "fixture/steer":
		if !available || !activeTurn {
			outcome, code, summary = "failed", "native_unavailable", "No active fixture turn accepted the instruction."
		} else {
			record, err := subject.ledger.append(subject.name, delivery.ID, delivery.MethodID)
			if err != nil {
				return err
			}
			result = map[string]any{"ledger_sequence": record.Sequence}
		}
	case "fixture/queue":
		if !available {
			outcome, code, summary = "failed", "native_unavailable", "The fixture proved that no native effect occurred."
		} else {
			record, err := subject.ledger.append(subject.name, delivery.ID, delivery.MethodID)
			if err != nil {
				return err
			}
			result = map[string]any{"ledger_sequence": record.Sequence}
		}
	default:
		return errors.New("unexpected delivery method")
	}
	if err := subject.waitGate("after_native_effect", delivery.ID); err != nil {
		return err
	}
	if err := subject.waitGate("before_finish", delivery.ID); err != nil {
		return err
	}
	finish := map[string]any{"expected_revision": started.Delivery.Revision, "outcome": outcome, "code": code, "summary": summary}
	if result != nil {
		finish["result"] = result
	}
	body, _ := json.Marshal(finish)
	subject.mu.Lock()
	mode := subject.finishMode
	subject.finishMode = "normal"
	subject.mu.Unlock()
	if mode == "drop_response_exit" {
		if err := subject.client.writeRequestWithoutResponse(subject.ctx, http.MethodPost,
			"/v1/deliveries/"+delivery.ID+":finish", body, subject.handle); err != nil {
			return err
		}
		exitProcess(0)
		return nil
	}
	return subject.client.request(subject.ctx, http.MethodPost, "/v1/deliveries/"+delivery.ID+":finish", body, subject.handle, nil)
}

func (subject *fixtureSubject) raceStart(deliveryID string) (any, error) {
	var delivery deliveryDocument
	if err := subject.client.request(subject.ctx, http.MethodGet, "/v1/deliveries/"+url.PathEscape(deliveryID), nil, subject.handle, &delivery); err != nil {
		return nil, err
	}
	type result struct {
		started *startResponse
		err     error
	}
	results := make(chan result, 2)
	for range 2 {
		go func() {
			started, err := subject.start(delivery)
			results <- result{started: started, err: err}
		}()
	}
	executeCount, conflictCount := 0, 0
	var winner *startResponse
	for range 2 {
		result := <-results
		if result.err != nil {
			var failure *apiFailure
			if errors.As(result.err, &failure) && failure.Status == http.StatusConflict {
				conflictCount++
				continue
			}
			return nil, result.err
		}
		if result.started != nil {
			executeCount++
			winner = result.started
		}
	}
	if executeCount != 1 || winner == nil {
		return nil, fmt.Errorf("race produced %d execute responses and %d conflicts", executeCount, conflictCount)
	}
	if err := subject.completeStarted(delivery, *winner); err != nil {
		return nil, err
	}
	return map[string]any{"execute_responses": executeCount, "conflicts": conflictCount}, nil
}

func (subject *fixtureSubject) sendMessage(idempotencyKey, channelID, recipientID, text string) (any, error) {
	body, _ := json.Marshal(map[string]any{
		"channel_id":           channelID,
		"recipient_member_ids": []string{recipientID},
		"importance":           "normal",
		"content":              map[string]any{"format": "text/plain", "text": text},
	})
	var response map[string]any
	if err := subject.client.requestHeaders(subject.ctx, http.MethodPost, "/v1/messages", body, subject.handle,
		map[string]string{"Idempotency-Key": idempotencyKey}, &response); err != nil {
		return nil, err
	}
	return response, nil
}

func (client *publicClient) writeRequestWithoutResponse(ctx context.Context, method, path string, body []byte, handle string) error {
	request, err := http.NewRequestWithContext(ctx, method, "http://teamup.local"+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	request.Host = "teamup.local"
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "TeamupSession "+handle)
	connection, err := client.http.Transport.(*http.Transport).DialContext(ctx, "unix", "")
	if err != nil {
		return err
	}
	defer connection.Close()
	return request.Write(connection)
}
