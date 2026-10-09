package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/session"
)

const (
	maxDisplayNameBytes = 128
	maxDescriptionBytes = 4 << 10
	maxInstructionBytes = 64 << 10
	maxChannelNameBytes = 128
)

type expectedRevisionRequest struct {
	ExpectedRevision int64 `json:"expected_revision"`
}

type memberUpdateRequest struct {
	ExpectedRevision int64   `json:"expected_revision"`
	DisplayName      *string `json:"display_name,omitempty"`
	Description      *string `json:"description,omitempty"`
}

type profileUpdateRequest struct {
	ExpectedRevision int64  `json:"expected_revision"`
	Profile          string `json:"profile"`
}

func (server *Server) listMembers(writer http.ResponseWriter, request *http.Request, _ session.Session, _ chat.Actor) {
	values, err := server.repository.ListMembers(request.Context())
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	documents := make([]memberDocument, 0, len(values))
	for _, value := range values {
		documents = append(documents, memberToDocument(value))
	}
	writeJSON(writer, http.StatusOK, map[string]any{"members": documents})
}

func (server *Server) getMember(writer http.ResponseWriter, request *http.Request, _ session.Session, _ chat.Actor) {
	value, err := server.repository.GetMember(request.Context(), request.PathValue("member_id"))
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	writeJSON(writer, http.StatusOK, memberToDocument(value))
}

func (server *Server) updateMember(writer http.ResponseWriter, request *http.Request, _ session.Session, actor chat.Actor) {
	var body memberUpdateRequest
	if err := decodeStrict(request, &body); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	if body.ExpectedRevision < 1 || body.DisplayName == nil && body.Description == nil {
		writeError(writer, invalidRequest(errors.New("expected_revision and at least one mutable field are required")))
		return
	}
	current, err := server.repository.GetMember(request.Context(), request.PathValue("member_id"))
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	name, description := current.DisplayName, current.Description
	if body.DisplayName != nil {
		name = *body.DisplayName
	}
	if body.Description != nil {
		description = *body.Description
	}
	if err := validateDisplayMetadata(name, description); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	value, err := server.repository.UpdateMemberMetadata(request.Context(), actor, current.ID, body.ExpectedRevision, name, description)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	writeJSON(writer, http.StatusOK, memberToDocument(value))
}

func (server *Server) dismissMember(writer http.ResponseWriter, request *http.Request, _ session.Session, actor chat.Actor) {
	var body struct {
		ExpectedRevision int64 `json:"expected_revision"`
		Confirm          bool  `json:"confirm"`
		Options          *struct {
			DeleteNativeSession *bool `json:"delete_native_session"`
		} `json:"options"`
		IdempotencyKey string `json:"idempotency_key"`
	}
	if err := decodeStrictRequired(request, &body, maxRequestBodyBytes, "expected_revision", "confirm", "options", "idempotency_key"); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	if body.Options == nil || body.Options.DeleteNativeSession == nil {
		writeError(writer, invalidRequest(errors.New("options.delete_native_session is required")))
		return
	}
	outcome, err := server.repository.DismissMember(request.Context(), actor, chat.DismissRequest{
		MemberID: request.PathValue("member_id"), ExpectedRevision: body.ExpectedRevision, Confirm: body.Confirm,
		DeleteNativeSession: *body.Options.DeleteNativeSession, IdempotencyKey: body.IdempotencyKey,
	})
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	server.onPresenceChanged()
	writeDismissalOutcome(writer, outcome)
}

func (server *Server) leaveRoom(writer http.ResponseWriter, request *http.Request, _ session.Session, actor chat.Actor) {
	var body struct {
		IdempotencyKey string `json:"idempotency_key"`
	}
	if err := decodeStrictRequired(request, &body, maxRequestBodyBytes, "idempotency_key"); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	outcome, err := server.repository.LeaveRoom(request.Context(), actor, body.IdempotencyKey)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	server.onPresenceChanged()
	writeDismissalOutcome(writer, outcome)
}

// writeDismissalOutcome returns the request's recorded response snapshot,
// changing only replayed.
func writeDismissalOutcome(writer http.ResponseWriter, outcome chat.DismissalOutcome) {
	var document map[string]json.RawMessage
	if err := json.Unmarshal(outcome.Response, &document); err != nil {
		writeError(writer, apiError{Status: http.StatusInternalServerError, Code: "internal_error", Message: "an internal server error occurred"})
		return
	}
	document["replayed"], _ = json.Marshal(outcome.Replayed)
	writeJSON(writer, http.StatusOK, document)
}

