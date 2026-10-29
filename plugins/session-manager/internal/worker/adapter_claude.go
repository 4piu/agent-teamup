package worker

import (
	"errors"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claude"
)

// claudeCapabilityRefusal is applied only after the actor's state decision.
// R-22/D-R22 deliberately forbid emulating either operation with process Stop.
func claudeCapabilityRefusal(kind string) string {
	switch kind {
	case "compact":
		return "Claude Code can't compact a conversation from Teamup."
	case "stop_task":
		return "Claude Code can't stop a running task from Teamup."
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
