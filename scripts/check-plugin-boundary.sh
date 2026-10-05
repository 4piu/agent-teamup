#!/usr/bin/env bash
# Fail when a first-party plugin module depends on core internal packages,
# including through its tests. Plugins use only the root module's public
# packages. A go list error is itself a failure, never a silent pass.

set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
status=0
for module in plugins/session-manager plugins/discord-bridge plugins/webui; do
	if ! deps="$(cd "$root/$module" && GOWORK=off go list -deps -test ./...)"; then
		echo "$module: go list failed" >&2
		exit 1
	fi
	violations="$(grep -o '^github\.com/4piu/agent-teamup/internal/[^ ]*' <<<"$deps" | sort -u || true)"
	if [[ -n "$violations" ]]; then
		echo "$module imports core internal packages:" >&2
		sed 's/^/  /' <<<"$violations" >&2
		status=1
	fi
done
exit "$status"