type dismissalControlDocument struct {
	ControlID  string          `json:"control_id"`
	BindingID  string          `json:"binding_id"`
	Kind       string          `json:"kind"`
	CreatedAt  string          `json:"created_at"`
	ConsumedAt *string         `json:"consumed_at"`
	Result     json.RawMessage `json:"result"`
}

func (server *Server) getDismissal(writer http.ResponseWriter, request *http.Request, _ session.Session, _ chat.Actor) {
	record, err := server.repository.GetDismissal(request.Context(), request.PathValue("member_id"))
	if errors.Is(err, chat.ErrNotDismissed) {
		writeError(writer, apiError{Status: http.StatusNotFound, Code: "not_found", Message: "member has no dismissal",
			Details: map[string]any{"reason": "not_dismissed"}})
		return
	}
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	controls := make([]dismissalControlDocument, 0, len(record.Controls))
	for _, control := range record.Controls {
		document := dismissalControlDocument{ControlID: control.ControlID, BindingID: control.BindingID, Kind: control.Kind,
			CreatedAt: formatTime(control.CreatedAt), Result: control.Result}
		if control.ConsumedAt != nil {
			consumed := formatTime(*control.ConsumedAt)
			document.ConsumedAt = &consumed
		}
		if document.Result == nil {
			document.Result = json.RawMessage("null")
		}
		controls = append(controls, document)
	}
	var options any
	if record.DeleteNativeSession != nil {
		options = map[string]bool{"delete_native_session": *record.DeleteNativeSession}
	}
	writeJSON(writer, http.StatusOK, map[string]any{
		"dismissal_id": record.DismissalID, "member_id": record.MemberID, "kind": record.Kind,
		"created_at": formatTime(record.CreatedAt), "options": options,
		"epoch_before": record.EpochBefore, "epoch_after": record.EpochAfter,
		"delivery_disposition": record.DeliveryDisposition, "notice_disposition": record.NoticeDisposition,
		"cleanup": map[string]any{"state": record.Cleanup, "controls": controls},
	})
}

func (server *Server) detachMember(writer http.ResponseWriter, request *http.Request, _ session.Session, actor chat.Actor) {
	var body expectedRevisionRequest
	if err := decodeStrict(request, &body); err != nil || body.ExpectedRevision < 1 {
		if err == nil {
			err = errors.New("expected_revision must be positive")
		}
		writeError(writer, invalidRequest(err))
		return
	}
	value, err := server.repository.DetachCurrentSession(request.Context(), actor, request.PathValue("member_id"), body.ExpectedRevision)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	server.onPresenceChanged()
	writeJSON(writer, http.StatusOK, memberToDocument(value))
}

func (server *Server) updateProfile(writer http.ResponseWriter, request *http.Request, _ session.Session, actor chat.Actor) {
	var body profileUpdateRequest
	if err := decodeStrict(request, &body); err != nil || body.ExpectedRevision < 1 {
		if err == nil {
			err = errors.New("expected_revision must be positive")
		}
		writeError(writer, invalidRequest(err))
		return
	}
	if body.Profile != string(chat.ProfileWorker) && body.Profile != string(chat.ProfileCoordinator) {
		writeError(writer, invalidRequest(errors.New("profile must be worker or coordinator")))
		return
	}
	value, err := server.repository.SetAgentProfile(request.Context(), actor, request.PathValue("member_id"), body.ExpectedRevision, chat.AgentProfile(body.Profile))
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	writeJSON(writer, http.StatusOK, memberToDocument(value))
}

type channelDocument struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Global      bool   `json:"global"`
	Status      string `json:"status"`
	Revision    int64  `json:"revision"`
	CreatedAt   string `json:"created_at"`
	UpdatedAt   string `json:"updated_at"`
	ArchivedAt  string `json:"archived_at,omitempty"`
}

func channelToDocument(value chat.Channel) channelDocument {
	return channelDocument{ID: value.ID, Name: value.Name, Description: value.Description,
		Global: value.Global, Status: value.Status, Revision: value.Revision,
		CreatedAt: formatTime(value.CreatedAt), UpdatedAt: formatTime(value.UpdatedAt),
		ArchivedAt: formatOptionalTime(value.ArchivedAt)}
}

