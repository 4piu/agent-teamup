package chat

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/internal/buildinfo"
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
	mu           sync.Mutex
	clock        Clock
	config       LiveConfig
	members      map[string]liveMemberState
	statuses     map[string]*agentStatusRecord
	statusBytes  int
	runtime      LiveRuntime
	nextSequence uint64
	nextToken    uint64
	subscribers  map[uint64]*liveSubscriber
	// serverBuild is this process's build; connectorBuilds are what each
	// member's current external connector reported when it attached.
	serverBuild     buildinfo.Identity
	connectorBuilds map[string]connectorBuildRecord
}

// connectorBuildRecord is one attach's report, good only for that session.
type connectorBuildRecord struct {
	sessionID string
	build     buildinfo.Identity
}

type liveMemberState struct {
	member    Member
	online    bool
	sessionID string
	active    bool
}

type agentStatusRecord struct {
	runtime     map[string]runtimeItem
	sessionID   string
	publication uint64
	current     CurrentAgentStatus
	canonical   []byte
}

type bufferedLiveEvent struct {
	sequence uint64
	event    LiveEvent
	bytes    int
	// sessionScoped events (wake-ups) are addressed to one stream after it
	// registered; the initial snapshot capture must not drop them.
	sessionScoped bool
}

type liveSubscriber struct {
	sessionID          string
	wake               chan struct{}
	durableWake        chan struct{}
	buffer             []bufferedLiveEvent
	bytes              int
	done               chan struct{}
	terminal           error
	terminalAfterDrain error
}

