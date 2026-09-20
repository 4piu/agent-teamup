package chat

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"
)

var (
	ErrLiveOverflow     = errors.New("live subscriber buffer overflow")
	ErrLiveSessionEnded = errors.New("live session ended")
)

type LiveRegistration struct {
	token       uint64
	wake        <-chan struct{}
	durableWake <-chan struct{}
	done        <-chan struct{}
}

func (registration LiveRegistration) Wake() <-chan struct{}        { return registration.wake }
func (registration LiveRegistration) DurableWake() <-chan struct{} { return registration.durableWake }
func (registration LiveRegistration) Done() <-chan struct{}        { return registration.done }

type liveHub struct {
	mu             sync.Mutex
	clock          Clock
	config         LiveConfig
	members        map[string]liveMemberState
	statuses       map[string]*agentStatusRecord
	statusBytes    int
	runtime        LiveRuntime
	nextSequence   uint64
	nextToken      uint64
	subscribers    map[uint64]*liveSubscriber
	sessionStreams map[string]int
}

type liveMemberState struct {
	online    bool
	sessionID string
	active    bool
}

type agentStatusRecord struct {
	sessionID      string
	publication    uint64
	current        CurrentAgentStatus
	canonical      []byte
	contracts      map[string]compiledAgentMethod
	contractBytes  int
	currentMethods map[string]compiledAgentMethod
	timer          LiveTimer
}

type bufferedLiveEvent struct {
	sequence uint64
	event    LiveEvent
	bytes    int
}

type liveSubscriber struct {
	sessionID   string
	wake        chan struct{}
	durableWake chan struct{}
	buffer      []bufferedLiveEvent
	bytes       int
	done        chan struct{}
	terminal    error
}

func newLiveHub(clock Clock, config LiveConfig) (*liveHub, error) {
	if config.StatusFreshness == 0 {
		config.StatusFreshness = DefaultAgentStatusFreshness
	}
	if config.EvidenceFutureSkew == 0 {
		config.EvidenceFutureSkew = DefaultAgentEvidenceSkew
	}
	if config.MaxStatusBytes == 0 {
		config.MaxStatusBytes = DefaultMaxAgentStatusBytes
	}
	if config.MaxSubscribers == 0 {
		config.MaxSubscribers = DefaultMaxLiveSubscribers
	}
	if config.MaxStreamsPerSession == 0 {
		config.MaxStreamsPerSession = DefaultMaxSessionStreams
	}
	if config.MaxBufferEvents == 0 {
		config.MaxBufferEvents = DefaultMaxLiveBufferEvents
	}
	if config.MaxBufferBytes == 0 {
		config.MaxBufferBytes = DefaultMaxLiveBufferBytes
	}
	if config.AfterFunc == nil {
		config.AfterFunc = func(delay time.Duration, callback func()) LiveTimer {
			return time.AfterFunc(delay, callback)
		}
	}
	if clock == nil || config.StatusFreshness <= 0 || config.EvidenceFutureSkew < 0 ||
		config.MaxStatusBytes < 1 || config.MaxSubscribers < 1 || config.MaxStreamsPerSession < 1 ||
		config.MaxBufferEvents < 1 || config.MaxBufferBytes < 1 {
		return nil, errors.New("invalid live-state configuration")
	}
	return &liveHub{
		clock: clock, config: config, members: make(map[string]liveMemberState),
		statuses: make(map[string]*agentStatusRecord),
		runtime:  LiveRuntime{State: "ready"}, subscribers: make(map[uint64]*liveSubscriber),
		sessionStreams: make(map[string]int),
	}, nil
}

func (hub *liveHub) replaceMember(memberID string, online bool, sessionID string, active bool) {
	hub.mu.Lock()
	defer hub.mu.Unlock()
	prior, existed := hub.members[memberID]
	hub.members[memberID] = liveMemberState{online: online, sessionID: sessionID, active: active}
	removedStatus := false
	if status := hub.statuses[memberID]; status != nil && (!online || status.sessionID != sessionID) {
		hub.removeStatusLocked(memberID)
		removedStatus = true
	}
	if !existed || prior.online != online || prior.sessionID != sessionID || prior.active != active || removedStatus {
		member := hub.memberProjectionLocked(memberID)
		hub.emitLocked(LiveEvent{Kind: "live.member", Member: &member})
	}
}

