package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/session"
)

type apiError struct {
	Status  int
	Code    string
	Message string
	Details map[string]any
}

func mapPluginError(err error) apiError {
	var limited *plugins.ServiceChangeRateLimited
	if errors.As(err, &limited) {
		return apiError{Status: http.StatusTooManyRequests, Code: "rate_limited", Message: limited.Error(), Details: map[string]any{"retry_after": limited.RetryAfter}}
	}
	var busy *plugins.BusyError
	if errors.As(err, &busy) {
		return apiError{Status: http.StatusConflict, Code: "busy", Message: "another change to this plugin is in progress",
			Details: map[string]any{"transition": busy.Transition}}
	}
	if errors.Is(err, plugins.ErrStopUnconfirmed) {
		return apiError{Status: http.StatusConflict, Code: "stop_unconfirmed",
			Message: "the previous plugin process was not proven stopped, so nothing was started in its place"}
	}
	mapped := mapPluginErrorCause(err)
	if errors.Is(err, plugins.ErrLaunchValidation) {
		// The selected bundle was refused before the running one was touched.
		if mapped.Status >= http.StatusInternalServerError && mapped.Code != "server_stopping" && mapped.Code != "service_unavailable" {
			mapped = apiError{Status: http.StatusConflict, Code: "plugin_unavailable", Message: "the selected plugin bundle is unavailable or invalid"}
		}
		details := map[string]any{"step": "validate"}
		for key, value := range mapped.Details {
			details[key] = value
		}
		mapped.Details = details
	}
	return mapped
}

func mapPluginErrorCause(err error) apiError {
	switch {
	case errors.Is(err, plugins.ErrEnablementNotFound), errors.Is(err, plugins.ErrRegistrationNotFound):
		return apiError{Status: http.StatusNotFound, Code: "not_found", Message: "plugin was not found"}
	case errors.Is(err, plugins.ErrEnablementRevisionConflict):
		return apiError{Status: http.StatusConflict, Code: "revision_conflict", Message: "plugin enablement revision is stale"}
	case errors.Is(err, plugins.ErrWorkHoldReleased):
		return apiError{Status: http.StatusConflict, Code: "hold_released", Message: "work hold was released", Details: map[string]any{}}
	case errors.Is(err, plugins.ErrWorkHoldInvalid):
		return apiError{Status: http.StatusBadRequest, Code: "invalid_request", Message: err.Error()}
	case errors.Is(err, plugins.ErrEnablementForbidden):
		return apiError{Status: http.StatusForbidden, Code: "forbidden", Message: "operation is not authorized"}
	case errors.Is(err, plugins.ErrEnablementDraining):
		return apiError{Status: http.StatusServiceUnavailable, Code: "server_stopping", Message: "server is stopping"}
	case errors.Is(err, plugins.ErrEnablementComponentConflict):
		return apiError{Status: http.StatusConflict, Code: "plugin_incompatible", Message: "plugin is incompatible with its project enablement"}
	case errors.Is(err, plugins.ErrEnablementInvalidRequest):
		return apiError{Status: http.StatusBadRequest, Code: "invalid_request", Message: "invalid plugin enablement request"}
	case errors.Is(err, plugins.ErrInvalidManifest):
		return apiError{Status: http.StatusConflict, Code: "plugin_unavailable", Message: "the current plugin manifest is unavailable or invalid"}
	case errors.Is(err, plugins.ErrProcessAlreadyRunning):
		return apiError{Status: http.StatusConflict, Code: "resource_conflict", Message: "plugin process is already running"}
	case errors.Is(err, plugins.ErrProcessNotRunning):
		return apiError{Status: http.StatusConflict, Code: "resource_conflict", Message: "plugin process is not running"}
	case errors.Is(err, plugins.ErrProcessHostDraining):
		return apiError{Status: http.StatusServiceUnavailable, Code: "server_stopping", Message: "server is stopping"}
	case errors.Is(err, plugins.ErrServicePublicationInvalid):
		return apiError{Status: http.StatusBadRequest, Code: "invalid_request", Message: "invalid service health publication"}
	case errors.Is(err, plugins.ErrServiceChangeInvalid):
		return apiError{Status: http.StatusBadRequest, Code: "invalid_request", Message: err.Error()}
	case errors.Is(err, plugins.ErrServiceChangeFence):
		return apiError{Status: http.StatusForbidden, Code: "service_session_fenced", Message: err.Error()}
	case errors.Is(err, plugins.ErrServiceNotReady):
		return apiError{Status: http.StatusConflict, Code: "service_not_ready", Message: err.Error()}
	case errors.Is(err, plugins.ErrResourceTypeUndeclared):
		return apiError{Status: http.StatusUnprocessableEntity, Code: "undeclared_resource_type", Message: err.Error()}
	case errors.Is(err, plugins.ErrResourceQuotaExceeded):
		return apiError{Status: http.StatusConflict, Code: "resource_quota_exceeded", Message: err.Error()}
	case errors.Is(err, plugins.ErrPublishedReadMissing):
		return apiError{Status: http.StatusUnprocessableEntity, Code: "published_read_missing", Message: err.Error()}
	case errors.Is(err, plugins.ErrServicePublicationFence), errors.Is(err, plugins.ErrServiceSessionFence):
		return apiError{Status: http.StatusUnauthorized, Code: "unauthenticated", Message: "service session is not authenticated"}
	case errors.Is(err, plugins.ErrServiceCommandInvalid):
		return apiError{Status: http.StatusBadRequest, Code: "invalid_request", Message: err.Error()}
	case errors.Is(err, plugins.ErrServiceCommandNotFound):
		return apiError{Status: http.StatusNotFound, Code: "not_found", Message: "service command was not found"}
	case errors.Is(err, plugins.ErrServiceCommandUnavailable), errors.Is(err, plugins.ErrServiceNotEnabled):
		return apiError{Status: http.StatusServiceUnavailable, Code: "service_unavailable", Message: "service operation is unavailable"}
	case errors.Is(err, plugins.ErrServiceCommandForbidden):
		return apiError{Status: http.StatusForbidden, Code: "forbidden", Message: "service command is not authorized"}
	case errors.Is(err, plugins.ErrServiceCommandIdempotencyConflict):
		return apiError{Status: http.StatusConflict, Code: "idempotency_conflict", Message: "idempotency key conflicts with an earlier service command"}
	case errors.Is(err, plugins.ErrServiceCommandStateConflict):
		return apiError{Status: http.StatusConflict, Code: "resource_conflict", Message: "service command state no longer permits the operation"}
	case errors.Is(err, plugins.ErrServiceCommandRevisionConflict):
		return apiError{Status: http.StatusConflict, Code: "stale_revision", Message: err.Error()}
	case errors.Is(err, plugins.ErrServiceCommandResourceLimit):
		return apiError{Status: http.StatusTooManyRequests, Code: "rate_limited", Message: err.Error()}
	default:
		return mapError(err)
	}
}

