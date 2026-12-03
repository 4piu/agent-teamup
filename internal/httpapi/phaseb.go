package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/connectorprotocol"
	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/session"
	"github.com/4piu/agent-teamup/internal/settings"
)

const maxPublicEventBytes = 64 << 10

type cohortDocument struct {
	ChannelID string   `json:"channel_id"`
	MemberIDs []string `json:"member_ids"`
}

type callerDocument struct {
	Role      string `json:"role"`
	MemberID  string `json:"member_id,omitempty"`
	ServiceID string `json:"service_id,omitempty"`
}

type snapshotDocument struct {
	RoomInstructions roomInstructionsDocument `json:"room_instructions"`
	Project          map[string]string        `json:"project"`
	ThroughSequence  int64                    `json:"through_sequence"`
	Members          []memberDocument         `json:"members"`
	Channels         []channelDocument        `json:"channels"`
	Cohorts          []cohortDocument         `json:"cohorts"`
	Instructions     []instructionDocument    `json:"instructions"`
	EnabledServices  []enabledServiceDocument `json:"enabled_services"`
	Caller           callerDocument           `json:"caller"`
	Live             chat.LiveSnapshot        `json:"live"`
	Settings         settings.Snapshot        `json:"settings"`
}

type enabledServiceDocument struct {
	ServiceID string `json:"service_id"`
	PluginID  string `json:"plugin_id"`
	Revision  int64  `json:"revision"`
}

func (server *Server) getProject(writer http.ResponseWriter, _ *http.Request, _ session.Session, _ chat.Actor) {
	writeJSON(writer, http.StatusOK, map[string]string{"project_id": server.repository.ProjectID()})
}

func (server *Server) getSnapshot(writer http.ResponseWriter, request *http.Request, caller session.Session, _ chat.Actor) {
	durable, err := server.repository.ReadDurableSnapshot(request.Context(), viewerFromSession(caller))
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	live, err := server.repository.ReadLiveSnapshot(request.Context())
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	if caller.Role != session.RoleOperator {
		chat.RedactWorkerActivitySnapshot(&live)
	}
	document := snapshotDocument{
		RoomInstructions: roomInstructionsToDocument(durable.RoomInstructions),
		Project:          map[string]string{"project_id": durable.ProjectID}, ThroughSequence: durable.ThroughSequence,
		Members: make([]memberDocument, 0, len(durable.Members)), Channels: make([]channelDocument, 0, len(durable.Channels)),
		Cohorts: make([]cohortDocument, 0, len(durable.Cohorts)), Instructions: instructionsToDocuments(durable.Instructions),
		EnabledServices: make([]enabledServiceDocument, 0, len(durable.EnabledServices)),
		Caller:          callerDocument{Role: string(caller.Role), MemberID: caller.ActingMemberID, ServiceID: caller.ActingServiceID}, Live: live, Settings: server.settingsFor(caller),
	}
	for _, member := range durable.Members {
		document.Members = append(document.Members, memberToDocumentFor(member, caller.Role))
	}
	for _, channel := range durable.Channels {
		document.Channels = append(document.Channels, channelToDocument(channel))
	}
	for _, cohort := range durable.Cohorts {
		document.Cohorts = append(document.Cohorts, cohortDocument{ChannelID: cohort.ChannelID, MemberIDs: nonNilStrings(cohort.MemberIDs)})
	}
	for _, service := range durable.EnabledServices {
		document.EnabledServices = append(document.EnabledServices, enabledServiceDocument{
			ServiceID: service.ServiceID, PluginID: service.PluginID,
			Revision: service.Revision,
		})
	}
	encoded, err := json.Marshal(document)
	if err != nil {
		writeError(writer, apiError{Status: http.StatusInternalServerError, Code: "internal_error", Message: "could not encode synchronization snapshot"})
		return
	}
	if len(encoded) > server.maxSnapshotBytes {
		writeError(writer, apiError{Status: http.StatusRequestEntityTooLarge, Code: "content_too_large", Message: "synchronization snapshot exceeds the encoded size limit"})
		return
	}
	writer.Header().Set("Content-Type", "application/json")
	writer.WriteHeader(http.StatusOK)
	_, _ = writer.Write(append(encoded, '\n'))
}

func (server *Server) retryMemberLimit(writer http.ResponseWriter, request *http.Request, _ session.Session, _ chat.Actor) {
	credential, err := session.ParseAuthorizationHeader(request.Header)
	if err == nil {
		err = server.repository.RetryMemberLimit(request.Context(), credential, request.PathValue("member_id"))
	}
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	writer.WriteHeader(http.StatusAccepted)
}

