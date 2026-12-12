#!/usr/bin/env bash
# One Teamup release for the whole computer, against a fake release source with
# real native binaries in release-shaped fixture archives, in disposable homes.
# Two projects share one launcher; the launcher is newer than the projects.
#
#   scripts/install-test/move.sh [WORKDIR]
#
# WORKDIR (default: a new folder under $TMPDIR) holds the built releases, the
# fake source and one disposable HOME per case; it is removed at the end.
# Keep WORKDIR short: the rooms' socket paths live under it.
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
  local folder
  for home in "$work"/case-*/home; do
    [[ -x $home/.local/bin/teamup ]] || continue
    for folder in proj proj2; do
      [[ -f ${home%/home}/$folder/.teamup/project.json ]] || continue
      (cd "${home%/home}/$folder" 2>/dev/null && HOME=$home PATH=$work/bin "$home/.local/bin/teamup" stop >/dev/null 2>&1)
    done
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
  proj2=$work/case-$1/proj2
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


# --- helpers for two projects ----------------------------------------------------
tm() { # DIR ARGS... : run the launcher in DIR; stdout and stderr go to $out merged and to $err alone; status to $rc
  local dir=$1
  shift
  err=$out.err
  (cd "$dir" && env -i HOME="$home" PATH="$work/bin" TEAMUP_RELEASE_API_BASE="$TEAMUP_RELEASE_API_BASE" SSL_CERT_FILE="$work/cert.pem" \
    GODEBUG=x509sslcertoverrideplatform=1 TERM=dumb NO_COLOR=1 "$home/.local/bin/teamup" "$@") >"$out.stdout" 2>"$err"
  rc=$?
  cat "$out.stdout" "$err" >"$out"
}
err_has_line() { grep -qxF -- "$1" "$err"; }
expect_err_line() { if err_has_line "$1"; then ok; else bad "missing line on stderr: $1"; sed 's/^/    | /' "$err"; fi; }
pin() { # DIR PYTHON-EXPRESSION over that project's toolchain.json document d
  python3 -I -c 'import json,sys; d=json.load(open(sys.argv[1])); print(eval(sys.argv[2]))' "$1/.teamup/toolchain.json" "$2"
}
all_parts_at() { # DIR VERSION : core and every installed plugin pinned at VERSION
  [[ $(pin "$1" '[d["core"]["version"]] + [p["version"] for p in d["plugins"].values()]') == "['$2', '$2', '$2']" ]]
}
running_at() { # DIR VERSION : status --json succeeds, the room runs and reports this core version
  tm "$1" status --json
  [[ $rc == 0 ]] && python3 -I -c '
import json, sys
d = json.load(open(sys.argv[1]))
sys.exit(not (d.get("state") == "running" and d.get("running_version") == sys.argv[2]))' "$out" "$2"
}
# Two projects on the older release, both rooms stopped, then the launcher moved
# to the newer release alone.
two_projects_on_older() {
  only_stable
  run_install sh --yes --plugins webui,agents --dir "$proj"
  expect_rc 0
  run_install sh --yes --plugins webui,agents --dir "$proj2"
  expect_rc 0
  tm "$proj" stop
  tm "$proj2" stop
}
launcher_to_newer() {
  with_newer
  install_cwd=$home
  run_install sh --yes
  unset install_cwd
  expect_rc 0
  expect "launcher is on the newer release" test "$(launcher_version)" = "$stable2"
}

channel_question='Channel: stable or dev? [stable]'
setup_question() { printf 'Set up Teamup in %s and start it? [y/N]' "$proj"; }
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
moving="Moving this project to Teamup $stable2…"

# A project on the older release moves to the launcher's release before its
# room starts; a project that is not started stays where it is.
new_case move-on-start
two_projects_on_older
launcher_to_newer
expect "second project still on the older release" all_parts_at "$proj2" "$stable1"
tm "$proj2" start
expect_rc 0
expect_err_line "$moving"
expect "core line" grep -qxF "core: $stable1 → $stable2" "$err"
expect "Web UI line" grep -qxF "teamup.webui: $stable1 → $stable2" "$err"
expect "Agent manager line" grep -qxF "teamup.session-manager: $stable1 → $stable2" "$err"
expect "every part of the second project is at the launcher's release" all_parts_at "$proj2" "$stable2"
expect "the second project's room runs the launcher's release" running_at "$proj2" "$stable2"
expect "the first project is not touched by the second's move" all_parts_at "$proj" "$stable1"
tm "$proj" start
expect_rc 0
expect_err_line "$moving"
expect "the first project moves when it starts" all_parts_at "$proj" "$stable2"
tm "$proj" stop
tm "$proj2" stop
only_stable