func (hub *liveHub) publishStatus(memberID, sessionID string, prepared preparedAgentStatus) (CurrentAgentStatus, error) {
	hub.mu.Lock()
	defer hub.mu.Unlock()
	member, ok := hub.members[memberID]
	if !ok || !member.active || !member.online || member.sessionID != sessionID {
		return CurrentAgentStatus{}, ErrSessionFence
	}
	current := hub.statuses[memberID]
	if current != nil {
		if current.sessionID != sessionID {
			return CurrentAgentStatus{}, ErrSessionFence
		}
	}
	contracts := make(map[string]compiledAgentMethod, maxAgentMethods)
	if current != nil {
		for key, method := range current.contracts {
			contracts[key] = method
		}
	}
	for key, method := range prepared.compiledMethods {
		if prior, exists := contracts[key]; exists {
			if !equalAgentMethodContract(prior.method, method.method) {
				return CurrentAgentStatus{}, fmt.Errorf("%w: current agent method contract changed", ErrConflict)
			}
			// Reuse the first compiled contract. Canonically equal publications do
			// not need to retain another compiled schema graph.
			prepared.compiledMethods[key] = prior
			continue
		}
		if len(contracts) >= maxAgentMethods {
			return CurrentAgentStatus{}, fmt.Errorf("%w: current session method contract cache exceeds %d", ErrResourceLimit, maxAgentMethods)
		}
		contracts[key] = method
	}
	oldBytes := 0
	if current != nil {
		oldBytes = len(current.canonical) + current.contractBytes
	}
	contractBytes := compiledContractBytes(contracts)
	newBytes := len(prepared.canonical) + contractBytes
	if hub.statusBytes-oldBytes+newBytes > hub.config.MaxStatusBytes {
		return CurrentAgentStatus{}, fmt.Errorf("%w: project agent-status bytes exceed %d", ErrResourceLimit, hub.config.MaxStatusBytes)
	}
	if current != nil && current.timer != nil {
		current.timer.Stop()
	}
	hub.nextSequence++
	publication := hub.nextSequence
	record := &agentStatusRecord{
		sessionID: sessionID, publication: publication,
		current: cloneCurrentAgentStatus(prepared.status), canonical: append([]byte(nil), prepared.canonical...),
		contracts: contracts, contractBytes: contractBytes,
		currentMethods: cloneCompiledMethodMap(prepared.compiledMethods),
	}
	hub.statuses[memberID] = record
	hub.statusBytes = hub.statusBytes - oldBytes + newBytes
	if !hub.clock.Now().UTC().Before(record.current.FreshUntil) {
		decayAgentStatus(&record.current)
	} else {
		delay := record.current.FreshUntil.Sub(hub.clock.Now().UTC())
		record.timer = hub.config.AfterFunc(delay, func() { hub.expireStatus(memberID, sessionID, publication) })
	}
	projection := hub.memberProjectionLocked(memberID)
	hub.emitLocked(LiveEvent{Kind: "live.member", Member: &projection})
	return cloneCurrentAgentStatus(record.current), nil
}

// currentMethodContract returns a private compiled contract only when the
// method is in the same current, fresh, fenced session advertisement. Agent
// availability and work state deliberately do not participate in support.
func (hub *liveHub) currentMethodContract(
	memberID, sessionID, methodID string,
	contractVersion int64,
	at time.Time,
) (compiledAgentMethod, bool) {
	hub.mu.Lock()
	defer hub.mu.Unlock()
	member, ok := hub.members[memberID]
	if !ok || !member.active || !member.online || member.sessionID != sessionID {
		return compiledAgentMethod{}, false
	}
	record := hub.statuses[memberID]
	if record == nil || record.sessionID != sessionID || !at.UTC().Before(record.current.FreshUntil) {
		return compiledAgentMethod{}, false
	}
	method, ok := record.currentMethods[agentMethodKey(methodID, contractVersion)]
	if !ok {
		return compiledAgentMethod{}, false
	}
	return cloneCompiledAgentMethod(method), true
}

func cloneCompiledMethodMap(input map[string]compiledAgentMethod) map[string]compiledAgentMethod {
	result := make(map[string]compiledAgentMethod, len(input))
	for key, method := range input {
		result[key] = cloneCompiledAgentMethod(method)
	}
	return result
}

func cloneCompiledAgentMethod(input compiledAgentMethod) compiledAgentMethod {
	result := input
	result.method.ArgumentsSchema = append([]byte(nil), input.method.ArgumentsSchema...)
	result.method.ResultSchema = append([]byte(nil), input.method.ResultSchema...)
	return result
}

func compiledContractBytes(input map[string]compiledAgentMethod) int {
	total := 0
	for _, method := range input {
		total += method.bytes
	}
	return total
}