type channelCreateRequest struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

type channelUpdateRequest struct {
	ExpectedRevision int64   `json:"expected_revision"`
	Name             *string `json:"name,omitempty"`
	Description      *string `json:"description,omitempty"`
}

func (server *Server) listChannels(writer http.ResponseWriter, request *http.Request, _ session.Session, _ chat.Actor) {
	values, err := server.repository.ListChannels(request.Context())
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	documents := make([]channelDocument, 0, len(values))
	for _, value := range values {
		documents = append(documents, channelToDocument(value))
	}
	writeJSON(writer, http.StatusOK, map[string]any{"channels": documents})
}

func (server *Server) createChannel(writer http.ResponseWriter, request *http.Request, _ session.Session, actor chat.Actor) {
	key, err := idempotencyKey(request.Header)
	if err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	var body channelCreateRequest
	if err := decodeStrict(request, &body); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	if err := validateChannelMetadata(body.Name, body.Description); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	value, err := server.repository.CreateChannel(request.Context(), actor, key, body.Name, body.Description)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	status := http.StatusCreated
	if value.Replayed {
		status = http.StatusOK
	}
	writeJSON(writer, status, channelToDocument(value.Channel))
}

func (server *Server) getChannel(writer http.ResponseWriter, request *http.Request, _ session.Session, _ chat.Actor) {
	value, err := server.repository.GetChannel(request.Context(), request.PathValue("channel_id"))
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	writeJSON(writer, http.StatusOK, channelToDocument(value))
}

func (server *Server) updateChannel(writer http.ResponseWriter, request *http.Request, _ session.Session, actor chat.Actor) {
	var body channelUpdateRequest
	if err := decodeStrict(request, &body); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	if body.ExpectedRevision < 1 || body.Name == nil && body.Description == nil {
		writeError(writer, invalidRequest(errors.New("expected_revision and at least one mutable field are required")))
		return
	}
	current, err := server.repository.GetChannel(request.Context(), request.PathValue("channel_id"))
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	name, description := current.Name, current.Description
	if body.Name != nil {
		name = *body.Name
	}
	if body.Description != nil {
		description = *body.Description
	}
	if err := validateChannelMetadata(name, description); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	value, err := server.repository.UpdateChannelMetadata(request.Context(), actor, current.ID, body.ExpectedRevision, name, description)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	writeJSON(writer, http.StatusOK, channelToDocument(value))
}

func (server *Server) archiveChannel(writer http.ResponseWriter, request *http.Request, _ session.Session, actor chat.Actor) {
	var body expectedRevisionRequest
	if err := decodeStrict(request, &body); err != nil || body.ExpectedRevision < 1 {
		if err == nil {
			err = errors.New("expected_revision must be positive")
		}
		writeError(writer, invalidRequest(err))
		return
	}
	value, err := server.repository.ArchiveChannel(request.Context(), actor, request.PathValue("channel_id"), body.ExpectedRevision)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	writeJSON(writer, http.StatusOK, channelToDocument(value))
}

func (server *Server) deleteChannel(writer http.ResponseWriter, request *http.Request, _ session.Session, actor chat.Actor) {
	var body expectedRevisionRequest
	if err := decodeStrict(request, &body); err != nil || body.ExpectedRevision < 1 {
		if err == nil {
			err = errors.New("expected_revision must be positive")
		}
		writeError(writer, invalidRequest(err))
		return
	}
	if err := server.repository.DeleteChannel(request.Context(), actor, request.PathValue("channel_id"), body.ExpectedRevision, server.channelDeleteBarrier); err != nil {
		writeError(writer, mapError(err))
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"deleted": true})
}

type cohortUpdateRequest struct {
	ExpectedRevision int64    `json:"expected_revision"`
	MemberIDs        []string `json:"member_ids"`
}

func (server *Server) getCohort(writer http.ResponseWriter, request *http.Request, _ session.Session, _ chat.Actor) {
	values, err := server.repository.GetChannelCohort(request.Context(), request.PathValue("channel_id"))
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"member_ids": nonNilStrings(values)})
}