# A running room keeps its release; status says so, and says it until the
# room restarts, also after `teamup update` has moved the pin.
new_case running-room-keeps-release
only_stable
run_install sh --yes --plugins webui,agents --dir "$proj"
expect_rc 0
launcher_to_newer
running_line="This project runs Teamup $stable1; teamup is $stable2. It moves at the room's next start."
expect "the room runs the older release" running_at "$proj" "$stable1"
tm "$proj" members
expect_rc 0
expect_no_line "$moving"
expect "a running room is not moved by another command" all_parts_at "$proj" "$stable1"
expect "it still runs the older release" running_at "$proj" "$stable1"
tm "$proj" status
expect_line "$running_line"
tm "$proj" status --json
expect "status --json reports both releases" python3 -I -c '
import json, sys
d = json.load(open(sys.argv[1]))
sys.exit(d.get("release") != {"installed": sys.argv[2], "teamup": sys.argv[3]})' "$out" "$stable1" "$stable2"
tm "$proj" update
expect_rc 0
expect "update while it runs moves the pin" all_parts_at "$proj" "$stable2"
tm "$proj" status
expect_line "$running_line"
expect "it still runs the older release after update" running_at "$proj" "$stable1"
tm "$proj" stop
tm "$proj" start
expect_rc 0
expect_no_line "$moving"
tm "$proj" status
expect_rc 0
expect "the line is gone after the restart" bash -c '! grep -q "^This project runs Teamup" "$1"' _ "$out"
tm "$proj" status --json
expect_rc 0
expect "the restarted room runs the newer release with no release field" python3 -I -c '
import json, sys
d = json.load(open(sys.argv[1]))
sys.exit(not (d.get("state") == "running" and d.get("running_version") == sys.argv[2] and "release" not in d))' "$out" "$stable2"
tm "$proj" stop
only_stable

# A refused download of the newer core installs no part; the room starts on
# the older release and the command succeeds.
new_case refused-core-download
only_stable
run_install sh --yes --plugins webui,agents --dir "$proj"
expect_rc 0
tm "$proj" stop
launcher_to_newer
set_releases "[$(rel dev true $dev),$(rel v$stable2 false $stable2 '"refuse_prefix":["teamup-core_"]'),$(rel v$stable1 false $stable1)]"
tm "$proj" start
expect_rc 0
expect_err_line "teamup: couldn't move this project to Teamup $stable2: core: package download returned HTTP 403. It starts on $stable1; run teamup update to try again."
expect "no part was installed" all_parts_at "$proj" "$stable1"
expect "the room runs the older release" running_at "$proj" "$stable1"
tm "$proj" stop
only_stable

# A refused plugin download after the core was fetched installs nothing either:
# every part is checked before any is published.
new_case refused-plugin-download
only_stable
run_install sh --yes --plugins webui,agents --dir "$proj"
expect_rc 0
tm "$proj" stop
launcher_to_newer
set_releases "[$(rel dev true $dev),$(rel v$stable2 false $stable2 '"refuse_prefix":["teamup-webui_"]'),$(rel v$stable1 false $stable1)]"
tm "$proj" start
expect_rc 0
expect_err_line "teamup: couldn't move this project to Teamup $stable2: teamup.webui: release metadata returned HTTP 403. It starts on $stable1; run teamup update to try again."
expect "no part was installed, core included" all_parts_at "$proj" "$stable1"
expect "the room runs the older release" running_at "$proj" "$stable1"
tm "$proj" stop
only_stable

# The launcher's channel setting and the removed project channel.
new_case channel-setting
only_stable
install_cwd=$home
run_install sh --yes
unset install_cwd
expect_rc 0
tm "$home" channel
expect_rc 0
expect_line stable
tm "$home" channel dev
expect_rc 0
expect_line "Channel: dev. Run teamup update to move this computer to its newest release."
expect "settings file content" test "$(cat "$config/teamup/settings.json" | tr -d ' \n')" = '{"channel":"dev"}'
expect "settings file is private" test "$(stat -c %a "$config/teamup/settings.json")" = 600
tm "$home" channel beta
expect_rc 2
expect "the usage line" grep -qF "usage: teamup channel [stable|dev]" "$out"
printf '{"channel":"beta"}\n' >"$config/teamup/settings.json"
tm "$home" channel
expect_rc 4
expect "the error names the file" grep -qF "teamup: $config/teamup/settings.json: " "$out"
printf '{"channel":"dev","extra":1}\n' >"$config/teamup/settings.json"
tm "$home" channel
expect_rc 4
rm -f "$config/teamup/settings.json"
mkdir -p "$proj/.teamup"
tm "$proj" setup --channel dev
expect_rc 2
tm "$proj" channel
expect_line stable

