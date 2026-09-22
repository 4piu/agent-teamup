# Fake Codex MCP connector

This standalone, standard-library-only process exercises the session manager's
binding-scoped MCP proxy and real-harness MCP launch paths. It implements the
bounded initialize/list/call subset, and offers deterministic successful,
mismatched, error, malformed, delayed, and EOF attachment responses. An
opt-in exact-native-subject check and private evidence file support live
harness probes. It imports no Teamup package and performs no network or
provider work.
