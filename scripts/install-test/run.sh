#!/usr/bin/env bash
# Integration tests of scripts/install.sh against a fake release source, with
# real native binaries in release-shaped fixture archives, in disposable homes.
#
#   scripts/install-test/run.sh [WORKDIR]
#
# WORKDIR (default: a new folder under $TMPDIR) holds the built releases, the
# fake source and one disposable HOME per case; it is removed at the end.
# TEAMUP_INSTALL_TEST_SHELLS (default "sh bash-posix dash" where present)
# lists the shells used for the fresh install test.
set -uo pipefail

here=$(CDPATH= cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
repo=$(CDPATH= cd -- "$here/../.." && pwd)
script=$repo/scripts/install.sh
export TEAMUP_RELEASE_ALLOW_TOOLCHAIN_MISMATCH=1

if [[ ${1:-} ]]; then
  work=$1
  mkdir -p -- "$work"
  keep=1
else
  work=$(mktemp -d "${TMPDIR:-/tmp}/teamup-install-test.XXXXXX")
  keep=0
fi
work=$(CDPATH= cd -- "$work" && pwd)
server_pid=
failures=0
checks=0

cleanup() {
  [[ -z $server_pid ]] || kill "$server_pid" 2>/dev/null
  stop_rooms
  [[ $keep == 1 ]] || rm -rf -- "$work"
}
trap cleanup EXIT

stop_rooms() {
  local home
  for home in "$work"/case-*/home; do
    [[ -f ${home%/home}/proj/.teamup/project.json ]] || continue
    [[ -x $home/.local/bin/teamup ]] || continue
    (cd "${home%/home}/proj" 2>/dev/null && HOME=$home PATH=$work/bin "$home/.local/bin/teamup" stop >/dev/null 2>&1)
  done
}

ok() { checks=$((checks + 1)); }
bad() { checks=$((checks + 1)); failures=$((failures + 1)); printf 'FAIL %s: %s\n' "$case_name" "$*"; }
expect() { # DESCRIPTION CMD...
  local what=$1
  shift
  if "$@" >/dev/null 2>&1; then ok; else bad "$what"; fi
}
has_line() { grep -qxF -- "$1" "$out"; }
expect_line() { if has_line "$1"; then ok; else bad "missing line: $1"; sed 's/^/    | /' "$out"; fi; }
expect_no_line() { if has_line "$1"; then bad "unexpected line: $1"; else ok; fi; }
expect_rc() { if [[ $rc == "$1" ]]; then ok; else bad "exit $rc, wanted $1"; sed 's/^/    | /' "$out"; fi; }

# --- tools on PATH: only what the script and teamup need, no coding tools ----
mkdir -p "$work/bin"
for tool in sh bash dash gzip cat awk grep sed tr tail head mkdir mktemp uname cp chmod mv rm curl wget tar sha256sum shasum \
  ls env sleep dirname basename sort wc date id git setsid sync ln mkfifo ps kill test true false printf readlink tee find xargs stat hostname uniq cut touch stty; do
  path=$(command -v "$tool" 2>/dev/null) && [[ $path == /* ]] && ln -sf "$path" "$work/bin/$tool"
done

# --- the fake source: TLS certificate and releases built by the build scripts --
openssl req -x509 -newkey rsa:2048 -nodes -keyout "$work/key.pem" -out "$work/cert.pem" -days 2 \
  -subj /CN=localhost -addext subjectAltName=IP:127.0.0.1 >/dev/null 2>&1 || { echo "cannot make a certificate"; exit 1; }

platform=$(go env GOHOSTOS)_$(go env GOHOSTARCH)
printf '%s\n' "$platform" >"$work/platforms.txt"
export TEAMUP_RELEASE_PLATFORMS_FILE="$work/platforms.txt"
commit=$(git -C "$repo" rev-parse HEAD)
epoch=$(git -C "$repo" log -1 --format=%ct)
build() { # VERSION
  python3 -I "$here/build_fixture_release.py" "$repo" "$1" "$commit" "$epoch" \
    "$platform" "$work/r-$1" >"$work/build-$1.log" 2>&1 || { cat "$work/build-$1.log"; exit 1; }
}
stable1=0.1.0
stable2=0.1.1
dev=0.1.1-dev.202612050600
for v in "$stable1" "$stable2" "$dev"; do build "$v"; done

state=$work/state.json
set_releases() { # JSON
  printf '%s' "$1" >"$state.new" && mv "$state.new" "$state"
}
rel() { # TAG PRERELEASE VERSION [EXTRA JSON FIELDS]
  printf '{"tag":"%s","prerelease":%s,"dir":"%s"%s}' "$1" "$2" "$work/r-$3" "${4:+,$4}"
}
only_stable() { set_releases "[$(rel v$stable1 false $stable1)]"; }
with_dev() { set_releases "[$(rel dev true $dev),$(rel v$stable1 false $stable1)]"; }
with_newer() { set_releases "[$(rel dev true $dev),$(rel v$stable2 false $stable2),$(rel v$stable1 false $stable1)]"; }

only_stable
python3 -I "$here/fake_release_source.py" "$state" "$work/cert.pem" "$work/key.pem" "$work/port" &
server_pid=$!
for _ in $(seq 100); do [[ -s $work/port ]] && break; sleep 0.1; done
[[ -s $work/port ]] || { echo "the fake release source didn't start"; exit 1; }
export TEAMUP_RELEASE_API_BASE=https://127.0.0.1:$(cat "$work/port")/releases

# --- one disposable home per case ----------------------------------------------
new_case() { # NAME
  case_name=$1
  home=$work/case-$1/home
  proj=$work/case-$1/proj
  out=$work/case-$1/out
  case $platform in
    darwin_*) config=$home/Library/Application\ Support ;;
    *) config=$home/.config ;;
  esac
  rm -rf "$work/case-$1"
  mkdir -p "$home" "$work/case-$1/tmp"
}
# Pipe the script into the shell, as the one-liner does. Even a broken
# no-directory arm can only set up its own disposable project folder.
py=$(command -v python3)
mode=plain
dialogue=()
run_child() {
  local runner=(env -i HOME="$home" PATH="${test_path:-$work/bin}" TMPDIR="$work/case-$case_name/tmp"
    SSL_CERT_FILE="$work/cert.pem" CURL_CA_BUNDLE="$work/cert.pem" GODEBUG=x509sslcertoverrideplatform=1
    TEAMUP_RELEASE_API_BASE="$TEAMUP_RELEASE_API_BASE" TERM=dumb NO_COLOR=1)
  case $mode in
    tty)
      if [[ ${dialogue[0]+set} ]]; then
        (cd "$proj" && "${runner[@]}" "$py" -I "$here/pty_run.py" "${dialogue[@]}" -- "$@") >"$out" 2>&1
      else
        (cd "$proj" && "${runner[@]}" "$py" -I "$here/pty_run.py" -- "$@") >"$out" 2>&1
      fi
      ;;
    plain) (cd "${install_cwd:-$home}" && "${runner[@]}" "$py" -I -c 'import subprocess, sys; sys.exit(subprocess.run(sys.argv[1:], start_new_session=True).returncode)' "$@") >"$out" 2>&1 </dev/null ;;
  esac
  rc=$?
  tr -d '\r' <"$out" >"$out.clean" && mv "$out.clean" "$out"
}
run_install() {
  local shell_cmd=$1
  shift
  local inner='cat "$1" | '"$shell_cmd"' -s -- "${@:2}"'
  run_child bash -c "$inner" bash "$script" "$@"
}
teamup() { (cd "$proj" && env -i HOME="$home" PATH="$work/bin" TEAMUP_RELEASE_API_BASE="$TEAMUP_RELEASE_API_BASE" SSL_CERT_FILE="$work/cert.pem" GODEBUG=x509sslcertoverrideplatform=1 "$home/.local/bin/teamup" "$@"); }
toolchain() { # PYTHON-EXPRESSION over the project's toolchain.json document d
  python3 -I -c 'import json,sys; d=json.load(open(sys.argv[1])); print(eval(sys.argv[2]))' "$proj/.teamup/toolchain.json" "$1"
}
no_temp_left() { [[ -z $(ls -A "$work/case-$case_name/tmp") ]]; }
launcher_version() { teamup version --json | python3 -I -c 'import json,sys; print(json.load(sys.stdin)["manager"]["version"])'; }

start_question='Start the room now? [Y/n]'
not_asked() { expect "no start question: $2" bash -c '! grep -qF "$2" "$1"' _ "$1" "$start_question"; }

# The Agent manager reads Enabled · Running within a few seconds of the room starting.
agent_manager_running() {
  local _ status
  # The room may have gone idle since setup left it running; a start brings it
  # back with what setup turned on, and reading the state never starts it.
  teamup start >/dev/null 2>&1
  for _ in $(seq 60); do
    status=$(teamup plugin status 2>/dev/null)
    [[ $status =~ (^|$'\n')teamup\.session-manager[[:space:]]+Enabled\ ·\ Running ]] && return 0
    sleep 0.5
  done
  return 1
}

shells=${TEAMUP_INSTALL_TEST_SHELLS:-}
if [[ -z $shells ]]; then
  shells="sh bash-posix"
  command -v dash >/dev/null && shells="$shells dash"
fi
shell_words() { case $1 in bash-posix) echo 'bash --posix' ;; *) echo "$1" ;; esac; }

# POSIX. shellcheck runs when installed (SHELLCHECK overrides its path); the fresh install runs under each shell below.
new_case a5-shellcheck
sc=${SHELLCHECK:-$(command -v shellcheck || true)}
if [[ -n $sc ]]; then
  expect "shellcheck -s sh passes" "$sc" -s sh "$script"
else
  printf 'SKIP shellcheck: not installed\n'
fi
expect "bash --posix parses the script" bash --posix -n "$script"
if command -v dash >/dev/null; then expect "dash parses the script" dash -n "$script"; else printf 'SKIP dash: not installed\n'; fi

# Every release carries install.sh, listed in SHA256SUMS
new_case a7-published
expect "install.sh is an asset" test -f "$work/r-$stable1/install.sh"
expect "install.sh is the repository script" cmp "$work/r-$stable1/install.sh" "$script"
expect "install.sh is listed in SHA256SUMS" grep -q "^$(sha256sum "$script" | cut -d' ' -f1)  install.sh$" "$work/r-$stable1/SHA256SUMS"

# Fresh install with the defaults, under every shell
for sh_name in $shells; do
  new_case "a1-$sh_name"
  mode=plain
  run_install "$(shell_words "$sh_name")" --yes --dir "$proj"
  expect_rc 0
  expect_line "√ Download teamup $stable1"
  expect_line "√ Install the teamup command"
  expect_line "√ Install Web UI"
  expect_line "√ Install Agent manager"
  expect_line "Teamup $stable1 is ready in $proj."
  expect "room line includes a way to open the page" grep -Eq "^Room running\. Open it (at http://127\.0\.0\.1:[0-9]+/|with: teamup open)$" "$out"
  expect_line "√ Set up this folder"
  expect_line "√ Install Teamup"
  expect_no_line "– Set up this folder (already done)"
  expect_no_line "– Install Teamup (already done)"
  expect "setup step printed once" test "$(grep -xcF '√ Set up this folder' "$out")" = 1
  expect "launcher is mode 0755" "$py" -I -c 'import os, stat, sys; sys.exit(stat.S_IMODE(os.stat(sys.argv[1]).st_mode) != 0o755)' "$home/.local/bin/teamup"
  expect "launcher version" test "$(launcher_version)" = "$stable1"
  expect "stable channel recorded" test "$(teamup channel)" = stable
  expect "project pin has no channel" test "$(toolchain '"channel" not in d')" = True
  expect "core at the stable version" test "$(toolchain 'd["core"]["version"]')" = "$stable1"
  expect "Web UI at the stable version" test "$(toolchain 'd["plugins"]["teamup.webui"]["version"]')" = "$stable1"
  expect "Agent manager at the stable version" test "$(toolchain 'd["plugins"]["teamup.session-manager"]["version"]')" = "$stable1"
  expect "Agent manager is on and running after the installer" agent_manager_running
  not_asked "$out" "off a terminal the room starts without asking"
  grep -q 'export PATH=' "$out" && ok || bad "no PATH line although ~/.local/bin isn't on PATH"
  expect "temporary folder removed" no_temp_left
  expect "nothing outside the home, the project and the temp folder" test -z "$(find "$work/case-$case_name" -maxdepth 1 -mindepth 1 -not -name home -not -name proj -not -name tmp -not -name out)"
  expect "the release source isn't printed" bash -c '! grep -q 127.0.0.1 "$1"' _ "$out"
  stop_rooms
done

# Only the Agent manager chosen, in a new folder: it is on and running, the Web UI isn't installed
new_case a1-agents-only
mode=plain
run_install sh --plugins agents --yes --dir "$proj"
expect_rc 0
expect_line "√ Install Agent manager"
expect_no_line "√ Install Web UI"
expect "Agent manager is on and running" agent_manager_running
expect "Web UI not installed" test "$(toolchain '"teamup.webui" in d["plugins"]')" = False
stop_rooms

# A second setup on a finished folder leaves the Agent manager on
new_case a1-setup-again
mode=plain
run_install sh --yes --dir "$proj"
expect_rc 0
expect "Agent manager is on and running" agent_manager_running
teamup setup --yes >"$out" 2>&1
rc=$?
expect_rc 0
expect "Agent manager still on and running" agent_manager_running
stop_rooms

# Options and questions
new_case a2-dev-webui
with_dev
run_install sh --channel dev --plugins webui --yes --dir "$proj"
expect_rc 0
expect_line "√ Download teamup $dev"
expect_line "√ Install Web UI"
expect_no_line "√ Install Agent manager"
expect "dev channel recorded" test "$(teamup channel)" = dev
expect "core at the dev version" test "$(toolchain 'd["core"]["version"]')" = "$dev"
expect "Web UI at the dev version" test "$(toolchain 'd["plugins"]["teamup.webui"]["version"]')" = "$dev"
expect "no Agent manager" test "$(toolchain '"teamup.session-manager" in d["plugins"]')" = False
stop_rooms
only_stable

# Setup asks its choices in one checklist; keys are sent when its help line shows.
checklist_title='Choose what to set up:'
checklist_help='↑↓ move · Space select · Enter confirm'
webui_row='Web UI (the page you use in a browser)'
agents_row='Agent manager (starts and runs agents for you)'
channel_question='Channel: stable or dev? [stable]'
setup_question() { printf 'Set up Teamup in %s? [y/N]' "$proj"; }
installed_line() { printf 'Teamup %s is installed. To use it in a project, run teamup in its folder.' "$stable1"; }
expect_order() {
  expect "output in order: $*" "$py" -I -c '
import sys
text = open(sys.argv[1]).read()
for marker in sys.argv[2:]:
    index = text.find(marker)
    if index < 0:
        sys.exit(1)
    text = text[index + len(marker):]
' "$out" "$@"
}
expect_untouched_project() {
  expect "project folder remains empty" test -z "$(ls -A "$proj")"
  expect_line "$(installed_line)"
  expect "launcher was installed" test -x "$home/.local/bin/teamup"
}

new_case installer-declines-folder
mkdir -p "$proj"
mode=tty
dialogue=("$(setup_question)" "")
run_install sh --channel stable
expect_rc 0
expect_order "$(setup_question)" "$(installed_line)"
expect_untouched_project

new_case installer-accepts-folder
mkdir -p "$proj"
with_dev
dialogue=("$channel_question" stable "$(setup_question)" y
  "$checklist_help" key:j "$checklist_help" "key: " "$checklist_help" $'key:\r' "$start_question" "")
run_install sh
expect_rc 0
expect_order "$channel_question" "$(setup_question)" "$checklist_title" "[x] $webui_row" "[x] $agents_row" \
  "√ $webui_row" "– $agents_row (not chosen)" "√ Set up this folder" "√ Install Teamup" "√ Install Web UI" "– Install Agent manager (skipped)" \
  "– Connect coding tools (skipped)" "$start_question" "√ Start the room" "Room running. Open it" "Teamup $stable1 is ready in $proj."
expect_no_line "√ Install Agent manager"
expect "stable chosen by the answer" test "$(teamup channel)" = stable
expect "Web UI installed" test "$(toolchain 'd["plugins"]["teamup.webui"]["version"]')" = "$stable1"
expect "Agent manager declined" test "$(toolchain '"teamup.session-manager" in d["plugins"]')" = False
stop_rooms

new_case installer-explicit-folder
mkdir -p "$proj"
dialogue=("$channel_question" dev "$checklist_help" $'key:\r' "$start_question" "")
run_install sh --dir "$proj"
expect_rc 0
expect_order "$channel_question" "$checklist_title" "[x] $webui_row" "[x] $agents_row" "√ $webui_row" "√ $agents_row"
expect_line "√ Download teamup $dev"
expect_line "√ Install Web UI"
expect_line "√ Install Agent manager"
expect "no folder question with --dir" bash -c '! grep -qF "$2" "$1"' _ "$out" "$(setup_question)"
expect "dev chosen by the answer" test "$(teamup channel)" = dev
stop_rooms
mode=plain
only_stable

new_case installer-off-terminal
mkdir -p "$proj"
install_cwd=$proj run_install sh
expect_rc 0
expect_untouched_project
expect "asked nothing off a terminal" bash -c '! grep -qF "?" "$1"' _ "$out"

new_case installer-yes-without-folder
mkdir -p "$proj"
mode=tty
dialogue=()
run_install sh --yes
expect_rc 0
expect_untouched_project
expect "asked nothing with --yes" bash -c '! grep -qF "?" "$1"' _ "$out"
mode=plain

new_case installer-off-terminal-explicit-folder
run_install sh --dir "$proj"
expect_rc 0
expect_line "√ Install Web UI"
expect_line "√ Install Agent manager"
expect "asked nothing" bash -c '! grep -qF "?" "$1"' _ "$out"
stop_rooms

# Selecting an unbound child sets it up independently of its ancestor.
new_case installer-unbound-child
with_dev
run_install sh --channel stable --plugins none --yes --dir "$proj"
expect_rc 0
expect "ancestor pinned to stable" test "$(toolchain 'd["core"]["version"]')" = "$stable1"
expect "stop the ancestor before the child install" teamup stop

ancestor=$proj
cp "$ancestor/.teamup/project.json" "$work/case-$case_name/ancestor-project.json"
cp "$ancestor/.teamup/toolchain.json" "$work/case-$case_name/ancestor-toolchain.json"

proj=$ancestor/child
mkdir -p "$proj"
expect "child starts unbound" test ! -e "$proj/.teamup"
run_install sh --channel dev --plugins none --yes --dir "$proj"
expect_rc 0
expect_line "√ Set up this folder"
expect_line "√ Start the room"
expect "child has its own project" test -f "$proj/.teamup/project.json"
if [[ -f $proj/.teamup/toolchain.json ]]; then
  expect "child pins the requested dev core" test "$(teamup channel) $(toolchain 'd["core"]["version"]')" = "dev $dev"
else
  bad "child pins the requested dev core: no child toolchain record"
fi
expect "ancestor project record is unchanged" cmp "$work/case-$case_name/ancestor-project.json" "$ancestor/.teamup/project.json"
expect "ancestor toolchain pin is unchanged" cmp "$work/case-$case_name/ancestor-toolchain.json" "$ancestor/.teamup/toolchain.json"
if [[ -f $proj/.teamup/project.json ]]; then
  expect "stop the child room after the install" teamup stop
fi
only_stable

# Retry setup after the release source left a binding without a core pin.
new_case installer-retries-unpinned-folder
set_releases "[$(rel v$stable1 false $stable1 '"drop_prefix":["teamup-core_"]')]"
run_install sh --channel stable --plugins none --yes --dir "$proj"
expect_rc 1
expect "first setup failed at the core install" grep -q '^× Install Teamup:' "$out"
expect "first setup left a project binding" test -f "$proj/.teamup/project.json"
expect "first setup left no core pin" test ! -e "$proj/.teamup/toolchain.json"
cp "$out" "$work/case-$case_name/first-setup.out"
cp "$proj/.teamup/project.json" "$work/case-$case_name/project-before-retry.json"

only_stable
mode=tty
dialogue=("$(setup_question)" y "$start_question" "")
run_install sh --channel stable --plugins none
expect_rc 0
expect_order "$(setup_question)" "– Set up this folder (already done)" \
  "√ Install Teamup" "$start_question" "√ Start the room" "Teamup $stable1 is ready in $proj."
expect "retry did not offer an update" bash -c '! grep -qF "$2" "$1"' _ "$out" "Update Teamup in $proj and restart it? [y/N]"
expect "retry kept the original project binding" cmp "$work/case-$case_name/project-before-retry.json" "$proj/.teamup/project.json"
expect "retry recorded a core pin" test -f "$proj/.teamup/toolchain.json"
mode=plain
stop_rooms

# Run the released launcher itself, with no arguments and a real terminal.
new_case launcher-declines-folder
mkdir -p "$proj" "$home/.local/bin"
tar -xzf "$work/r-$stable1/teamup_${stable1}_${platform}.tar.gz" -C "$home/.local/bin" teamup
mode=tty
dialogue=("$(setup_question)" "")
run_child "$home/.local/bin/teamup"
expect_rc 0
expect_order "$(setup_question)" "Nothing changed. Run teamup here when you want to set it up."
expect "declining leaves no .teamup" test ! -e "$proj/.teamup"

new_case launcher-accepts-folder
mkdir -p "$proj" "$home/.local/bin"
cp "$work/case-launcher-declines-folder/home/.local/bin/teamup" "$home/.local/bin/teamup"
# A discoverable app exercises the connect question. Declining it means the
# test needs no app process, account, or connector configuration.
app_path=$work/case-$case_name/bin
mkdir -p "$app_path"
printf '#!/bin/sh\nexit 0\n' >"$app_path/codex"
chmod 755 "$app_path/codex"
dialogue=("$(setup_question)" y
  "$checklist_help" "key: " "$checklist_help" key:j "$checklist_help" "key: " "$checklist_help" key:j
  "$checklist_help" "key: " "$checklist_help" $'key:\r' "$start_question" "" "Stop the room" key:q)
test_path=$app_path:$work/bin run_child "$home/.local/bin/teamup"
expect_rc 0
expect_order "$(setup_question)" "$checklist_title" "[x] $webui_row" "[x] $agents_row" "[x] Connect Codex" \
  "– $webui_row (not chosen)" "– $agents_row (not chosen)" "– Connect Codex (not chosen)" \
  "√ Set up this folder" "√ Install Teamup" "– Install Web UI (skipped)" "– Install Agent manager (skipped)" \
  "– Connect coding tools (skipped)" "$start_question" "√ Start the room" "Room running." "Stop the room"
for line in "√ Set up this folder" "√ Install Teamup" "– Install Web UI (skipped)" \
  "– Install Agent manager (skipped)" "– Connect coding tools (skipped)" "√ Start the room" "Room running."; do
  expect_line "$line"
done
expect "core installed from the release source" test "$(toolchain 'd["core"]["version"]')" = "$stable1"
stop_rooms
mode=plain

# Setup in a folder other users can write to, answered through the checklist,
# with the terminal's settings compared before and after.
stty_wrapper='stty -g >"$1/stty-before"; "${@:2}"; status=$?; stty -g >"$1/stty-after"; exit $status'
expect_mode_775() { # the folder's mode, read with Python so it is the same on every platform
  expect "$1 has mode 0775" "$py" -I -c 'import os, stat, sys; sys.exit(stat.S_IMODE(os.stat(sys.argv[1]).st_mode) != 0o775)' "$2"
}
stat_mode() { "$py" -I -c 'import os, stat, sys; print(format(stat.S_IMODE(os.stat(sys.argv[1]).st_mode), "o"))' "$1"; }
expect_terminal_restored() {
  expect "terminal settings restored" bash -c '[[ -s $1/stty-before ]] && cmp -s "$1/stty-before" "$1/stty-after"' _ "$work/case-$case_name"
}

new_case installer-shared-folder
mkdir -p "$proj"
chmod 775 "$proj" "$work/case-$case_name"
expect_mode_775 "project folder" "$proj"
expect_mode_775 "its parent" "$work/case-$case_name"
dialogue=("$channel_question" stable "$(setup_question)" y
  "$checklist_help" key:j "$checklist_help" "key: " "$checklist_help" $'key:\r' "$start_question" "")
mode=tty
run_child bash -c "$stty_wrapper" bash "$work/case-$case_name" bash -c 'cat "$1" | sh -s -- "${@:2}"' bash "$script"
expect_rc 0
expect_order "$(setup_question)" "$checklist_title" "√ $webui_row" "– $agents_row (not chosen)" \
  "√ Install Web UI" "– Install Agent manager (skipped)" "$start_question" "√ Start the room" "Room running."
expect "Web UI installed in the shared folder" test "$(toolchain 'd["plugins"]["teamup.webui"]["version"]')" = "$stable1"
expect "Agent manager not chosen" test "$(toolchain '"teamup.session-manager" in d["plugins"]')" = False
expect_mode_775 "project folder after setup" "$proj"
expect_terminal_restored
stop_rooms
mode=plain

new_case launcher-shared-folder
mkdir -p "$proj" "$home/.local/bin"
chmod 775 "$proj" "$work/case-$case_name"
expect_mode_775 "project folder" "$proj"
expect_mode_775 "its parent" "$work/case-$case_name"
tar -xzf "$work/r-$stable1/teamup_${stable1}_${platform}.tar.gz" -C "$home/.local/bin" teamup
app_path=$work/case-$case_name/bin
mkdir -p "$app_path"
printf '#!/bin/sh\nexit 0\n' >"$app_path/codex"
chmod 755 "$app_path/codex"
mode=tty
dialogue=("$(setup_question)" y "$checklist_help" key:j "$checklist_help" key:j "$checklist_help" "key: " "$checklist_help" $'key:\r' "$start_question" "" "Stop the room" key:q)
test_path=$app_path:$work/bin run_child bash -c "$stty_wrapper" bash "$work/case-$case_name" "$home/.local/bin/teamup"
expect_rc 0
expect_order "$(setup_question)" "$checklist_title" "√ $webui_row" "√ $agents_row" "– Connect Codex (not chosen)" \
  "√ Install Web UI" "√ Install Agent manager" "– Connect coding tools (skipped)" "$start_question" "√ Start the room" "Room running."
expect "Web UI installed in the shared folder" test "$(toolchain 'd["plugins"]["teamup.webui"]["version"]')" = "$stable1"
expect "unchosen app has no connector config in the project" test ! -e "$proj/.codex/config.toml" -a ! -e "$proj/.codex/hooks.json"
expect_terminal_restored
stop_rooms
mode=plain

# A person who opens up their own state folder (chmod -R go+rX .teamup) keeps
# the plugins they installed before: after a restart the Web UI page answers and
# the diagnostics run, and nothing refuses for a folder's mode or owner.
new_case launcher-opened-state-folder
mkdir -p "$proj" "$home/.local/bin"
chmod 775 "$proj" "$work/case-$case_name"
tar -xzf "$work/r-$stable1/teamup_${stable1}_${platform}.tar.gz" -C "$home/.local/bin" teamup
mode=tty
dialogue=("$(setup_question)" y "$checklist_help" $'key:\r' "$start_question" "" "Stop the room" key:q)
run_child "$home/.local/bin/teamup"
expect_rc 0
expect_order "$(setup_question)" "$checklist_title" "√ Install Web UI" "√ Install Agent manager" "$start_question" "√ Start the room" "Room running."
mode=plain
expect "Web UI installed before the chmod" test "$(toolchain 'd["plugins"]["teamup.webui"]["version"]')" = "$stable1"
expect "state folder opened up" chmod -R go+rX "$proj/.teamup"
expect "state folder is now group- and world-readable" test "$(stat_mode "$proj/.teamup")" = 755 -a "$(stat_mode "$proj/.teamup/project.json")" = 644
expect "stop the room" teamup stop
expect "start the room again" teamup start
expect "start the web page server again" teamup web start
expect "web page server answers after the restart" bash -c 'for _ in $(seq 40); do url=$(cd "$1" && env -i HOME="$2" PATH="$3" "$2/.local/bin/teamup" web status 2>/dev/null | sed -n "s/^Address: //p"); [[ -n $url ]] && curl -fsS -o /dev/null "$url" && exit 0; sleep 0.5; done; exit 1' _ "$proj" "$home" "$work/bin"
if teamup check >"$out.check" 2>&1; then ok; else bad "teamup check exited non-zero"; sed 's/^/    | /' "$out.check"; fi
expect "diagnostics make no mode or owner complaint" bash -c '! grep -Eqi "unsafe|group-writable|world-writable|owned by" "$1"' _ "$out.check"
stop_rooms

# Declining or not answering the start question sets the folder up and starts nothing.
for answer in n 'key:'$'\x04'; do
  case $answer in n) tag=n ;; *) tag=end-of-input ;; esac
  new_case launcher-start-declined-$tag
  mkdir -p "$proj" "$home/.local/bin"
  tar -xzf "$work/r-$stable1/teamup_${stable1}_${platform}.tar.gz" -C "$home/.local/bin" teamup
  mode=tty
  dialogue=("$(setup_question)" y "$checklist_help" $'key:\r' "$start_question" "$answer")
  run_child "$home/.local/bin/teamup"
  expect_rc 0
  expect_order "$(setup_question)" "$checklist_title" "√ Install Teamup" "√ Install Agent manager" "$start_question" \
    "– Start the room (not chosen)" "Teamup is set up. Start the room with: teamup start"
  expect_no_line "Room running."
  expect "no menu opened" bash -c '! grep -qF "Stop the room" "$1"' _ "$out"
  expect "a core is pinned" test -f "$proj/.teamup/toolchain.json"
  if teamup status 2>&1 | grep -q "State: running"; then bad "the room is running although the start was declined"; else ok; fi
  mode=plain
  teamup start >/dev/null 2>&1
  expect "Agent manager on and running after the first start" agent_manager_running
  stop_rooms
done

# The same through the install script.
new_case installer-start-declined
mkdir -p "$proj"
mode=tty
dialogue=("$channel_question" stable "$checklist_help" $'key:\r' "$start_question" n)
run_install sh --dir "$proj"
expect_rc 0
expect_order "$checklist_title" "$start_question" "– Start the room (not chosen)" "Teamup is set up. Start the room with: teamup start" \
  "Teamup $stable1 is ready in $proj."
expect_no_line "Room running."
mode=plain
teamup start >/dev/null 2>&1
expect "Agent manager on and running after the first start" agent_manager_running
stop_rooms

# Declining the start question asks no release source for anything, even when
# the launcher is newer than the folder's pinned release.
new_case launcher-start-declined-asks-no-release
mkdir -p "$proj"
only_stable
mode=plain
run_install sh --yes --plugins none --dir "$proj"
expect_rc 0
expect "folder pinned to the first release" test "$(toolchain 'd["core"]["version"]')" = "$stable1"
teamup stop >/dev/null 2>&1
with_newer
tar -xzf "$work/r-$stable2/teamup_${stable2}_${platform}.tar.gz" -C "$home/.local/bin" teamup
: >"$state.requests"
mode=tty
dialogue=("$start_question" n)
run_child "$home/.local/bin/teamup" setup --plugins none
expect_rc 0
expect_order "$start_question" "– Start the room (not chosen)" "Teamup is set up. Start the room with: teamup start"
expect "no request reached the release source" test ! -s "$state.requests"
expect "the folder is still on the first release" test "$(toolchain 'd["core"]["version"]')" = "$stable1"
mode=plain
only_stable
stop_rooms

# Setup on a finished folder whose room runs asks nothing.
new_case launcher-setup-running-room
mkdir -p "$proj"
mode=plain
run_install sh --yes --dir "$proj"
expect_rc 0
mode=tty
dialogue=()
run_child "$home/.local/bin/teamup" setup
expect_rc 0
expect_line "– Start the room (already done)"
not_asked "$out" "the room already runs"
mode=plain
stop_rooms

new_case launcher-checklist-cancelled
mkdir -p "$proj" "$home/.local/bin"
tar -xzf "$work/r-$stable1/teamup_${stable1}_${platform}.tar.gz" -C "$home/.local/bin" teamup
mode=tty
dialogue=("$(setup_question)" y "$checklist_help" $'key:\x03')
run_child bash -c "$stty_wrapper" bash "$work/case-$case_name" "$home/.local/bin/teamup"
expect_rc 1
expect_order "$checklist_title" "Nothing changed."
expect "nothing set up in the folder" test ! -e "$proj/.teamup"
expect_terminal_restored
mode=plain

# Refusals
new_case a3-unknown-option
run_install sh --bogus --dir "$proj"
expect_rc 2
expect "usage on stderr" grep -q '^install.sh: unknown option --bogus$' "$out"
expect "usage line" grep -q '^usage: install.sh ' "$out"
expect "nothing changed" test ! -e "$home/.local" -a ! -e "$proj"
run_install sh --plugins webui,bogus --yes
expect_rc 2
retired_channel=night'ly'
for invalid_channel in beta "$retired_channel"; do
  run_install sh --channel "$invalid_channel" --yes
  expect_rc 2
  expect_line "install.sh: --channel must be stable or dev"
  expect_line 'usage: install.sh [--channel stable|dev] [--plugins LIST|none] [--dir DIR] [--yes]'
done
run_install sh --channel "$retired_channel" --channel dev --yes
expect_rc 2
expect_line "install.sh: --channel must be stable or dev"
run_install sh --channel stable --channel dev --yes
expect_rc 2
expect_line "install.sh: --channel may only be specified once"
run_install sh --plugins none,webui --yes
expect_rc 2
expect "nothing changed (values)" test ! -e "$home/.local"
expect "temporary folder removed" no_temp_left

new_case invalid-channel-settings
mkdir -p "$config/teamup" "$home/.local/bin"
settings=$config/teamup/settings.json
launcher=$home/.local/bin/teamup
printf '#!/bin/sh\nprintf "previous launcher\\n"\n' >"$launcher"
chmod 755 "$launcher"
cp "$launcher" "$work/previous-launcher"
for invalid in '{"channel":null}' '{"channel":"beta"}' '{"channel":"dev","channel":"stable"}' '{"channel":"dev","extra":1}' '{"channel":"\dev"}' '{"channel":' $'{\v"channel":"dev"}' $'{"channel"\f:"dev"}'; do
  printf '%s\n' "$invalid" >"$settings"
  run_install sh --yes --dir "$proj"
  expect_rc 1
  expect_line "× Choose the release channel: $settings: expected a single channel field with value stable or dev."
  expect "launcher preserved after invalid settings" cmp -s "$launcher" "$work/previous-launcher"
done

new_case a3-tampered
set_releases "[$(rel v$stable1 false $stable1 '"tamper":true')]"
run_install sh --yes --dir "$proj"
expect_rc 1
expect_line "× Download teamup: the download doesn't match its checksum."
expect "nothing installed" test ! -e "$home/.local" -a ! -e "$proj"
expect "temporary folder removed" no_temp_left
only_stable

new_case a3-no-platform
set_releases "[$(rel v$stable1 false $stable1 '"drop_prefix":["teamup_"]')]"
run_install sh --yes --dir "$proj"
expect_rc 1
expect_line "× Download teamup: no stable release for this computer yet."
expect "nothing installed" test ! -e "$home/.local"
expect "temporary folder removed" no_temp_left
only_stable

new_case a3-no-tar
no_tar=$work/case-a3-no-tar/bin
mkdir -p "$no_tar"
for f in "$work"/bin/*; do [[ ${f##*/} == tar ]] || ln -s "$(readlink "$f")" "$no_tar/${f##*/}"; done
test_path=$no_tar run_install sh --yes --dir "$proj"
expect_rc 1
expect_line "× Check tools: install tar first."
expect "nothing installed" test ! -e "$home/.local"
expect "no download was made" test -z "$(ls -A "$work/case-a3-no-tar/tmp")"

