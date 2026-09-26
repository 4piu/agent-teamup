#!/usr/bin/env bash

set -euo pipefail

usage() {
  cat <<'EOF'
Usage: scripts/dev.sh [--project PATH] COMMAND [NAME]

Commands:
  bootstrap              Build the development manager/core and install the core.
  build-plugin NAME      Build an installable plugin bundle and print its path.
  install-plugin NAME    Build and install a plugin into the project.
  reference HARNESS ID   Generate a managed-session reference without a binary path.
  teamup ARGS...         Run the development manager for the project.
  clean                  Remove only generated development build artifacts.

NAME is session-manager, webui, or discord-bridge. The project defaults to the
current directory. This helper never installs a user-level executable.
EOF
}

fail() {
  printf 'teamup-dev: %s\n' "$*" >&2
  exit 1
}

script_dir=$(CDPATH= cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
repo_dir=$(CDPATH= cd -- "$script_dir/.." && pwd -P)
build_dir=$repo_dir/build/dev
bin_dir=$build_dir/bin
bundles_dir=$build_dir/bundles
project_arg=.

if [[ ${1:-} == --project ]]; then
  [[ $# -ge 3 && -n $2 ]] || fail '--project requires a directory and command'
  project_arg=$2
  shift 2
fi

command_name=${1:-help}
if [[ $# -gt 0 ]]; then
  shift
fi

check_build_dir() {
  [[ ! -L $repo_dir/build && ! -L $build_dir ]] || fail 'development build path must not be a symlink'
  mkdir -p -- "$build_dir"
}

project_root() {
  (CDPATH= cd -- "$project_arg" && pwd -P) || fail "project directory does not exist: $project_arg"
}

build_manager() {
  check_build_dir
  mkdir -p -- "$bin_dir"
  (cd -- "$repo_dir" && GOWORK=off go build -o "$bin_dir/teamup" ./cmd/teamup)
}

build_core() {
  check_build_dir
  mkdir -p -- "$bin_dir"
  (cd -- "$repo_dir" && GOWORK=off go build -o "$bin_dir/teamup-core" ./cmd/teamup-core)
}

plugin_binary() {
  case "$1" in
    session-manager) printf '%s\n' teamup-session-manager ;;
    webui) printf '%s\n' teamup-webui ;;
    discord-bridge) printf '%s\n' teamup-discord-bridge ;;
    *) fail "unknown plugin '$1' (choose session-manager, webui, or discord-bridge)" ;;
  esac
}

build_plugin() {
  local plugin=$1
  local binary
  binary=$(plugin_binary "$plugin")
  local module_dir=$repo_dir/plugins/$plugin
  local bundle_dir=$bundles_dir/$plugin
  check_build_dir
  mkdir -p -- "$bundles_dir"
  if [[ -e $bundle_dir || -L $bundle_dir ]]; then
    [[ -d $bundle_dir && ! -L $bundle_dir ]] || fail "generated bundle path is not a directory: $bundle_dir"
    rm -r -- "$bundle_dir"
  fi
  mkdir -p -- "$bundle_dir"
  install -m 0644 -- "$module_dir/manifest.json" "$bundle_dir/manifest.json"
  install -m 0644 -- "$module_dir/THIRD_PARTY_NOTICES.txt" "$bundle_dir/THIRD_PARTY_NOTICES.txt"
  if [[ -d $module_dir/config-defaults ]]; then
    cp -R -- "$module_dir/config-defaults" "$bundle_dir/config-defaults"
  fi
  if [[ -e $repo_dir/LICENSE || -L $repo_dir/LICENSE ]]; then
    [[ -f $repo_dir/LICENSE ]] || fail 'repository LICENSE must be a file when present'
    install -m 0644 -- "$repo_dir/LICENSE" "$bundle_dir/LICENSE"
  fi
  if [[ $plugin == webui ]]; then
    (cd -- "$module_dir" && npm ci --ignore-scripts && npm run build) >&2
  fi
  (cd -- "$module_dir" && GOWORK=off go build -o "$bundle_dir/$binary" "./cmd/$binary")
  printf '%s\n' "$bundle_dir"
}

case "$command_name" in
  bootstrap)
    [[ $# -eq 0 ]] || fail 'bootstrap takes no arguments'
    selected_project=$(project_root)
    build_manager
    build_core
    new_project=0
    if [[ ! -e $selected_project/.teamup/project.json ]]; then
      new_project=1
    fi
    (cd -- "$selected_project" && "$bin_dir/teamup" init . >/dev/null && "$bin_dir/teamup" install "$bin_dir/teamup-core" >/dev/null)
    if [[ $new_project == 1 ]]; then
      (cd -- "$selected_project" && "$bin_dir/teamup" server on-demand on >/dev/null)
    fi
    printf 'Development Teamup ready in %s\n' "$selected_project"
    ;;
  build-plugin)
    [[ $# -eq 1 ]] || fail 'build-plugin requires one plugin name'
    build_plugin "$1"
    ;;
  install-plugin)
    [[ $# -eq 1 ]] || fail 'install-plugin requires one plugin name'
    selected_project=$(project_root)
    build_manager
    bundle=$(build_plugin "$1")
    (cd -- "$selected_project" && "$bin_dir/teamup" install "$bundle")
    ;;
  reference)
    [[ $# -eq 2 ]] || fail 'reference requires a harness and native conversation ID'
    selected_project=$(project_root)
    bundle=$(build_plugin session-manager)
    (cd -- "$selected_project" && "$bundle/teamup-session-manager" reference "$@")
    ;;
  teamup)
    [[ $# -gt 0 ]] || fail 'teamup requires a command; try teamup help'
    selected_project=$(project_root)
    build_manager
    (cd -- "$selected_project" && "$bin_dir/teamup" "$@")
    ;;
  clean)
    [[ $# -eq 0 ]] || fail 'clean takes no arguments'
    [[ ! -L $repo_dir/build && ! -L $build_dir ]] || fail 'development build path must not be a symlink'
    if [[ -d $build_dir ]]; then
      rm -r -- "$build_dir"
    fi
    ;;
  help|-h|--help)
    usage
    ;;
  *)
    usage >&2
    fail "unknown command '$command_name'"
    ;;
esac