func (server *Server) putAgentStatus(writer http.ResponseWriter, request *http.Request, _ session.Session, _ chat.Actor) {
	var body struct {
		LimitHold *struct {
			Since    time.Time       `json:"since"`
			ResetsAt json.RawMessage `json:"resets_at"`
			RetryAt  time.Time       `json:"retry_at"`
		} `json:"limit_hold"`
		Runtime       json.RawMessage `json:"runtime"`
		Status        string          `json:"status"`
		Reason        *chat.Reason    `json:"reason"`
		ObservedAt    *time.Time      `json:"observed_at"`
		NativeSupport *struct {
			Start     *bool `json:"start"`
			Queue     *bool `json:"queue"`
			Steer     *bool `json:"steer"`
			Interrupt *bool `json:"interrupt"`
		} `json:"native_support"`
	}
	if err := decodeStrictRequired(request, &body, maxAgentStatusBodyBytes, "status", "reason", "observed_at", "native_support", "limit_hold"); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	if body.NativeSupport == nil || body.NativeSupport.Start == nil || body.NativeSupport.Queue == nil || body.NativeSupport.Steer == nil || body.NativeSupport.Interrupt == nil {
		writeError(writer, invalidRequest(errors.New("native_support requires start, queue, steer and interrupt booleans")))
		return
	}
	var hold *connectorprotocol.LimitHold
	if body.LimitHold != nil {
		hold = &connectorprotocol.LimitHold{Since: body.LimitHold.Since, RetryAt: body.LimitHold.RetryAt}
		if err := json.Unmarshal(body.LimitHold.ResetsAt, &hold.ResetsAt); err != nil {
			writeError(writer, invalidRequest(errors.New("limit_hold requires resets_at as a date-time or null")))
			return
		}
	}
	credential, err := session.ParseAuthorizationHeader(request.Header)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	status, err := server.repository.PublishAgentStatus(request.Context(), credential, chat.AgentStatusRequest{
		Status: body.Status, Reason: body.Reason, ObservedAt: body.ObservedAt,
		Runtime:       body.Runtime,
		LimitHold:     hold,
		NativeSupport: chat.NativeSupport{Start: *body.NativeSupport.Start, Queue: *body.NativeSupport.Queue, Steer: *body.NativeSupport.Steer, Interrupt: *body.NativeSupport.Interrupt},
	})
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	writeJSON(writer, http.StatusOK, status)
}

type publicDurableEventDocument struct {
	Sequence            int64  `json:"sequence"`
	EventType           string `json:"event_type"`
	CommittedAt         string `json:"committed_at"`
	ActorRole           string `json:"actor_role"`
	ActorMemberID       string `json:"actor_member_id,omitempty"`
	ActorServiceID      string `json:"actor_service_id,omitempty"`
	RepresentedMemberID string `json:"represented_member_id,omitempty"`
	ResourceType        string `json:"resource_type"`
	ResourceID          string `json:"resource_id"`
	Addressed           *bool  `json:"addressed,omitempty"`
	ResourceRevision    *int64 `json:"resource_revision,omitempty"`
	CorrelationID       string `json:"correlation_id,omitempty"`
	TargetServiceID     string `json:"target_service_id,omitempty"`
	TargetMemberID      string `json:"target_member_id,omitempty"`
	State               string `json:"state,omitempty"`
	Tombstone           *bool  `json:"tombstone,omitempty"`
}

func durableEventDocument(event chat.PublicDurableEvent) publicDurableEventDocument {
	addressed := event.Addressed
	if event.ResourceType != "message" {
		addressed = nil
	}
	return publicDurableEventDocument{
		Sequence: event.Sequence, EventType: event.EventType, CommittedAt: formatTime(event.CommittedAt),
		ActorRole: event.ActorRole, ActorMemberID: event.ActorMemberID, ActorServiceID: event.ActorServiceID,
		RepresentedMemberID: event.RepresentedMemberID, ResourceType: event.ResourceType,
		ResourceID: event.ResourceID, ResourceRevision: event.ResourceRevision, CorrelationID: event.CorrelationID,
		Addressed:       addressed,
		TargetServiceID: event.TargetServiceID, TargetMemberID: event.TargetMemberID, State: event.LifecycleState, Tombstone: event.Tombstone,
	}
}