new_case a3-unreachable
TEAMUP_RELEASE_API_BASE=https://127.0.0.1:1/releases run_install sh --yes --dir "$proj"
expect_rc 1
expect_line "× Download teamup: couldn't reach the release list."
expect "the release source isn't printed" bash -c '! grep -q "127.0.0.1" "$1"' _ "$out"
expect "temporary folder removed" no_temp_left

# A folder that already has Teamup is left alone: the installer moves only the
# launcher, asks nothing about the folder, and the folder moves to the launcher's
# release when its room next starts.
installed_pinned_line() { printf 'Teamup %s is installed. %s moves to it when its room next starts. A room running now keeps its version until then.' "$1" "$proj"; }
room_state() { # "running <pid> <version>" from a successful status, or nothing
  teamup status --json | python3 -I -c '
import json, sys
d = json.load(sys.stdin)
pid = d.get("pid")
if d.get("state") != "running" or not isinstance(pid, int) or pid <= 0 or not d.get("running_version"):
    sys.exit(1)
print(d["state"], pid, d["running_version"])'
}
# Every file of the project that holds the person's or the project's own content:
# live databases, runtime sockets and logs change while a room runs and are left out.
folder_files() {
  (cd "$proj" && find . -type f -not -path './.teamup/data/*' -not -path './.teamup/run/*' -not -path './.teamup/logs/*' -print0 | LC_ALL=C sort -z | xargs -0 sha256sum)
}
snapshot() { # FILE : the project's files and digests, failing when nothing could be read
  folder_files >"$1" && [[ -s $1 ]]
}
not_in_output() { bash -c '! grep -qF -- "$2" "$1"' _ "$out" "$1"; }

