package plugins

// These exact connector identities are reserved for Teamup's built-in
// session-manager adapters even before that optional plugin is selected.
// Reserving only the ID and native-subject namespace prevents an ordinary
// BYOC attachment from becoming the same member as a later managed worker.
// The protocol version is checked against the enabled manager's manifest at
// admission, not used to broaden this reserved set.
var builtInManagedAdapters = [...]struct {
	adapterID        string
	subjectNamespace string
}{
	{"claude-stream-json", "claude-code-session-v1"},
	{"codex-app-server", "codex-root"},
	{"copilot-acp", "copilot/session-v1"},
	{"opencode-service", "opencode-session-v1"},
}

func isBuiltInManagedAdapter(adapter ManagedAdapter) bool {
	for _, known := range builtInManagedAdapters {
		if adapter.AdapterID == known.adapterID && adapter.SubjectNamespace == known.subjectNamespace {
			return true
		}
	}
	return false
}
