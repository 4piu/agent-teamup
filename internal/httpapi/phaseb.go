package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/session"
	"github.com/4piu/agent-teamup/internal/settings"
)

const maxPublicEventBytes = 64 << 10

type SavedProjectSettings struct {
	State      string               `json:"state"`
	Revision   *string              `json:"revision"`
	RoomValues *settings.RoomValues `json:"room_values"`
	Lifecycle  map[string]any       `json:"lifecycle"`
	Error      *string              `json:"error"`
}
type ProjectSettingsReader interface {
	ReadProjectSettings(context.Context) SavedProjectSettings
}
type ProjectSettingsDocument struct {
	Effective     settings.Snapshot    `json:"effective"`
	Saved         SavedProjectSettings `json:"saved"`
	RestartNeeded bool                 `json:"restart_needed"`
}

func (server *Server) getProjectSettings(writer http.ResponseWriter, request *http.Request, _ session.Session, _ chat.Actor) {
	saved := SavedProjectSettings{State: "unreadable", Lifecycle: map[string]any{"dormant_probe_interval_ms": nil, "on_demand": nil, "agents_after_server_restart": nil}}
	if server.projectSettings != nil {
		saved = server.projectSettings.ReadProjectSettings(request.Context())
	}
	restart := (saved.State != "valid" && saved.State != "missing") || saved.Revision == nil || *saved.Revision != server.settingsSnapshot.Revision
	writeJSON(writer, http.StatusOK, ProjectSettingsDocument{Effective: server.settingsSnapshot, Saved: saved, RestartNeeded: restart})
}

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
}

type enabledServiceDocument struct {
	ServiceID string `json:"service_id"`
	PluginID  string `json:"plugin_id"`
	Revision  int64  `json:"revision"`
}

func (server *Server) getProject(writer http.ResponseWriter, _ *http.Request, _ session.Session, _ chat.Actor) {
	writeJSON(writer, http.StatusOK, map[string]string{"project_id": server.repository.ProjectID()})
}

// getProjectLimits reports the configured send limits, read at server start.
// Decision: a route of its own, not fields on /v1/project. Serves: connectors
// of the previous build keep working across an upgrade; they decode
// /v1/project as a map of strings. Alternative: nested limits on /v1/project,
// which those connectors fail to decode. Cost: one more read route.
func (server *Server) getProjectLimits(writer http.ResponseWriter, _ *http.Request, _ session.Session, _ chat.Actor) {
	limits := server.repository.Settings()
	writeJSON(writer, http.StatusOK, map[string]int64{
		"max_message_bytes": limits.MaxMessageBytes, "max_attachment_bytes": limits.MaxAttachmentBytes,
		"max_message_attachments": limits.MaxMessageAttachments,
	})
}