func newLiveHub(clock Clock, config LiveConfig) (*liveHub, error) {
	if config.EvidenceFutureSkew == 0 {
		config.EvidenceFutureSkew = DefaultAgentEvidenceSkew
	}
	if config.MaxStatusBytes == 0 {
		config.MaxStatusBytes = DefaultMaxAgentStatusBytes
	}
	if config.MaxSubscribers == 0 {
		config.MaxSubscribers = DefaultMaxLiveSubscribers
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
	if clock == nil || config.EvidenceFutureSkew < 0 ||
		config.MaxStatusBytes < 1 || config.MaxSubscribers < 1 ||
		config.MaxBufferEvents < 1 || config.MaxBufferBytes < 1 {
		return nil, errors.New("invalid live-state configuration")
	}
	return &liveHub{
		clock: clock, config: config, members: make(map[string]liveMemberState),
		statuses: make(map[string]*agentStatusRecord),
		runtime:  LiveRuntime{State: "ready"}, subscribers: make(map[uint64]*liveSubscriber),
		serverBuild: buildinfo.CurrentIdentity(), connectorBuilds: make(map[string]connectorBuildRecord),
	}, nil
}

// setConnectorBuild records what an attaching external connector reported
// for this session. A nil report (an old or managed connector) clears any
// earlier one, so a reconnect never inherits the previous session's build.
func (hub *liveHub) setConnectorBuild(memberID, sessionID string, build *buildinfo.Identity) {
	hub.mu.Lock()
	defer hub.mu.Unlock()
	if build == nil {
		delete(hub.connectorBuilds, memberID)
		return
	}
	hub.connectorBuilds[memberID] = connectorBuildRecord{sessionID: sessionID, build: *build}
}

// connectorBuildStateLocked is "same", "different" or "unknown" for an online
// agent's current session, and empty for anyone else: the state describes a
// live connector, not a past one.
func (hub *liveHub) connectorBuildStateLocked(member Member) string {
	if member.Kind != MemberAgent || member.Membership != MemberActive || !member.Online || member.CurrentSessionID == "" {
		return ""
	}
	record, found := hub.connectorBuilds[member.ID]
	if !found || record.sessionID != member.CurrentSessionID {
		return buildinfo.CompareIdentity(hub.serverBuild, nil)
	}
	return buildinfo.CompareIdentity(hub.serverBuild, &record.build)
}

func (hub *liveHub) replaceMember(memberID string, online bool, sessionID string, active bool, metadata ...Member) {
	hub.replaceMemberWithPublication(memberID, online, sessionID, active, false, metadata...)
}

func (hub *liveHub) replaceMemberWithPublication(memberID string, online bool, sessionID string, active, publish bool, metadata ...Member) {
	hub.mu.Lock()
	defer hub.mu.Unlock()
	prior, existed := hub.members[memberID]
	member := prior.member
	if len(metadata) > 0 {
		member = metadata[0]
	}
	hub.members[memberID] = liveMemberState{online: online, sessionID: sessionID, active: active, member: member}
	removedStatus := false
	if status := hub.statuses[memberID]; status != nil && !active {
		hub.removeStatusLocked(memberID)
		removedStatus = true
	}
	if publish || !existed || prior.online != online || prior.sessionID != sessionID || prior.active != active || prior.member.DeliveryPaused != member.DeliveryPaused || prior.member.MailPaused != member.MailPaused || prior.member.Revision != member.Revision || prior.member.ControlMode != member.ControlMode || removedStatus {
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
	// Decision: merge independent evidence before budgeting or mutating.
	// Serves: sparse runtime updates never erase activity or other items.
	// Evidence: a null/old activity can accompany a new model or window.
	// Alternative: whole-PUT ordering loses those updates. Cost: per-item bindings.
	var existing map[string]runtimeItem
	if current != nil {
		existing = current.runtime
	}
	merged, runtimeChanged := mergeRuntime(existing, prepared.runtime, sessionID)
	activityChanged := current == nil || prepared.status.ObservedAt != nil &&
		(current.current.ObservedAt == nil || current.sessionID != sessionID || prepared.status.ObservedAt.After(*current.current.ObservedAt))
	if current != nil && current.current.ObservedAt == nil && prepared.status.ObservedAt == nil {
		activityChanged = current.sessionID != sessionID || current.current.NativeSupport != prepared.status.NativeSupport
	}
	if !activityChanged && !runtimeChanged {
		return hub.statusProjectionLocked(memberID), nil
	}
	next := cloneCurrentAgentStatus(prepared.status)
	activitySession := sessionID
	if !activityChanged {
		next = cloneCurrentAgentStatus(current.current)
		activitySession = current.sessionID
	}
	next.PublishedAt = prepared.status.PublishedAt
	next.Runtime = runtimeDocument(merged, true, sessionID)
	canonical, err := json.Marshal(next)
	if err != nil {
		return CurrentAgentStatus{}, err
	}
	oldBytes := 0
	if current != nil {
		oldBytes = len(current.canonical)
	}
	newBytes := len(canonical)
	// Decide the entire eviction before changing any record. History may be
	// forgotten to admit a current observation, but a refused publication
	// must not discard it or the previous current observation.
	projectedBytes := hub.statusBytes - oldBytes + newBytes
	var evict []string
	if projectedBytes > hub.config.MaxStatusBytes {
		for id, record := range hub.statuses {
			state := hub.members[id]
			if id != memberID && record.historical(state) {
				evict = append(evict, id)
			}
		}
		sort.Slice(evict, func(i, j int) bool {
			a, b := hub.statuses[evict[i]].current.ObservedAt, hub.statuses[evict[j]].current.ObservedAt
			if a == nil || b == nil {
				if (a == nil) != (b == nil) {
					return a == nil
				}
			} else if !a.Equal(*b) {
				return a.Before(*b)
			}
			return evict[i] < evict[j]
		})
		used := 0
		for used < len(evict) && projectedBytes > hub.config.MaxStatusBytes {
			projectedBytes -= len(hub.statuses[evict[used]].canonical)
			used++
		}
		if projectedBytes > hub.config.MaxStatusBytes {
			return CurrentAgentStatus{}, fmt.Errorf("%w: project agent-status bytes exceed %d", ErrResourceLimit, hub.config.MaxStatusBytes)
		}
		evict = evict[:used]
	}
	for _, id := range evict {
		hub.removeStatusLocked(id)
		projection := hub.memberProjectionLocked(id)
		hub.emitLocked(LiveEvent{Kind: "live.member", Member: &projection})
	}
	hub.nextSequence++
	publication := hub.nextSequence
	record := &agentStatusRecord{
		sessionID: activitySession, publication: publication, runtime: merged,
		current: next, canonical: canonical,
	}
	hub.statuses[memberID] = record
	hub.statusBytes = hub.statusBytes - oldBytes + newBytes
	projection := hub.memberProjectionLocked(memberID)
	hub.emitLocked(LiveEvent{Kind: "live.member", Member: &projection})
	return hub.statusProjectionLocked(memberID), nil
}

func (hub *liveHub) removeStatusLocked(memberID string) {
	if record := hub.statuses[memberID]; record != nil {
		hub.statusBytes -= len(record.canonical)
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
		if changed {
			member := hub.memberProjectionLocked(memberID)
			hub.emitLocked(LiveEvent{Kind: "live.member", Member: &member})
		}
	}
}

func (hub *liveHub) memberProjectionLocked(memberID string) LiveMember {
	state := hub.members[memberID]
	canonical := state.member
	canonical.ID = memberID
	canonical.Online = state.online && state.active
	canonical.CurrentSessionID = state.sessionID
	canonical.Presence = "offline"
	if canonical.Online {
		canonical.Presence = "online"
	}
	canonical.Activity = hub.memberActivityLocked(canonical)
	canonical.Runtime = hub.memberRuntimeLocked(canonical)
	canonical.ConnectorBuildState = hub.connectorBuildStateLocked(canonical)
	member := LiveMember{MemberID: memberID, Online: canonical.Online, Member: canonical}
	if record := hub.statuses[memberID]; record != nil && member.Online && !record.historical(state) {
		status := hub.statusProjectionLocked(memberID)
		member.AgentStatus = &status
	}
	return member
}

func (hub *liveHub) register(sessionID string) (LiveRegistration, error) {
	hub.mu.Lock()
	defer hub.mu.Unlock()
	if len(hub.subscribers) >= hub.config.MaxSubscribers {
		return LiveRegistration{}, fmt.Errorf("%w: live stream registration limit", ErrResourceLimit)
	}
	hub.nextToken++
	token := hub.nextToken
	wake := make(chan struct{}, 1)
	durableWake := make(chan struct{}, 1)
	done := make(chan struct{})
	hub.subscribers[token] = &liveSubscriber{sessionID: sessionID, wake: wake, durableWake: durableWake, done: done}
	return LiveRegistration{token: token, wake: wake, durableWake: durableWake, done: done}, nil
}

func (hub *liveHub) notifyDurable() {
	hub.mu.Lock()
	defer hub.mu.Unlock()
	for _, subscriber := range hub.subscribers {
		if subscriber.terminal != nil || subscriber.terminalAfterDrain != nil {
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
		if event.sequence > cutoff || event.sessionScoped {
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
	terminal := subscriber.terminalAfterDrain
	subscriber.terminalAfterDrain = nil
	select {
	case <-subscriber.wake:
	default:
	}
	if terminal != nil {
		hub.terminateSubscriberLocked(subscriber, terminal)
	}
	return events, nil
}

// replaceSession queues the exact terminal connection event and only closes
// the subscriber after its next drain has taken that event.
func (hub *liveHub) replaceSession(sessionID string) {
	hub.mu.Lock()
	defer hub.mu.Unlock()
	event := LiveEvent{Kind: "connection.closed", Connection: &ConnectionEvent{Type: "connection.closed", Reason: "replaced"}}
	encoded, _ := json.Marshal(event.Connection)
	hub.nextSequence++
	for _, subscriber := range hub.subscribers {
		if subscriber.sessionID != sessionID || subscriber.terminal != nil {
			continue
		}
		subscriber.buffer = []bufferedLiveEvent{{sequence: hub.nextSequence, event: cloneLiveEvent(event), bytes: len(encoded), sessionScoped: true}}
		subscriber.bytes = len(encoded)
		subscriber.terminalAfterDrain = ErrLiveSessionEnded
		select {
		case <-subscriber.durableWake:
		default:
		}
		select {
		case subscriber.wake <- struct{}{}:
		default:
		}
	}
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
		if subscriber.terminal != nil || subscriber.terminalAfterDrain != nil {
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

// emitToSessionLocked queues an event for the live streams of one session
// only. It reports whether any stream received it.
func (hub *liveHub) emitToSessionLocked(sessionID string, event LiveEvent) bool {
	hub.nextSequence++
	sequence := hub.nextSequence
	encoded, err := json.Marshal(event)
	if err != nil {
		return false
	}
	delivered := false
	for _, subscriber := range hub.subscribers {
		if subscriber.terminal != nil || subscriber.sessionID != sessionID {
			continue
		}
		if len(subscriber.buffer)+1 > hub.config.MaxBufferEvents || subscriber.bytes+len(encoded) > hub.config.MaxBufferBytes {
			subscriber.buffer = nil
			subscriber.bytes = 0
			hub.terminateSubscriberLocked(subscriber, ErrLiveOverflow)
			continue
		}
		subscriber.buffer = append(subscriber.buffer, bufferedLiveEvent{
			sequence: sequence, event: cloneLiveEvent(event), bytes: len(encoded), sessionScoped: true,
		})
		subscriber.bytes += len(encoded)
		delivered = true
		select {
		case subscriber.wake <- struct{}{}:
		default:
		}
	}
	return delivered
}

func (hub *liveHub) emitToSession(sessionID string, event LiveEvent) bool {
	return hub.emitToSessionAfter(sessionID, event, nil)
}

// emitToSessionAfter holds stream admission stable while before records any
// durable state that the accepted enqueue covers.
func (hub *liveHub) emitToSessionAfter(sessionID string, event LiveEvent, before func() bool) bool {
	hub.mu.Lock()
	defer hub.mu.Unlock()
	encoded, err := json.Marshal(event)
	if err != nil {
		return false
	}
	var targets []*liveSubscriber
	for _, subscriber := range hub.subscribers {
		if subscriber.terminal != nil || subscriber.sessionID != sessionID {
			continue
		}
		if len(subscriber.buffer)+1 > hub.config.MaxBufferEvents || subscriber.bytes+len(encoded) > hub.config.MaxBufferBytes {
			subscriber.buffer = nil
			subscriber.bytes = 0
			hub.terminateSubscriberLocked(subscriber, ErrLiveOverflow)
			continue
		}
		targets = append(targets, subscriber)
	}
	if len(targets) == 0 || (before != nil && !before()) {
		return false
	}
	hub.nextSequence++
	sequence := hub.nextSequence
	for _, subscriber := range targets {
		subscriber.buffer = append(subscriber.buffer, bufferedLiveEvent{sequence: sequence, event: cloneLiveEvent(event), bytes: len(encoded), sessionScoped: true})
		subscriber.bytes += len(encoded)
		select {
		case subscriber.wake <- struct{}{}:
		default:
		}
	}
	return true
}

// currentSession reports the member's current live session, if online.
func (hub *liveHub) currentSession(memberID string) (string, bool) {
	hub.mu.Lock()
	defer hub.mu.Unlock()
	state, ok := hub.members[memberID]
	if !ok || !state.online || state.sessionID == "" {
		return "", false
	}
	return state.sessionID, true
}

func cloneLiveEvent(event LiveEvent) LiveEvent {
	result := LiveEvent{Kind: event.Kind}
	if event.Wake != nil {
		wake := *event.Wake
		// Copies keep empty hints as empty arrays, never null.
		wake.Senders = append(make([]SenderHint, 0, len(event.Wake.Senders)), event.Wake.Senders...)
		wake.PriorityIDs = append(make([]string, 0, len(event.Wake.PriorityIDs)), event.Wake.PriorityIDs...)
		result.Wake = &wake
	}
	if event.Member != nil {
		member := *event.Member
		member.Member.Activity = cloneMemberActivity(member.Member.Activity)
		member.Member.Runtime = append(json.RawMessage(nil), member.Member.Runtime...)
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
	if event.Connection != nil {
		connection := *event.Connection
		result.Connection = &connection
	}
	return result
}

func cloneCurrentAgentStatus(status CurrentAgentStatus) CurrentAgentStatus {
	result := status
	result.Reason = cloneReason(status.Reason)
	result.Runtime = append(json.RawMessage(nil), status.Runtime...)
	if status.ObservedAt != nil {
		t := *status.ObservedAt
		result.ObservedAt = &t
	}
	return result
}

func cloneMemberActivity(activity *MemberActivity) *MemberActivity {
	if activity == nil {
		return nil
	}
	copy := *activity
	copy.Reason = cloneReason(activity.Reason)
	if activity.ObservedAt != nil {
		at := *activity.ObservedAt
		copy.ObservedAt = &at
	}
	return &copy
}