func (server *Server) putCohort(writer http.ResponseWriter, request *http.Request, _ session.Session, actor chat.Actor) {
	var body cohortUpdateRequest
	if err := decodeStrict(request, &body); err != nil || body.ExpectedRevision < 1 {
		if err == nil {
			err = errors.New("expected_revision must be positive")
		}
		writeError(writer, invalidRequest(err))
		return
	}
	value, err := server.repository.SetChannelCohort(request.Context(), actor, request.PathValue("channel_id"), body.ExpectedRevision, body.MemberIDs)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"channel": channelToDocument(value.Channel), "member_ids": nonNilStrings(value.MemberIDs)})
}

type instructionUpdateRequest struct {
	ExpectedRevision *int64  `json:"expected_revision"`
	Text             *string `json:"text"`
}

func (server *Server) getInstruction(writer http.ResponseWriter, request *http.Request, _ session.Session, _ chat.Actor) {
	value, err := server.repository.GetInstruction(request.Context(), request.PathValue("channel_id"))
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	writeJSON(writer, http.StatusOK, instructionToDocument(value))
}

func (server *Server) putInstruction(writer http.ResponseWriter, request *http.Request, _ session.Session, actor chat.Actor) {
	var body instructionUpdateRequest
	if err := decodeStrict(request, &body); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	if body.ExpectedRevision == nil || *body.ExpectedRevision < 0 || body.Text == nil ||
		(*body.Text != "" && strings.TrimSpace(*body.Text) == "") || len(*body.Text) > maxInstructionBytes || !utf8.ValidString(*body.Text) {
		writeError(writer, invalidRequest(errors.New("invalid instruction revision or text")))
		return
	}
	value, err := server.repository.UpdateInstruction(request.Context(), actor, request.PathValue("channel_id"), *body.ExpectedRevision, *body.Text)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	writeJSON(writer, http.StatusOK, instructionToDocument(value))
}

func instructionToDocument(value chat.Instruction) instructionDocument {
	return instructionDocument{ChannelID: value.ChannelID, Text: value.Text, Revision: value.Revision,
		AuthorRole: string(value.AuthorRole), AuthorMemberID: value.AuthorMemberID, UpdatedAt: formatTime(value.UpdatedAt)}
}

type contentRequest struct {
	Format string `json:"format"`
	Text   string `json:"text"`
}

type messagePriority string

func (value *messagePriority) UnmarshalJSON(data []byte) error {
	var text string
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return errors.New("priority must be normal or priority")
	}
	if err := json.Unmarshal(data, &text); err != nil {
		return err
	}
	if text != "normal" && text != "priority" {
		return errors.New("priority must be normal or priority")
	}
	*value = messagePriority(text)
	return nil
}

type messageCreateRequest struct {
	ChannelID          string          `json:"channel_id"`
	RecipientMemberIDs []string        `json:"recipient_member_ids"`
	SelectorProvenance json.RawMessage `json:"selector_provenance,omitempty"`
	Priority           messagePriority `json:"priority"`
	Content            contentRequest  `json:"content"`
	ReplyToMessageID   string          `json:"reply_to_message_id,omitempty"`
}

type externalActorRequest struct {
	ExternalSystem   string `json:"external_system"`
	ExternalActorRef string `json:"external_actor_ref"`
}

type bridgeMessageCreateRequest struct {
	ChannelID          string               `json:"channel_id"`
	RecipientMemberIDs []string             `json:"recipient_member_ids"`
	SelectorProvenance json.RawMessage      `json:"selector_provenance,omitempty"`
	Priority           messagePriority      `json:"priority"`
	Content            contentRequest       `json:"content"`
	ReplyToMessageID   string               `json:"reply_to_message_id,omitempty"`
	ExternalActor      externalActorRequest `json:"external_actor"`
}

type bridgeSourceDocument struct {
	Kind             string `json:"kind"`
	ServiceID        string `json:"service_id"`
	PluginID         string `json:"plugin_id"`
	ExternalSystem   string `json:"external_system"`
	ExternalActorRef string `json:"external_actor_ref"`
}

type messageDocument struct {
	ID                 string                `json:"id"`
	AcceptedSequence   int64                 `json:"accepted_sequence"`
	SenderMemberID     string                `json:"sender_member_id"`
	ChannelID          string                `json:"channel_id"`
	RecipientMemberIDs []string              `json:"recipient_member_ids"`
	Content            contentRequest        `json:"content"`
	Priority           string                `json:"priority"`
	ReplyToMessageID   *string               `json:"reply_to_message_id"`
	SelectorProvenance json.RawMessage       `json:"selector_provenance"`
	CreatedAt          string                `json:"created_at"`
	Source             *bridgeSourceDocument `json:"source"`
}

