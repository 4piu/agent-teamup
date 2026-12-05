package antigravity

// HookAddress returns the Unix socket address of a conversation's hook listener.
// An empty address means the endpoint could not be derived.
func HookAddress(euid int, roomID, conversationID string) string {
	address, _ := resolveHookAddress(euid, roomID, conversationID)
	return address
}
