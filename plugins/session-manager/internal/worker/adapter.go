package worker

// failureClass is the adapter's R-24 classification. Unknown native errors are
// recoverable. An adapter may return a needs-you class only for recorded proof.
type failureClass string

const (
	recoverable             failureClass = "recoverable"
	authRequired            failureClass = "auth_required"
	quotaExhausted          failureClass = "quota_exhausted"
	setupRequired           failureClass = "setup_required"
	conversationUnavailable failureClass = "conversation_unavailable"
)