func (server *Server) events(writer http.ResponseWriter, request *http.Request) {
	if !server.requireReady(writer) {
		return
	}
	if request.Header.Get("Accept") != "text/event-stream" {
		writeError(writer, invalidRequest(errors.New("Accept must be text/event-stream")))
		return
	}
	after, cursorPresent, err := eventCursor(request)
	if err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	credential, err := session.ParseAuthorizationHeader(request.Header)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	registration, auth, live, watermark, reset, roomErr := server.repository.RegisterLiveCursor(request.Context(), credential, after, cursorPresent)
	serviceStream := false
	if roomErr != nil {
		if server.serviceAuthentication == nil || !isRoomAuthenticationError(roomErr) {
			writeError(writer, mapError(roomErr))
			return
		}
		service, serviceErr := server.serviceAuthentication.AuthenticateService(request.Context(), credential)
		if serviceErr != nil {
			writeError(writer, mapPluginError(serviceErr))
			return
		}
		registration, err = server.repository.RegisterExternalLive("service:" + service.Session.ID)
		if err != nil {
			writeError(writer, mapError(err))
			return
		}
		auth = service.Session
		serviceStream = true
		live, err = server.repository.CaptureLive(request.Context(), registration)
		if err != nil {
			server.repository.UnregisterLive(registration)
			writeError(writer, mapError(err))
			return
		}
		reset = true
		_, currentWatermark, boundsErr := server.repository.PublicEventBounds(request.Context())
		if boundsErr != nil {
			server.repository.UnregisterLive(registration)
			writeError(writer, mapError(boundsErr))
			return
		}
		watermark = currentWatermark
		server.repository.SetStreamPosition(registration, watermark)
	}
	defer server.repository.UnregisterLive(registration)
	viewer := viewerFromSession(auth)
	if !server.beginStream() {
		writeError(writer, apiError{Status: http.StatusServiceUnavailable, Code: "server_stopping", Message: "server is not ready"})
		return
	}
	defer server.endStream()
	value := struct {
		chat.LiveSnapshot
		CursorReset bool   `json:"cursor_reset"`
		Cursor      *int64 `json:"cursor,omitempty"`
	}{LiveSnapshot: live, CursorReset: reset}
	eventID := after
	if reset {
		value.Cursor = &watermark
		eventID = watermark
	}
	initialLive, err := encodeSSE(strconv.FormatInt(eventID, 10), "live.snapshot", value)
	if err != nil || len(initialLive) > server.maxSnapshotBytes {
		writeError(writer, apiError{Status: http.StatusRequestEntityTooLarge, Code: "content_too_large", Message: "initial live snapshot exceeds the encoded size limit"})
		return
	}
	buffered, err := server.repository.DrainLive(registration)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	initialBuffered, err := encodeLiveEvents(buffered)
	if err != nil {
		writeError(writer, apiError{Status: http.StatusInternalServerError, Code: "internal_error", Message: "could not encode live projection"})
		return
	}
	cursor := after
	if reset {
		cursor = watermark
	}
	page, err := server.repository.ListPublicEvents(request.Context(), viewer, cursor, 100)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	if _, ok := writer.(http.Flusher); !ok {
		writeError(writer, apiError{Status: http.StatusInternalServerError, Code: "internal_error", Message: "streaming is not supported"})
		return
	}
	writer.Header().Set("Content-Type", "text/event-stream")
	writer.Header().Set("Cache-Control", "no-store")
	writer.Header().Set("X-Accel-Buffering", "no")
	writer.WriteHeader(http.StatusOK)
	if !server.writeSSE(writer, initialLive) || !server.writeSSE(writer, initialBuffered) {
		return
	}
	if !server.writeDurablePages(writer, request, registration, viewer, &cursor, page) {
		return
	}
	if err := http.NewResponseController(writer).Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return
	}

	keepaliveC := server.sseKeepaliveC
	var keepalive *time.Ticker
	if keepaliveC == nil {
		keepalive = time.NewTicker(server.sseKeepalive)
		defer keepalive.Stop()
		keepaliveC = keepalive.C
	}
	lease := time.NewTimer(time.Until(auth.ExpiresAt))
	defer lease.Stop()
	for {
		select {
		case <-request.Context().Done():
			return
		case <-server.streamContext.Done():
			return
		case <-registration.Done():
			return
		case <-registration.Wake():
			values, drainErr := server.repository.DrainLive(registration)
			if drainErr != nil {
				return
			}
			encoded, encodeErr := encodeLiveEvents(values)
			if encodeErr != nil || !server.writeSSE(writer, encoded) {
				return
			}
		case <-registration.DurableWake():
			if server.eventBatchWindow > 0 {
				select {
				case <-server.eventBatchAfter(server.eventBatchWindow):
				case <-request.Context().Done():
					return
				case <-server.streamContext.Done():
					return
				case <-registration.Done():
					return
				}
			}
			for {
				select {
				case <-registration.DurableWake():
					continue
				default:
				}
				break
			}
			if !server.scanDurable(writer, request, registration, viewer, &cursor) {
				return
			}
		case <-keepaliveC:
			if serviceStream {
				current, lookupErr := server.serviceAuthentication.LookupService(request.Context(), credential)
				if lookupErr != nil {
					return
				}
				auth = current.Session
			}
			if !server.writeSSE(writer, []byte(": keepalive\n\n")) {
				return
			}
		case <-lease.C:
			var current session.Session
			var lookupErr error
			if serviceStream {
				var service plugins.ServiceSession
				service, lookupErr = server.serviceAuthentication.LookupService(request.Context(), credential)
				current = service.Session
			} else {
				current, lookupErr = server.repository.LookupSession(request.Context(), credential)
			}
			if lookupErr != nil {
				return
			}
			delay := time.Until(current.ExpiresAt)
			if delay <= 0 {
				return
			}
			lease.Reset(delay)
		}
	}
}