func messageToDocument(value chat.Message) messageDocument {
	return messageDocument{ID: value.ID, AcceptedSequence: value.AcceptedSequence,
		SenderMemberID: value.SenderMemberID, ChannelID: value.ChannelID,
		RecipientMemberIDs: nonNilStrings(value.RecipientIDs),
		Content:            contentRequest{Format: value.ContentFormat, Text: value.ContentText},
		Priority:           value.Priority, ReplyToMessageID: optionalString(value.ReplyToMessageID),
		SelectorProvenance: value.SelectorProvenance,
		CreatedAt:          formatTime(value.CreatedAt), Source: bridgeSourceToDocument(value.Source)}
}

func bridgeSourceToDocument(value *chat.BridgeSource) *bridgeSourceDocument {
	if value == nil {
		return nil
	}
	return &bridgeSourceDocument{Kind: value.Kind, ServiceID: value.ServiceID, PluginID: value.PluginID,
		ExternalSystem: value.ExternalSystem, ExternalActorRef: value.ExternalActorRef}
}

func (server *Server) createMessage(writer http.ResponseWriter, request *http.Request, _ session.Session, actor chat.Actor) {
	key, err := idempotencyKey(request.Header)
	if err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	var body messageCreateRequest
	if err := decodeStrict(request, &body); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	if bytes.Equal(bytes.TrimSpace(body.SelectorProvenance), []byte("null")) {
		body.SelectorProvenance = nil
	}
	result, err := server.repository.SendMessage(request.Context(), actor, chat.SendMessageRequest{
		IdempotencyKey: key, ChannelID: body.ChannelID, RecipientIDs: body.RecipientMemberIDs,
		ContentFormat: body.Content.Format, ContentText: body.Content.Text,
		Priority: string(body.Priority), ReplyToMessageID: body.ReplyToMessageID,
		SelectorProvenance: body.SelectorProvenance,
	})
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	status := http.StatusCreated
	if result.Replayed {
		status = http.StatusOK
	}
	result, err = server.repository.WaitSendMessage(request.Context(), actor, result, server.repository.SendWaitTimeout())
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	writeJSON(writer, status, map[string]any{"message": messageToDocument(result.Message), "recipient_results": recipientResultsToDocuments(result.RecipientResults), "idempotency_replayed": result.Replayed})
}

func (server *Server) createBridgeMessage(writer http.ResponseWriter, request *http.Request) {
	writer.Header().Set("Cache-Control", "no-store")
	if !server.requireReady(writer) {
		return
	}
	if request.URL.RawQuery != "" {
		writeError(writer, invalidRequest(errors.New("query parameters are not accepted by this route")))
		return
	}
	if server.serviceAuthentication == nil {
		writeError(writer, apiError{Status: http.StatusServiceUnavailable, Code: "plugin_unavailable", Message: "service authentication is unavailable"})
		return
	}
	credential, err := session.ParseAuthorizationHeader(request.Header)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	authenticated, err := server.serviceAuthentication.AuthenticateService(request.Context(), credential)
	if err != nil {
		writeError(writer, mapPluginError(err))
		return
	}
	key, err := idempotencyKey(request.Header)
	if err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	var body bridgeMessageCreateRequest
	if err := decodeStrict(request, &body); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	if bytes.Equal(bytes.TrimSpace(body.SelectorProvenance), []byte("null")) {
		body.SelectorProvenance = nil
	}
	result, err := server.repository.SendBridgeMessage(request.Context(), chat.BridgeMessageActor{
		SessionID: authenticated.Session.ID, ServerInstanceID: authenticated.Session.ServerInstanceID,
		ServiceID: authenticated.ServiceID, PluginID: authenticated.PluginID,
		EnablementRevision: authenticated.EnablementRevision,
	}, chat.BridgeSource{ExternalSystem: body.ExternalActor.ExternalSystem,
		ExternalActorRef: body.ExternalActor.ExternalActorRef}, chat.SendMessageRequest{
		IdempotencyKey: key, ChannelID: body.ChannelID, RecipientIDs: body.RecipientMemberIDs,
		ContentFormat: body.Content.Format, ContentText: body.Content.Text, Priority: string(body.Priority),
		ReplyToMessageID: body.ReplyToMessageID, SelectorProvenance: body.SelectorProvenance,
	})
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	setExpiryHeader(writer, authenticated.Session)
	status := http.StatusCreated
	if result.Replayed {
		status = http.StatusOK
	}
	result, err = server.repository.WaitSendMessage(request.Context(), chat.Actor{}, result, server.repository.SendWaitTimeout())
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	writeJSON(writer, status, map[string]any{"message": messageToDocument(result.Message), "recipient_results": recipientResultsToDocuments(result.RecipientResults), "idempotency_replayed": result.Replayed})
}