func (hub *liveHub) expireStatus(memberID, sessionID string, publication uint64) {
	hub.mu.Lock()
	defer hub.mu.Unlock()
	record := hub.statuses[memberID]
	member := hub.members[memberID]
	if record == nil || record.publication != publication || record.sessionID != sessionID ||
		!member.active || !member.online || member.sessionID != sessionID {
		return
	}
	if now := hub.clock.Now().UTC(); now.Before(record.current.FreshUntil) {
		record.timer = hub.config.AfterFunc(record.current.FreshUntil.Sub(now),
			func() { hub.expireStatus(memberID, sessionID, publication) })
		return
	}
	if record.current.Availability.State == "unknown" && record.current.WorkState == "unknown" {
		return
	}
	decayAgentStatus(&record.current)
	projection := hub.memberProjectionLocked(memberID)
	hub.emitLocked(LiveEvent{Kind: "live.member", Member: &projection})
}

func decayAgentStatus(status *CurrentAgentStatus) {
	status.Availability.State = "unknown"
	status.WorkState = "unknown"
}

func (hub *liveHub) removeStatusLocked(memberID string) {
	if record := hub.statuses[memberID]; record != nil {
		if record.timer != nil {
			record.timer.Stop()
		}
		hub.statusBytes -= len(record.canonical) + record.contractBytes
		delete(hub.statuses, memberID)
	}
}

func (hub *liveHub) allOffline() {
	hub.mu.Lock()
	defer hub.mu.Unlock()
	ids := make([]string, 0, len(hub.members))
	for memberID := range hub.members {
		ids = append(ids, memberID)
	}
	sort.Strings(ids)
	for _, memberID := range ids {
		state := hub.members[memberID]
		changed := state.online || state.sessionID != "" || hub.statuses[memberID] != nil
		state.online = false
		state.sessionID = ""
		hub.members[memberID] = state
		hub.removeStatusLocked(memberID)
		if changed {
			member := hub.memberProjectionLocked(memberID)
			hub.emitLocked(LiveEvent{Kind: "live.member", Member: &member})
		}
	}
}

func (hub *liveHub) memberProjectionLocked(memberID string) LiveMember {
	state := hub.members[memberID]
	member := LiveMember{MemberID: memberID, Online: state.online && state.active}
	if record := hub.statuses[memberID]; record != nil && member.Online && record.sessionID == state.sessionID {
		status := cloneCurrentAgentStatus(record.current)
		member.AgentStatus = &status
	}
	return member
}

func (hub *liveHub) register(sessionID string) (LiveRegistration, error) {
	hub.mu.Lock()
	defer hub.mu.Unlock()
	if len(hub.subscribers) >= hub.config.MaxSubscribers || hub.sessionStreams[sessionID] >= hub.config.MaxStreamsPerSession {
		return LiveRegistration{}, fmt.Errorf("%w: live stream registration limit", ErrResourceLimit)
	}
	hub.nextToken++
	token := hub.nextToken
	wake := make(chan struct{}, 1)
	durableWake := make(chan struct{}, 1)
	done := make(chan struct{})
	hub.subscribers[token] = &liveSubscriber{sessionID: sessionID, wake: wake, durableWake: durableWake, done: done}
	hub.sessionStreams[sessionID]++
	return LiveRegistration{token: token, wake: wake, durableWake: durableWake, done: done}, nil
}

func (hub *liveHub) notifyDurable() {
	hub.mu.Lock()
	defer hub.mu.Unlock()
	for _, subscriber := range hub.subscribers {
		if subscriber.terminal != nil {
			continue
		}
		select {
		case subscriber.durableWake <- struct{}{}:
		default:
		}
	}
}

func (hub *liveHub) capture(registration LiveRegistration) (LiveSnapshot, error) {
	hub.mu.Lock()
	defer hub.mu.Unlock()
	subscriber := hub.subscribers[registration.token]
	if subscriber == nil || registration.token == 0 {
		return LiveSnapshot{}, ErrNotFound
	}
	if subscriber.terminal != nil {
		return LiveSnapshot{}, subscriber.terminal
	}
	cutoff := hub.nextSequence
	kept := subscriber.buffer[:0]
	bytes := 0
	for _, event := range subscriber.buffer {
		if event.sequence > cutoff {
			kept = append(kept, event)
			bytes += event.bytes
		}
	}
	subscriber.buffer = kept
	subscriber.bytes = bytes
	if len(kept) == 0 {
		select {
		case <-subscriber.wake:
		default:
		}
	}
	return hub.snapshotLocked(), nil
}

func (hub *liveHub) snapshot() LiveSnapshot {
	hub.mu.Lock()
	defer hub.mu.Unlock()
	return hub.snapshotLocked()
}

func (hub *liveHub) snapshotLocked() LiveSnapshot {
	ids := make([]string, 0, len(hub.members))
	for memberID, member := range hub.members {
		if member.active {
			ids = append(ids, memberID)
		}
	}
	sort.Strings(ids)
	snapshot := LiveSnapshot{Members: make([]LiveMember, 0, len(ids)), Runtime: hub.runtime}
	for _, memberID := range ids {
		snapshot.Members = append(snapshot.Members, hub.memberProjectionLocked(memberID))
	}
	return snapshot
}

