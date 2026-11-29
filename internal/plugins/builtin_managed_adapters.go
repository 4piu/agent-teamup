package plugins

// These exact connector identities are reserved for Teamup's built-in
// session-manager adapters even before that optional plugin is selected.
// Reservation protects the managed connector's authority, not member
// identity: a BYOC connector may use the same native-subject namespace with
// a different adapter ID. The protocol version is checked against the enabled
// manager's manifest at admission, not used to broaden this reserved set.
var builtInManagedAdapters = [...]struct {
	adapterID        string
	subjectNamespace string
}{
	{"claude-stream-json", "claude-code-session-v1"},
	{"codex-app-server", "codex"},
	{"copilot-acp", "copilot"},
	{"opencode-service", "opencode"},
	{"antigravity-acp", "antigravity"},
}

func isBuiltInManagedAdapter(adapter ManagedAdapter) bool {
	for _, known := range builtInManagedAdapters {
		if adapter.AdapterID == known.adapterID && adapter.SubjectNamespace == known.subjectNamespace {
			return true
		}
	}
	return false
}