new_case a4-existing-project
run_install sh --yes --plugins webui --dir "$proj"
expect_rc 0
expect "agent manager absent at first" test "$(toolchain '"teamup.session-manager" in d["plugins"]')" = False
mkdir -p "$proj/src"
printf 'my notes\n' >"$proj/notes.txt"
printf 'package main\n' >"$proj/src/main.go"
state_before=$(room_state)
expect "the room runs with a pid and a version" test -n "$state_before"
expect "files snapshot taken before" snapshot "$work/case-$case_name/folder-before"
expect "the snapshot lists the person's own files" grep -q "notes.txt" "$work/case-$case_name/folder-before"
expect "the snapshot lists the project record" grep -q "project.json" "$work/case-$case_name/folder-before"
with_newer
run_install sh --yes --plugins webui,agents --dir "$proj"
expect_rc 0
expect_line "√ Download teamup $stable2"
expect_line "$(installed_pinned_line "$stable2")"
expect_no_line "√ Install Agent manager"
expect_no_line "√ Set up this folder"
expect "launcher updated" test "$(launcher_version)" = "$stable2"
expect "core stays pinned" test "$(toolchain 'd["core"]["version"]')" = "$stable1"
expect "Web UI stays pinned" test "$(toolchain 'd["plugins"]["teamup.webui"]["version"]')" = "$stable1"
expect "Agent manager not added" test "$(toolchain '"teamup.session-manager" in d["plugins"]')" = False
expect "the same room runs after the flagged run" test "$(room_state)" = "$state_before"
expect "files snapshot taken after the flagged run" snapshot "$work/case-$case_name/folder-after-1"
expect "the project's files are unchanged after the flagged run" cmp "$work/case-$case_name/folder-before" "$work/case-$case_name/folder-after-1"