func invalidRequest(err error) apiError {
	status := http.StatusBadRequest
	code := "invalid_request"
	if errors.Is(err, errBodyTooLarge) {
		status = http.StatusRequestEntityTooLarge
		code = "content_too_large"
	}
	return apiError{Status: status, Code: code, Message: err.Error()}
}

func mapError(err error) apiError {
	var deadline *chat.ReplyDeadlineError
	if errors.As(err, &deadline) {
		return apiError{Status: http.StatusBadRequest, Code: "invalid_reply_deadline", Message: deadline.Error(), Details: map[string]any{"reason": deadline.Reason}}
	}
	switch {
	case errors.Is(err, chat.ErrBackfillPreviewChanged):
		return apiError{Status: http.StatusConflict, Code: "backfill_preview_changed", Message: err.Error()}
	case errors.Is(err, chat.ErrBackfillDigestMismatch):
		return apiError{Status: http.StatusConflict, Code: "backfill_digest_mismatch", Message: err.Error()}
	}
	var closed *chat.QuestionBatchClosedError
	if errors.As(err, &closed) {
		return apiError{Status: http.StatusConflict, Code: "question_batch_closed", Message: err.Error(),
			Details: map[string]any{"state": closed.State, "sequence": closed.Sequence}}
	}
	var tooLarge *chat.ErrMessageTooLarge
	if errors.As(err, &tooLarge) {
		return apiError{Status: http.StatusBadRequest, Code: "invalid_request", Message: err.Error(),
			Details: map[string]any{"setting": tooLarge.Setting, "limit": tooLarge.Limit, "size": tooLarge.Size}}
	}
	switch {
	case errors.Is(err, chat.ErrAttachmentRemoved):
		return apiError{Status: http.StatusGone, Code: "attachment_removed", Message: "the operator removed this attachment"}
	case errors.Is(err, chat.ErrAttachmentFileMissing):
		return apiError{Status: http.StatusNotFound, Code: "attachment_file_missing", Message: "this attachment's file is missing from the project"}
	case errors.Is(err, chat.ErrBindingRetired):
		return apiError{Status: http.StatusConflict, Code: "binding_retired", Message: err.Error()}
	case errors.Is(err, chat.ErrCleanupHoldRequired):
		return apiError{Status: http.StatusConflict, Code: "cleanup_hold_required", Message: err.Error()}
	case errors.Is(err, chat.ErrControlNotConsumed):
		return apiError{Status: http.StatusConflict, Code: "control_not_consumed", Message: err.Error()}
	case errors.Is(err, chat.ErrBindingNotRetired):
		return apiError{Status: http.StatusConflict, Code: "binding_not_retired", Message: err.Error()}
	case errors.Is(err, chat.ErrControlNotRecorded):
		return apiError{Status: http.StatusConflict, Code: "control_not_recorded", Message: err.Error()}
	case errors.Is(err, chat.ErrControlResultConflict):
		return apiError{Status: http.StatusConflict, Code: "control_result_conflict", Message: err.Error()}
	case errors.Is(err, chat.ErrNativeDeletionUnsupported):
		return apiError{Status: http.StatusBadRequest, Code: "native_deletion_unsupported", Message: "native conversation deletion is not supported; remove retains it"}
	case errors.Is(err, chat.ErrServerStopping):
		return apiError{Status: http.StatusServiceUnavailable, Code: "server_stopping", Message: "server is stopping"}
	case errors.Is(err, chat.ErrInvalidEmoji):
		return apiError{Status: http.StatusBadRequest, Code: "invalid_emoji", Message: err.Error()}
	case errors.Is(err, chat.ErrReactionsChanged):
		return apiError{Status: http.StatusConflict, Code: "reactions_changed", Message: "the message's reactions changed; restart the listing from its first page"}
	case errors.Is(err, chat.ErrInvalidRequest):
		return apiError{Status: http.StatusBadRequest, Code: "invalid_request", Message: err.Error()}
	case errors.Is(err, session.ErrInvalidAuthorization), errors.Is(err, session.ErrUnauthenticated),
		errors.Is(err, session.ErrSessionClosed), errors.Is(err, session.ErrSessionExpired),
		errors.Is(err, session.ErrSessionRevoked), errors.Is(err, chat.ErrLiveSessionEnded),
		errors.Is(err, chat.ErrBridgeServiceFence):
		return apiError{Status: http.StatusUnauthorized, Code: "unauthenticated", Message: "session is not authenticated"}
	case errors.Is(err, session.ErrSessionReplaced):
		return apiError{Status: http.StatusUnauthorized, Code: "replaced", Message: "another connection took over this member"}
	case errors.Is(err, chat.ErrForbidden):
		return apiError{Status: http.StatusForbidden, Code: "forbidden", Message: "operation is not authorized"}
	case errors.Is(err, chat.ErrNotFound):
		return apiError{Status: http.StatusNotFound, Code: "not_found", Message: "resource was not found"}
	case errors.Is(err, chat.ErrIdempotencyConflict):
		return apiError{Status: http.StatusConflict, Code: "idempotency_conflict", Message: "idempotency key conflicts with an earlier request"}
	case errors.Is(err, chat.ErrWakeReportConflict):
		return apiError{Status: http.StatusConflict, Code: "wake_report_conflict", Message: err.Error()}
	case errors.Is(err, chat.ErrRecoveryAuthorityConflict):
		return apiError{Status: http.StatusConflict, Code: "recovery_authority_conflict", Message: err.Error()}
	case errors.Is(err, chat.ErrStaleRevision):
		return apiError{Status: http.StatusConflict, Code: "revision_conflict", Message: "resource revision is stale"}
	case errors.Is(err, chat.ErrMemberAlreadyOnline):
		return apiError{Status: http.StatusConflict, Code: "member_already_online", Message: "member already has a current session"}
	case errors.Is(err, chat.ErrNotEnrolled):
		return apiError{Status: http.StatusConflict, Code: "not_enrolled", Message: "this agent conversation has not joined the room"}
	case errors.Is(err, chat.ErrManagedOwned):
		return apiError{Status: http.StatusConflict, Code: "managed_owned", Message: "agent member is under managed control"}
	case errors.Is(err, chat.ErrConfirmationRequired):
		return apiError{Status: http.StatusBadRequest, Code: "confirmation_required", Message: "dismissal requires confirm: true"}
	case errors.Is(err, chat.ErrBindingConflict):
		return apiError{Status: http.StatusConflict, Code: "binding_conflict", Message: "binding conflicts with its registration"}
	case errors.Is(err, chat.ErrBindingNotRegistered):
		return apiError{Status: http.StatusConflict, Code: "binding_not_registered", Message: "binding is not registered"}
	case errors.Is(err, chat.ErrMemberDismissed):
		return apiError{Status: http.StatusConflict, Code: "member_dismissed", Message: "member is dismissed"}
	case errors.Is(err, chat.ErrSessionFence):
		return apiError{Status: http.StatusConflict, Code: "stale_session", Message: "agent session is no longer current"}
	case errors.Is(err, chat.ErrChannelArchived):
		return apiError{Status: http.StatusConflict, Code: "channel_archived", Message: "channel is archived"}
	case errors.Is(err, chat.ErrChannelBusy):
		return apiError{Status: http.StatusConflict, Code: "channel_busy", Message: err.Error()}
	case errors.Is(err, chat.ErrChannelDeleted):
		return apiError{Status: http.StatusConflict, Code: "channel_deleted", Message: "channel was deleted; the original create request cannot be replayed"}
	case errors.Is(err, chat.ErrChannelCleanupPending):
		return apiError{Status: http.StatusServiceUnavailable, Code: "channel_cleanup_pending", Message: "channel data was deleted from the room, but bridge-private cleanup is pending"}
	case errors.Is(err, chat.ErrConflict), errors.Is(err, chat.ErrGlobalChannel):
		return apiError{Status: http.StatusConflict, Code: "resource_conflict", Message: "resource conflicts with current state"}
	case errors.Is(err, chat.ErrCursorBeyondWatermark):
		return apiError{Status: http.StatusBadRequest, Code: "invalid_request", Message: "cursor exceeds the current durable watermark"}
	case errors.Is(err, chat.ErrCursorExpired):
		return apiError{Status: http.StatusGone, Code: "cursor_expired", Message: "cursor is below the retained event floor"}
	case errors.Is(err, chat.ErrRateLimited):
		value := apiError{Status: http.StatusTooManyRequests, Code: "rate_limited", Message: "command rate limit reached"}
		var detail *chat.RateLimitError
		if errors.As(err, &detail) {
			retryMillis := (detail.RetryAfter + time.Millisecond - 1) / time.Millisecond
			value.Details = map[string]any{"scope": detail.Scope, "retry_after_ms": int64(retryMillis)}
		}
		return value
	case errors.Is(err, chat.ErrResourceLimit):
		return apiError{Status: http.StatusTooManyRequests, Code: "rate_limited", Message: err.Error()}
	case errors.Is(err, chat.ErrLiveOverflow):
		return apiError{Status: http.StatusRequestEntityTooLarge, Code: "content_too_large", Message: "live projection buffer exceeds its limit"}
	case errors.Is(err, chat.ErrInvariant):
		return apiError{Status: http.StatusInternalServerError, Code: "internal_error", Message: "an internal server error occurred"}
	default:
		return apiError{Status: http.StatusInsufficientStorage, Code: "storage_unavailable", Message: "durable storage is unavailable"}
	}
}

func writeError(writer http.ResponseWriter, value apiError) {
	if value.Details == nil {
		value.Details = map[string]any{}
	}
	writeJSON(writer, value.Status, map[string]any{"error": map[string]any{
		"code": value.Code, "message": value.Message, "details": value.Details,
	}})
}

func writeReportError(writer http.ResponseWriter, value apiError, report any) {
	if value.Details == nil {
		value.Details = map[string]any{}
	}
	writeJSON(writer, value.Status, map[string]any{
		"error":  map[string]any{"code": value.Code, "message": value.Message, "details": value.Details},
		"report": report,
	})
}

func writeJSON(writer http.ResponseWriter, status int, value any) {
	writer.Header().Set("Content-Type", "application/json")
	writer.WriteHeader(status)
	_ = jsonEncoder(writer, value)
}

var jsonEncoder = func(writer http.ResponseWriter, value any) error {
	return json.NewEncoder(writer).Encode(value)
}