func (server *Server) getMessage(writer http.ResponseWriter, request *http.Request, _ session.Session, _ chat.Actor) {
	value, err := server.repository.GetMessage(request.Context(), request.PathValue("message_id"))
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	writeJSON(writer, http.StatusOK, messageToDocument(value))
}

func (server *Server) listMessages(writer http.ResponseWriter, request *http.Request, _ session.Session, _ chat.Actor) {
	filter, err := messageFilterFromRequest(request)
	if err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	page, err := server.repository.ListMessages(request.Context(), filter)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	writeMessagePage(writer, page, filter.AtOrBeforeSequence != nil)
}

func (server *Server) listInbox(writer http.ResponseWriter, request *http.Request, snapshot session.Session, _ chat.Actor) {
	memberID := request.PathValue("member_id")
	if snapshot.ActingMemberID == "" || memberID != snapshot.ActingMemberID {
		writeError(writer, mapError(chat.ErrForbidden))
		return
	}
	if err := validateQuery(request, "after_sequence", "at_or_before_sequence", "limit"); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	filter, err := paginationFilter(request)
	if err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	page, err := server.repository.ListInboxPage(request.Context(), memberID, filter)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	writeMessagePage(writer, page, filter.AtOrBeforeSequence != nil)
}

func (server *Server) getInboxCursor(writer http.ResponseWriter, request *http.Request, snapshot session.Session, _ chat.Actor) {
	memberID := request.PathValue("member_id")
	if snapshot.ActingMemberID == "" || memberID != snapshot.ActingMemberID {
		writeError(writer, mapError(chat.ErrForbidden))
		return
	}
	cursor, err := server.repository.GetInboxCursor(request.Context(), memberID)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	writeJSON(writer, http.StatusOK, map[string]int64{"through_sequence": cursor})
}

type cursorUpdateRequest struct {
	ThroughSequence *int64 `json:"through_sequence"`
}

func (server *Server) putInboxCursor(writer http.ResponseWriter, request *http.Request, snapshot session.Session, actor chat.Actor) {
	memberID := request.PathValue("member_id")
	if snapshot.ActingMemberID == "" || memberID != snapshot.ActingMemberID {
		writeError(writer, mapError(chat.ErrForbidden))
		return
	}
	var body cursorUpdateRequest
	if err := decodeStrict(request, &body); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	if body.ThroughSequence == nil || *body.ThroughSequence < 0 {
		writeError(writer, invalidRequest(errors.New("through_sequence is required and cannot be negative")))
		return
	}
	cursor, err := server.repository.AdvanceInboxCursor(request.Context(), actor, *body.ThroughSequence)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	writeJSON(writer, http.StatusOK, map[string]int64{"through_sequence": cursor})
}

func writeMessagePage(writer http.ResponseWriter, page chat.MessagePage, backward bool) {
	values := make([]messageDocument, 0, len(page.Messages))
	for _, value := range page.Messages {
		values = append(values, messageToDocument(value))
	}
	response := map[string]any{"messages": values, "has_more": page.HasMore}
	if backward {
		response["next_at_or_before_sequence"] = page.NextAtOrBeforeSequence
	} else {
		response["next_after_sequence"] = page.NextAfterSequence
	}
	writeJSON(writer, http.StatusOK, response)
}