new_case project-channel-retired
only_stable
run_install sh --yes --plugins webui --dir "$proj"
expect_rc 0
tm "$proj" stop
python3 -I - "$proj/.teamup/toolchain.json" <<'PY'
import json, sys
path = sys.argv[1]
d = json.load(open(path))
d["channel"] = "dev"
json.dump(d, open(path, "w"))
PY
tm "$proj" start
expect "a project record with a channel is refused" bash -c 'grep -qF "toolchain.json: \"channel\" is no longer kept per project; remove that line (the channel is now set for the whole computer with teamup channel)" "$1"' _ "$out"
only_stable

# Update follows the person's channel for the launcher, then core and plugins
# follow the launcher; outside a project it covers the launcher only.
new_case update-on-dev
only_stable
run_install sh --yes --plugins webui,agents --dir "$proj"
expect_rc 0
tm "$proj" stop
tm "$proj" channel dev
with_dev
tm "$proj" update
expect_rc 0
expect "the launcher is on the dev release" test "$(launcher_version)" = "$dev"
expect "core and plugins follow the launcher" all_parts_at "$proj" "$dev"
tm "$home" update
expect_rc 0
expect "outside a project only the launcher line" test "$(grep -c . "$out")" = 1
expect_line "teamup: up to date ($dev)"
only_stable

# The installer reads the person's channel; a fresh home asks and records it;
# no --channel reaches `teamup setup`.
new_case installer-saved-channel
with_dev
mkdir -p "$proj" "$config/teamup"
printf '{"channel":"dev"}\n' >"$config/teamup/settings.json"
mode=tty
dialogue=("$(setup_question)" n)
run_install sh
expect_rc 0
expect_line "✓ Download teamup $dev"
expect "the channel question is not asked" bash -c '! grep -qF "$2" "$1"' _ "$out" "$channel_question"
expect "the dev launcher is installed" test "$(launcher_version)" = "$dev"
expect "the saved channel is still dev" test "$(teamup channel)" = dev
mode=plain
only_stable

new_case installer-fresh-home
with_dev
mkdir -p "$proj"
mode=tty
dialogue=("$channel_question" "" "$(setup_question)" n)
run_install sh
expect_rc 0
expect_order "$channel_question" "$(setup_question)"
expect "the default is stable and is recorded" test "$(tr -d ' \n' <"$config/teamup/settings.json")" = '{"channel":"stable"}'
expect "the stable launcher is installed" test "$(launcher_version)" = "$stable1"
mode=plain
only_stable

new_case installer-setup-arguments
fake=$work/case-$case_name/fake
mkdir -p "$fake/pkg" "$proj"
cat >"$fake/pkg/teamup" <<'FAKE'
#!/bin/sh
printf '%s\n' "$*" >>"$HOME/args.log"
case $1 in
  setup) mkdir -p .teamup && : >.teamup/project.json ;;
esac
exit 0
FAKE
chmod 755 "$fake/pkg/teamup"
tar -czf "$fake/teamup_0.9.0_$platform.tar.gz" -C "$fake/pkg" teamup
(cd "$fake" && sha256sum teamup_0.9.0_"$platform".tar.gz >SHA256SUMS && rm -rf pkg)
set_releases "[$(rel v0.9.0 false 0.9.0 | sed "s|$work/r-0.9.0|$fake|")]"
run_install sh --channel stable --plugins webui --yes --dir "$proj"
expect_rc 0
expect "the channel is recorded with teamup channel" grep -qx 'channel stable' "$home/args.log"
expect "setup ran" grep -q '^setup' "$home/args.log"
expect "no --channel reaches setup" bash -c '! grep "^setup" "$1" | grep -q -- "--channel"' _ "$home/args.log"
only_stable

printf '\n%d checks, %d failed\n' "$checks" "$failures"
[[ $failures == 0 ]]