func isRoomAuthenticationError(err error) bool {
	return errors.Is(err, session.ErrUnauthenticated) ||
		errors.Is(err, session.ErrSessionClosed) ||
		errors.Is(err, session.ErrSessionExpired) ||
		errors.Is(err, session.ErrSessionRevoked)
}

func eventCursor(request *http.Request) (int64, bool, error) {
	if err := validateQuery(request, "after_sequence"); err != nil {
		return 0, false, err
	}
	queryValues, queryPresent := request.URL.Query()["after_sequence"]
	headerValues := request.Header.Values("Last-Event-ID")
	if len(headerValues) > 1 {
		return 0, false, errors.New("Last-Event-ID must appear at most once")
	}
	if !queryPresent && len(headerValues) == 0 {
		return 0, false, nil
	}
	parse := func(value, name string) (int64, error) {
		if value == "" || strings.TrimSpace(value) != value {
			return 0, fmt.Errorf("invalid %s", name)
		}
		cursor, err := strconv.ParseInt(value, 10, 64)
		if err != nil || cursor < 0 || strconv.FormatInt(cursor, 10) != value {
			return 0, fmt.Errorf("invalid %s", name)
		}
		return cursor, nil
	}
	var queryCursor, headerCursor int64
	var err error
	if queryPresent {
		queryCursor, err = parse(queryValues[0], "after_sequence")
		if err != nil {
			return 0, false, err
		}
	}
	if len(headerValues) == 1 {
		headerCursor, err = parse(headerValues[0], "Last-Event-ID")
		if err != nil {
			return 0, false, err
		}
	}
	if queryPresent && len(headerValues) == 1 && queryCursor != headerCursor {
		return 0, false, errors.New("after_sequence and Last-Event-ID must match")
	}
	if queryPresent {
		return queryCursor, true, nil
	}
	return headerCursor, true, nil
}

func encodeSSE(id, event string, value any) ([]byte, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	var result bytes.Buffer
	if id != "" {
		fmt.Fprintf(&result, "id: %s\n", id)
	}
	fmt.Fprintf(&result, "event: %s\ndata: %s\n\n", event, data)
	return result.Bytes(), nil
}

func encodeLiveEvents(events []chat.LiveEvent) ([]byte, error) {
	var result bytes.Buffer
	for _, event := range events {
		var value any
		switch event.Kind {
		case "live.member":
			value = event.Member
		case "live.runtime":
			value = event.Runtime
		case "connection.closed":
			value = event.Connection
		case connectorprotocol.MemberLimitRetry:
			value = event.LimitRetry
		default:
			return nil, errors.New("invalid live event kind")
		}
		encoded, err := encodeSSE("", event.Kind, value)
		if err != nil {
			return nil, err
		}
		result.Write(encoded)
	}
	return result.Bytes(), nil
}

func (server *Server) scanDurable(writer http.ResponseWriter, request *http.Request, registration chat.LiveRegistration, viewer chat.EventViewer, cursor *int64) bool {
	if server.onDurableScan != nil {
		server.onDurableScan()
	}
	page, err := server.repository.ListPublicEvents(request.Context(), viewer, *cursor, 100)
	if err != nil {
		return false
	}
	return server.writeDurablePages(writer, request, registration, viewer, cursor, page)
}