# Neither a flag nor a saved channel: the installer asks nothing about the folder or the channel.
rm -f "$config/teamup/settings.json"
mode=tty
dialogue=()
run_install sh
expect_rc 0
expect_line "$(installed_pinned_line "$stable2")"
expect "the update question was not asked" not_in_output "Update Teamup in $proj"
expect "the setup question was not asked" not_in_output "Set up Teamup in"
expect "the channel question was not asked" not_in_output "Channel: stable or dev?"
expect "the same room runs after the terminal run" test "$(room_state)" = "$state_before"
expect "files snapshot taken after the terminal run" snapshot "$work/case-$case_name/folder-after-2"
expect "the project's files are unchanged after the terminal run" cmp "$work/case-$case_name/folder-before" "$work/case-$case_name/folder-after-2"
mode=plain
stop_rooms
only_stable

# The installer never runs the launcher's update or stop for a folder that already has Teamup.
new_case a8-no-update-call
mkdir -p "$proj/.teamup"
printf '{}\n' >"$proj/.teamup/project.json"
printf '%s\n' '{}' >"$proj/.teamup/toolchain.json"
fake=$work/case-a8-no-update-call/fake
mkdir -p "$fake/pkg"
cat >"$fake/pkg/teamup" <<'FAKE'
#!/bin/sh
printf '%s\n' "$*" >>"$HOME/launcher-calls"
case $1 in
  channel) exit 0 ;;
  *) echo "core: download failed: boom" >&2; exit 1 ;;
