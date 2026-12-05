#!/usr/bin/env bash
# Exit successfully when the current dev release covers the supplied HEAD.
set -o pipefail

release=${1:-}
head=${2:-}
[[ "$release" =~ ^[0-9a-f]{40}$ && "$head" =~ ^[0-9a-f]{40}$ ]] || exit 1
[[ "$(git cat-file -t "$release" 2>/dev/null)" == commit ]] || exit 1
git merge-base --is-ancestor "$release" "$head" || exit 1

# Represent renames as a deletion and an addition to check both paths.
git diff --no-renames --name-only -z "$release" "$head" -- |
  while IFS= read -r -d '' path; do
    case "$path" in
      README.md | docs/* | acceptance/* | conformance/* | plugins/webui/browser-tests/* | *_test.go) ;;
      *) exit 1 ;;
    esac
  done
