#!/usr/bin/env bash
# An update run by an older launcher, which still writes a "channel" line into
# the project's record, finishes: it replaces the teamup command, and the next
# command names the line to remove. Real binaries from two source trees in
# release-shaped fixture archives, a fake release source, disposable homes.
#
#   scripts/install-test/old-launcher-update.sh OLD_TREE NEW_TREE [WORKDIR]
#
# OLD_TREE is a checkout of the older release's source, NEW_TREE of the source
# under test. WORKDIR (default: a new folder under $TMPDIR) holds the built
# releases, the fake source and one disposable HOME per case. Keep it short:
# the rooms' socket paths live under it.
set -uo pipefail

here=$(CDPATH= cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
old_repo=$(CDPATH= cd -- "$1" && pwd)
new_repo=$(CDPATH= cd -- "$2" && pwd)
shift 2
script=$old_repo/scripts/install.sh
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
build() { # VERSION TREE
  python3 -I "$here/build_fixture_release.py" "$2" "$1" "$(git -C "$2" rev-parse HEAD)" "$(git -C "$2" log -1 --format=%ct)" \
    "$platform" "$work/r-$1" >"$work/build-$1.log" 2>&1 || { cat "$work/build-$1.log"; exit 1; }
}
stable1=0.1.0
stable2=0.1.1
build "$stable1" "$old_repo"
build "$stable2" "$new_repo"

state=$work/state.json
set_releases() { # JSON
  printf '%s' "$1" >"$state.new" && mv "$state.new" "$state"
}
rel() { # TAG PRERELEASE VERSION [EXTRA JSON FIELDS]
  printf '{"tag":"%s","prerelease":%s,"dir":"%s"%s}' "$1" "$2" "$work/r-$3" "${4:+,$4}"
}
only_stable() { set_releases "[$(rel v$stable1 false $stable1)]"; }
with_newer() { set_releases "[$(rel v$stable2 false $stable2),$(rel v$stable1 false $stable1)]"; }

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


# --- helpers ----------------------------------------------------------------------
tm() { # DIR ARGS... : run the launcher in DIR; stdout in $out, stderr in $err, both in $all; status in $rc
  local dir=$1
  shift
  err=$out.err
  all=$out.all
  (cd "$dir" && env -i HOME="$home" PATH="$work/bin" TEAMUP_RELEASE_API_BASE="$TEAMUP_RELEASE_API_BASE" SSL_CERT_FILE="$work/cert.pem" \
    GODEBUG=x509sslcertoverrideplatform=1 TERM=dumb NO_COLOR=1 "$home/.local/bin/teamup" "$@") >"$out" 2>"$err"
  rc=$?
  cat "$out" "$err" >"$all"
}
manager_version() { # DIR : the launcher's own version, from version --json
  tm "$1" version --json
  python3 -I -c 'import json,sys; print(json.load(open(sys.argv[1]))["manager"]["version"])' "$out"
}
remedy='toolchain.json: "channel" is no longer kept per project; remove that line (the channel is now set for the whole computer with teamup channel)'

# A project set up by the older release carries the channel line; an update run
# by the older launcher moves everything to the newer release and replaces the
# teamup command.
new_case old-launcher-update
only_stable
run_install sh --yes --plugins webui,agents --dir "$proj"
expect_rc 0
expect "the older launcher is installed" test "$(manager_version "$proj")" = "$stable1"
expect "the project record carries a channel line, as the older release writes it" \
  python3 -I -c 'import json,sys; sys.exit("channel" not in json.load(open(sys.argv[1])))' "$proj/.teamup/toolchain.json"
tm "$proj" stop
with_newer
tm "$proj" update
cp "$all" "$work/case-$case_name/update.out"
expect_rc 0
expect "the update names no failure" bash -c '! grep -qiE "did not finish|doesn.t run|failed" "$1"' _ "$all"
expect "the teamup command was replaced" test "$(manager_version "$home")" = "$stable2"
# the new launcher answers `version --json` in the project that still has the line
expect "the channel line is still in the record" \
  python3 -I -c 'import json,sys; sys.exit("channel" not in json.load(open(sys.argv[1])))' "$proj/.teamup/toolchain.json"
tm "$proj" version --json
expect_rc 0
expect "version names the new launcher with the line present" \
  python3 -I -c 'import json,sys; d=json.load(open(sys.argv[1])); sys.exit(not (d["manager"]["version"]==sys.argv[2] and d["core_status"]=="invalid"))' "$out" "$stable2"
tm "$proj" members
expect_rc 4
expect "the next command names the line to remove on stderr" grep -qF "$remedy" "$err"
expect "and prints nothing on stdout" test ! -s "$out"
tm "$proj" status
expect_rc 4
expect "status names it on stderr too" grep -qF "$remedy" "$err"
expect "and prints nothing on stdout" test ! -s "$out"
only_stable

printf '\n%d checks, %d failed\n' "$checks" "$failures"
[[ $failures == 0 ]]
