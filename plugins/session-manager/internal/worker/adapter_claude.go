package worker

import (
	"errors"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claude"
)

// claudeCapabilityRefusal is applied only after the actor's state decision.
// Compact is unavailable; Stop task uses the native interrupt, not process Stop.
func claudeCapabilityRefusal(kind string) string {
	switch kind {
	case "compact":
		return "Claude Code can't compact a conversation from Teamup."
	}
	return ""
}

// classifyClaude maps only the native observations recorded by D-R24. Error
// prose, including quota/setup words, is never evidence for needs_you.
func classifyClaude(err error) failureClass {
	var native *claude.NativeFailure
	if !errors.As(err, &native) {
		return recoverable
	}
	if native.AuthenticationFailed() {
		return authRequired
	}
	if native.ConversationUnavailable() {
		return conversationUnavailable
	}
	return recoverable
}
