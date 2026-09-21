# Fake Codex MCP connector

This standalone, standard-library-only process exercises the session manager's
binding-scoped MCP proxy. It accepts newline-delimited JSON-RPC on stdin and
offers deterministic successful, mismatched, error, malformed, delayed, and
EOF attachment responses. It imports no Teamup package and performs no network
or provider work.