esac
FAKE
chmod 755 "$fake/pkg/teamup"
tar -czf "$fake/teamup_0.9.0_"$platform".tar.gz" -C "$fake/pkg" teamup
(cd "$fake" && sha256sum teamup_0.9.0_"$platform".tar.gz >SHA256SUMS && rm -rf pkg)
set_releases "[$(rel v0.9.0 false 0.9.0 | sed "s|$work/r-0.9.0|$fake|")]"
run_install sh --yes --dir "$proj"
expect_rc 0
expect_line "$(installed_pinned_line 0.9.0)"
expect "the launcher is only asked for the channel" test "$(cat "$home/launcher-calls")" = "channel stable"
expect "temporary folder removed" no_temp_left
only_stable

# The computer's saved channel selects dev even in an unbound folder.
new_case reuse-saved-channel
with_dev
mkdir -p "$proj" "$config/teamup"
printf '{\n  "channel": "\\u0064ev"\n}\n' >"$config/teamup/settings.json"
mode=tty
dialogue=("$(setup_question)" n)
run_install sh
expect_rc 0
expect_line "√ Download teamup $dev"
expect_no_line "$channel_question"
expect "launcher kept the dev channel" test "$(teamup channel)" = dev
expect "no project was initialized" test ! -e "$proj/.teamup"
mode=plain
run_install sh --plugins webui --yes --dir "$proj"
expect_rc 0
expect "setup uses the dev version" test "$(toolchain 'd["core"]["version"]')" = "$dev"
run_install sh --channel stable --plugins webui --yes --dir "$proj"
expect_rc 0
expect "an explicit channel changes it" test "$(teamup channel)" = stable
stop_rooms
only_stable

printf '\n%d checks, %d failed\n' "$checks" "$failures"
[[ $failures == 0 ]]