func (server *Server) getSnapshot(writer http.ResponseWriter, request *http.Request, caller session.Session, _ chat.Actor) {
	durable, err := server.repository.ReadDurableSnapshot(request.Context())
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	live, err := server.repository.ReadLiveSnapshot(request.Context())
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	document := snapshotDocument{
		RoomInstructions: roomInstructionsToDocument(durable.RoomInstructions),
		Project:          map[string]string{"project_id": durable.ProjectID}, ThroughSequence: durable.ThroughSequence,
		Members: make([]memberDocument, 0, len(durable.Members)), Channels: make([]channelDocument, 0, len(durable.Channels)),
		Cohorts: make([]cohortDocument, 0, len(durable.Cohorts)), Instructions: instructionsToDocuments(durable.Instructions),
		EnabledServices: make([]enabledServiceDocument, 0, len(durable.EnabledServices)),
		Caller:          callerDocument{Role: string(caller.Role), MemberID: caller.ActingMemberID, ServiceID: caller.ActingServiceID}, Live: live,
	}
	for _, member := range durable.Members {
		document.Members = append(document.Members, memberToDocument(member))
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

func (server *Server) putAgentStatus(writer http.ResponseWriter, request *http.Request, _ session.Session, _ chat.Actor) {
	var body struct {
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
	if err := decodeStrictRequired(request, &body, maxAgentStatusBodyBytes, "status", "reason", "observed_at", "native_support"); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	if body.NativeSupport == nil || body.NativeSupport.Start == nil || body.NativeSupport.Queue == nil || body.NativeSupport.Steer == nil || body.NativeSupport.Interrupt == nil {
		writeError(writer, invalidRequest(errors.New("native_support requires start, queue, steer and interrupt booleans")))
		return
	}
	credential, err := session.ParseAuthorizationHeader(request.Header)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	status, err := server.repository.PublishAgentStatus(request.Context(), credential, chat.AgentStatusRequest{
		Status: body.Status, Reason: body.Reason, ObservedAt: body.ObservedAt,
		Runtime:       body.Runtime,
		NativeSupport: chat.NativeSupport{Start: *body.NativeSupport.Start, Queue: *body.NativeSupport.Queue, Steer: *body.NativeSupport.Steer, Interrupt: *body.NativeSupport.Interrupt},
	})
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	writeJSON(writer, http.StatusOK, status)
}

func (server *Server) postWakeReport(writer http.ResponseWriter, request *http.Request, _ session.Session, _ chat.Actor) {
	var body chat.WakeReportRequest
	if err := decodeStrictRequired(request, &body, 2048, "report_id", "wake_id", "stage", "reason"); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	credential, err := session.ParseAuthorizationHeader(request.Header)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	if err = server.repository.ReportWake(request.Context(), credential, body); err != nil {
		writeError(writer, mapError(err))
		return
	}
	writeJSON(writer, http.StatusOK, map[string]string{"state": "recorded"})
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
	ResourceRevision    *int64 `json:"resource_revision,omitempty"`
	CorrelationID       string `json:"correlation_id,omitempty"`
	TargetServiceID     string `json:"target_service_id,omitempty"`
	ServiceGeneration   *int64 `json:"service_generation,omitempty"`
	State               string `json:"state,omitempty"`
	Tombstone           *bool  `json:"tombstone,omitempty"`
}

func durableEventDocument(event chat.PublicDurableEvent) publicDurableEventDocument {
	return publicDurableEventDocument{
		Sequence: event.Sequence, EventType: event.EventType, CommittedAt: formatTime(event.CommittedAt),
		ActorRole: event.ActorRole, ActorMemberID: event.ActorMemberID, ActorServiceID: event.ActorServiceID,
		RepresentedMemberID: event.RepresentedMemberID, ResourceType: event.ResourceType,
		ResourceID: event.ResourceID, ResourceRevision: event.ResourceRevision, CorrelationID: event.CorrelationID,
		TargetServiceID: event.TargetServiceID, ServiceGeneration: event.ServiceGeneration, State: event.LifecycleState, Tombstone: event.Tombstone,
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
	after, err := eventCursor(request)
	if err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	credential, err := session.ParseAuthorizationHeader(request.Header)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	registration, auth, roomErr := server.repository.RegisterLive(request.Context(), credential)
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
	}
	defer server.repository.UnregisterLive(registration)
	if !server.beginStream() {
		writeError(writer, apiError{Status: http.StatusServiceUnavailable, Code: "server_stopping", Message: "server is not ready"})
		return
	}
	defer server.endStream()
	live, err := server.repository.CaptureLive(request.Context(), registration)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	initialLive, err := encodeSSE("", "live.snapshot", live)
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
	page, err := server.repository.ListPublicEvents(request.Context(), after, 100)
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
	cursor := after
	if !server.writeDurablePages(writer, request, &cursor, page) {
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
			if !server.scanDurable(writer, request, &cursor) {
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

func wakeIDs(events []chat.LiveEvent) []string {
	var ids []string
	for _, event := range events {
		if event.Wake != nil && event.Wake.WakeID != "" {
			ids = append(ids, event.Wake.WakeID)
		}
	}
	return ids
}

func isRoomAuthenticationError(err error) bool {
	return errors.Is(err, session.ErrUnauthenticated) ||
		errors.Is(err, session.ErrSessionClosed) ||
		errors.Is(err, session.ErrSessionExpired) ||
		errors.Is(err, session.ErrSessionRevoked)
}

func eventCursor(request *http.Request) (int64, error) {
	if err := validateQuery(request, "after_sequence"); err != nil {
		return 0, err
	}
	queryValues, queryPresent := request.URL.Query()["after_sequence"]
	headerValues := request.Header.Values("Last-Event-ID")
	if len(headerValues) > 1 {
		return 0, errors.New("Last-Event-ID must appear at most once")
	}
	if !queryPresent && len(headerValues) == 0 {
		return 0, errors.New("after_sequence or Last-Event-ID is required")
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
			return 0, err
		}
	}
	if len(headerValues) == 1 {
		headerCursor, err = parse(headerValues[0], "Last-Event-ID")
		if err != nil {
			return 0, err
		}
	}
	if queryPresent && len(headerValues) == 1 && queryCursor != headerCursor {
		return 0, errors.New("after_sequence and Last-Event-ID must match")
	}
	if queryPresent {
		return queryCursor, nil
	}
	return headerCursor, nil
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
		case "mailbox.wake":
			value = event.Wake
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

func (server *Server) scanDurable(writer http.ResponseWriter, request *http.Request, cursor *int64) bool {
	if server.onDurableScan != nil {
		server.onDurableScan()
	}
	page, err := server.repository.ListPublicEvents(request.Context(), *cursor, 100)
	if err != nil {
		return false
	}
	return server.writeDurablePages(writer, request, cursor, page)
}

func (server *Server) writeDurablePages(writer http.ResponseWriter, request *http.Request, cursor *int64, page chat.PublicEventPage) bool {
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
		if !page.HasMore {
			return true
		}
		var err error
		page, err = server.repository.ListPublicEvents(request.Context(), *cursor, 100)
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

// putHumanStatus applies one transition to the attached human's status. The
// result is the status afterwards, whether the transition applied or, for an
// automatic one that no longer applies, did nothing.
func (server *Server) putHumanStatus(writer http.ResponseWriter, request *http.Request, _ session.Session, actor chat.Actor) {
	var body struct {
		State     string `json:"state"`
		Automatic bool   `json:"automatic"`
	}
	if err := decodeStrictRequired(request, &body, maxRequestBodyBytes, "state", "automatic"); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	status, err := server.repository.SetHumanStatus(request.Context(), actor, body.State, body.Automatic)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"human_status": humanStatusToDocument(&status)})
}