func messageFilterFromRequest(request *http.Request) (chat.MessageFilter, error) {
	if err := validateQuery(request, "after_sequence", "at_or_before_sequence", "limit", "channel_id", "sender_member_id", "recipient_member_id", "reply_to_message_id", "priority", "created_at_or_after", "created_before"); err != nil {
		return chat.MessageFilter{}, err
	}
	filter, err := paginationFilter(request)
	if err != nil {
		return chat.MessageFilter{}, err
	}
	query := request.URL.Query()
	filter.ChannelID = query.Get("channel_id")
	filter.SenderMemberID = query.Get("sender_member_id")
	filter.RecipientMemberID = query.Get("recipient_member_id")
	filter.ReplyToMessageID = query.Get("reply_to_message_id")
	filter.Priority = query.Get("priority")
	if value := query.Get("created_at_or_after"); value != "" {
		filter.CreatedAtOrAfter, err = time.Parse(time.RFC3339Nano, value)
		if err != nil {
			return chat.MessageFilter{}, errors.New("invalid created_at_or_after")
		}
	}
	if value := query.Get("created_before"); value != "" {
		filter.CreatedBefore, err = time.Parse(time.RFC3339Nano, value)
		if err != nil {
			return chat.MessageFilter{}, errors.New("invalid created_before")
		}
	}
	return filter, nil
}

func validateQuery(request *http.Request, allowed ...string) error {
	accepted := make(map[string]struct{}, len(allowed))
	for _, name := range allowed {
		accepted[name] = struct{}{}
	}
	for name, values := range request.URL.Query() {
		if _, ok := accepted[name]; !ok {
			return fmt.Errorf("unsupported query parameter %q", name)
		}
		if len(values) != 1 {
			return fmt.Errorf("query parameter %q must appear exactly once", name)
		}
	}
	return nil
}

func paginationFilter(request *http.Request) (chat.MessageFilter, error) {
	query := request.URL.Query()
	filter := chat.MessageFilter{}
	var err error
	if values, ok := query["after_sequence"]; ok {
		if len(values) != 1 || values[0] == "" {
			return chat.MessageFilter{}, errors.New("invalid after_sequence")
		}
		filter.AfterSequence, err = strconv.ParseInt(values[0], 10, 64)
		if err != nil || filter.AfterSequence < 0 {
			return chat.MessageFilter{}, errors.New("invalid after_sequence")
		}
		filter.AfterSequenceSet = true
	}
	if values, ok := query["at_or_before_sequence"]; ok {
		if filter.AfterSequenceSet || len(values) != 1 || values[0] == "" {
			return chat.MessageFilter{}, errors.New("history cursors are mutually exclusive and must have one value")
		}
		value, parseErr := strconv.ParseInt(values[0], 10, 64)
		if parseErr != nil || value < 0 {
			return chat.MessageFilter{}, errors.New("invalid at_or_before_sequence")
		}
		filter.AtOrBeforeSequence = &value
	}
	if value := query.Get("limit"); value != "" {
		filter.Limit, err = strconv.Atoi(value)
		if err != nil || filter.Limit < 1 || filter.Limit > 100 {
			return chat.MessageFilter{}, errors.New("invalid limit")
		}
	}
	return filter, nil
}

func idempotencyKey(header http.Header) (string, error) {
	var values []string
	for name, candidates := range header {
		if strings.EqualFold(name, "Idempotency-Key") {
			values = append(values, candidates...)
		}
	}
	if len(values) != 1 || len(values[0]) == 0 || len(values[0]) > 128 {
		return "", errors.New("exactly one Idempotency-Key header is required")
	}
	for _, char := range values[0] {
		if char >= 'A' && char <= 'Z' || char >= 'a' && char <= 'z' ||
			char >= '0' && char <= '9' || strings.ContainsRune("._~-", char) {
			continue
		}
		return "", errors.New("Idempotency-Key contains an invalid character")
	}
	return values[0], nil
}

func validateDisplayMetadata(name, description string) error {
	if strings.TrimSpace(name) == "" || len(name) > maxDisplayNameBytes || !utf8.ValidString(name) ||
		len(description) > maxDescriptionBytes || !utf8.ValidString(description) {
		return errors.New("invalid member display metadata")
	}
	return nil
}

func validateChannelMetadata(name, description string) error {
	if strings.TrimSpace(name) == "" || len(name) > maxChannelNameBytes || !utf8.ValidString(name) ||
		len(description) > maxDescriptionBytes || !utf8.ValidString(description) {
		return errors.New("invalid channel metadata")
	}
	return nil
}
