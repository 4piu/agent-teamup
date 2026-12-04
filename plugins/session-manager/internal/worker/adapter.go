package worker

import "github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"

// failureClass names native classifications and host start failure reasons.
type failureClass string

const (
	recoverable             failureClass = "recoverable"
	authRequired            failureClass = "auth_required"
	quotaExhausted          failureClass = "quota_exhausted"
	setupRequired           failureClass = "setup_required"
	conversationUnavailable failureClass = "conversation_unavailable"
	modelUnavailable        failureClass = "model_unavailable"
	modelRefused            failureClass = "model_refused"
	appChanged              failureClass = "app_changed"
	folderMissing           failureClass = "folder_missing"
)

func startFailureClass(class adapter.Class) (failureClass, bool) {
	switch class {
	case adapter.Recoverable:
		return recoverable, true
	case adapter.AuthRequired:
		return authRequired, true
	case adapter.QuotaExhausted:
		return quotaExhausted, true
	case adapter.SetupRequired:
		return setupRequired, true
	case adapter.ConversationUnavailable:
		return conversationUnavailable, true
	case adapter.ModelRefused:
		return modelRefused, true
	default:
		return "", false
	}
}
