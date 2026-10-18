# Measured helper baselines

These files contain version-specific, model-free Linux observations. Each launch used a new disposable `HOME`, `XDG_CONFIG_HOME`, `XDG_DATA_HOME`, and `XDG_CACHE_HOME`; adapter-specific homes were also redirected. Credential-like environment variables were removed. No prompt or session request was sent, no credential was copied, and the exact process group was terminated after the bounded observation.

Observed on 2026-10-18:

- Codex `codex-cli 0.162.1`: `codex app-server` remained alive after 1500 ms. A transient `git fetch` child initialized the empty plugin cache; it was excluded from the idle helper baseline.
- OpenCode `v2.0.32`: `opencode serve --hostname 127.0.0.1 --port 0` remained alive after 1500 ms with no descendants. Its generated password was discarded and is not present here.
- Copilot `1.0.95`: the production ACP command remained alive after 1500 ms. Its native Copilot child and launcher parent are recorded through the shipped normalizer; user home and the exact managed workspace become `<home>` and `<workspace>`.
- Claude `2.1.302`: `claude --version` confirmed the installed version. The production command requires stream input plus a session ID, MCP configuration, and permission flags; starting it without a prompt still crosses the adapter's authenticated interactive launch boundary and can initialize a model session. Because model calls and credential use were not authorized, its idle process shape remains unavailable and no classification baseline is installed.

These observed versions differ from the currently pinned managed versions. Classification therefore remains unavailable for pinned launches until the exact pinned versions are measured model-free.