func (server *Server) writeDurablePages(writer http.ResponseWriter, request *http.Request, registration chat.LiveRegistration, viewer chat.EventViewer, cursor *int64, page chat.PublicEventPage) bool {
	for {
		lastWritten := *cursor
		for _, event := range page.Events {
			encoded, err := encodeSSE(strconv.FormatInt(event.Sequence, 10), "durable.event", durableEventDocument(event))
			if err != nil || len(encoded) > maxPublicEventBytes || !server.writeSSE(writer, encoded) {
				return false
			}
			lastWritten = event.Sequence
		}
		if page.ThroughSequence > lastWritten {
			encoded, err := encodeSSE(strconv.FormatInt(page.ThroughSequence, 10), "durable.cursor", map[string]int64{"through_sequence": page.ThroughSequence})
			if err != nil || !server.writeSSE(writer, encoded) {
				return false
			}
		}
		*cursor = page.ThroughSequence
		server.repository.SetStreamPosition(registration, *cursor)
		if !page.HasMore {
			return true
		}
		var err error
		page, err = server.repository.ListPublicEvents(request.Context(), viewer, *cursor, 100)
		if err != nil {
			return false
		}
	}
}

func (server *Server) writeSSE(writer http.ResponseWriter, data []byte) bool {
	if len(data) == 0 {
		return true
	}
	controller := http.NewResponseController(writer)
	if err := controller.SetWriteDeadline(time.Now().Add(server.sseWriteTimeout)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return false
	}
	if _, err := writer.Write(data); err != nil {
		return false
	}
	if err := controller.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return false
	}
	return true
}

func (server *Server) postHumanActivity(writer http.ResponseWriter, request *http.Request, _ session.Session, actor chat.Actor) {
	if err := requireEmptyBody(request); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	if err := server.repository.RecordHumanActivity(request.Context(), actor); err != nil {
		writeError(writer, mapError(err))
		return
	}
	writer.WriteHeader(http.StatusNoContent)
}

// parseIdleMinutes accepts the exact integer values in the status schema,
// including decimal and exponent spellings. Zero indicates an invalid value.
func parseIdleMinutes(raw json.RawMessage) int {
	value, ok := new(big.Rat).SetString(string(raw))
	if !ok || !value.IsInt() || !value.Num().IsInt64() {
		return 0
	}
	switch minutes := value.Num().Int64(); minutes {
	case 5, 10, 15, 30, 60:
		return int(minutes)
	default:
		return 0
	}
}

// putHumanStatus applies one transition to the attached human's status. The
// result is the status afterwards, whether the transition applied or, for an
// automatic one that no longer applies, did nothing.
func (server *Server) putHumanStatus(writer http.ResponseWriter, request *http.Request, _ session.Session, actor chat.Actor) {
	var body struct {
		State       string          `json:"state"`
		Automatic   bool            `json:"automatic"`
		IdleMinutes json.RawMessage `json:"idle_minutes"`
	}
	if err := decodeStrictRequired(request, &body, maxRequestBodyBytes, "state", "automatic"); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	var idleMinutes int
	if body.Automatic && body.State == chat.HumanAway {
		if body.IdleMinutes == nil {
			writeError(writer, invalidRequest(errors.New("idle_minutes is required for an automatic away")))
			return
		}
		idleMinutes = parseIdleMinutes(body.IdleMinutes)
		if idleMinutes == 0 {
			writeError(writer, invalidRequest(errors.New("idle_minutes must be one of 5, 10, 15, 30, or 60")))
			return
		}
	} else if body.IdleMinutes != nil {
		writeError(writer, invalidRequest(errors.New("idle_minutes is only for an automatic away")))
		return
	}
	status, err := server.repository.SetHumanStatus(request.Context(), actor, body.State, body.Automatic, idleMinutes)
	var activeElsewhere *chat.HumanActiveElsewhereError
	if errors.As(err, &activeElsewhere) {
		// Round up so the retry cannot come before the room's idle threshold.
		retryAfterMS := 1 + (activeElsewhere.RetryAfter - 1).Milliseconds()
		writeJSON(writer, http.StatusConflict, map[string]any{"error": "active_elsewhere", "retry_after_ms": retryAfterMS})
		return
	}
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"human_status": humanStatusToDocument(&status)})
}

// settingsFor is the settings a caller is told: an agent gets its own effective
// settings (the room values with its overrides); an operator, whether or not
// acting as a member, and a service get the room values.
func (server *Server) settingsFor(caller session.Session) settings.Snapshot {
	if caller.Role == session.RoleAgent && caller.ActingMemberID != "" {
		return server.settingsSnapshotFor(caller.ActingMemberID)
	}
	return server.settingsSnapshot()
}

func viewerFromSession(s session.Session) chat.EventViewer {
	kind := chat.ViewerPerson
	switch s.Role {
	case session.RoleAgent:
		kind = chat.ViewerAgent
	case session.RoleService:
		kind = chat.ViewerService
	}
	return chat.EventViewer{MemberID: s.ActingMemberID, ServiceID: s.ActingServiceID, Kind: kind}
}