func (hub *liveHub) drain(registration LiveRegistration) ([]LiveEvent, error) {
	hub.mu.Lock()
	defer hub.mu.Unlock()
	subscriber := hub.subscribers[registration.token]
	if subscriber == nil || registration.token == 0 {
		return nil, ErrNotFound
	}
	if subscriber.terminal != nil {
		return nil, subscriber.terminal
	}
	events := make([]LiveEvent, 0, len(subscriber.buffer))
	for _, buffered := range subscriber.buffer {
		events = append(events, cloneLiveEvent(buffered.event))
	}
	subscriber.buffer = nil
	subscriber.bytes = 0
	select {
	case <-subscriber.wake:
	default:
	}
	return events, nil
}

func (hub *liveHub) cancelSession(sessionID string) {
	hub.mu.Lock()
	defer hub.mu.Unlock()
	for _, subscriber := range hub.subscribers {
		if subscriber.sessionID == sessionID {
			hub.terminateSubscriberLocked(subscriber, ErrLiveSessionEnded)
		}
	}
}

func (hub *liveHub) cancelAll() {
	hub.mu.Lock()
	defer hub.mu.Unlock()
	for _, subscriber := range hub.subscribers {
		hub.terminateSubscriberLocked(subscriber, ErrLiveSessionEnded)
	}
}

func (hub *liveHub) terminateSubscriberLocked(subscriber *liveSubscriber, terminal error) {
	if subscriber.terminal != nil {
		return
	}
	subscriber.terminal = terminal
	close(subscriber.done)
	select {
	case subscriber.wake <- struct{}{}:
	default:
	}
}

func (hub *liveHub) unregister(registration LiveRegistration) {
	hub.mu.Lock()
	defer hub.mu.Unlock()
	subscriber := hub.subscribers[registration.token]
	if subscriber == nil || registration.token == 0 {
		return
	}
	delete(hub.subscribers, registration.token)
	hub.sessionStreams[subscriber.sessionID]--
	if hub.sessionStreams[subscriber.sessionID] == 0 {
		delete(hub.sessionStreams, subscriber.sessionID)
	}
}

func (hub *liveHub) setRuntime(runtime LiveRuntime) error {
	if runtime.State != "ready" && runtime.State != "stopping" {
		return fmt.Errorf("%w: invalid live runtime state", ErrInvalidRequest)
	}
	hub.mu.Lock()
	defer hub.mu.Unlock()
	hub.runtime = runtime
	projection := runtime
	hub.emitLocked(LiveEvent{Kind: "live.runtime", Runtime: &projection})
	return nil
}

func (hub *liveHub) emitLocked(event LiveEvent) {
	hub.nextSequence++
	sequence := hub.nextSequence
	encoded, err := json.Marshal(event)
	if err != nil {
		return
	}
	for _, subscriber := range hub.subscribers {
		if subscriber.terminal != nil {
			continue
		}
		if len(subscriber.buffer)+1 > hub.config.MaxBufferEvents || subscriber.bytes+len(encoded) > hub.config.MaxBufferBytes {
			subscriber.buffer = nil
			subscriber.bytes = 0
			hub.terminateSubscriberLocked(subscriber, ErrLiveOverflow)
		} else {
			subscriber.buffer = append(subscriber.buffer, bufferedLiveEvent{
				sequence: sequence, event: cloneLiveEvent(event), bytes: len(encoded),
			})
			subscriber.bytes += len(encoded)
		}
		select {
		case subscriber.wake <- struct{}{}:
		default:
		}
	}
}

func cloneLiveEvent(event LiveEvent) LiveEvent {
	result := LiveEvent{Kind: event.Kind}
	if event.Member != nil {
		member := *event.Member
		if member.AgentStatus != nil {
			status := cloneCurrentAgentStatus(*member.AgentStatus)
			member.AgentStatus = &status
		}
		result.Member = &member
	}
	if event.Runtime != nil {
		runtime := *event.Runtime
		result.Runtime = &runtime
	}
	return result
}

func cloneCurrentAgentStatus(status CurrentAgentStatus) CurrentAgentStatus {
	result := status
	if status.Availability.RetryAt != nil {
		retryAt := *status.Availability.RetryAt
		result.Availability.RetryAt = &retryAt
	}
	result.Methods = make([]AgentMethod, len(status.Methods))
	for index, method := range status.Methods {
		result.Methods[index] = method
		result.Methods[index].ArgumentsSchema = append([]byte(nil), method.ArgumentsSchema...)
		result.Methods[index].ResultSchema = append([]byte(nil), method.ResultSchema...)
	}
	return result
}
