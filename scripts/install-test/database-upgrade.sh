#!/usr/bin/env bash
# A project created and used by an older release keeps working after
# `teamup update` and `teamup start` on the build under test: the room upgrades
# its database itself, after a copy of the old one. Real binaries from two
# source trees in release-shaped fixture archives, a fake release source,
# disposable homes.
#
#   scripts/install-test/database-upgrade.sh OLD_TREE NEW_TREE [WORKDIR]
#
# OLD_TREE is a checkout of the 0.3.1 release's source, NEW_TREE of the source
# under test. WORKDIR (default: a new folder under $TMPDIR) holds the built
# releases, the fake source and one disposable HOME per case. Keep it short:
# the rooms' socket paths live under it.
set -uo pipefail

here=$(CDPATH= cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
old_repo=$(CDPATH= cd -- "${1:?OLD_TREE}" && pwd) || exit 2
new_repo=$(CDPATH= cd -- "${2:?NEW_TREE}" && pwd) || exit 2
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
  -subj /CN=localhost -addext subjectAltName=IP:127.0.0.1 >/dev/null 2>&1 || { echo "SET-UP FAILURE: cannot make a certificate"; exit 2; }

platform=$(go env GOHOSTOS)_$(go env GOHOSTARCH)
printf '%s\n' "$platform" >"$work/platforms.txt"
export TEAMUP_RELEASE_PLATFORMS_FILE="$work/platforms.txt"
build() { # VERSION TREE
  python3 -I "$here/build_fixture_release.py" "$2" "$1" "$(git -C "$2" rev-parse HEAD)" "$(git -C "$2" log -1 --format=%ct)" \
    "$platform" "$work/r-$1" >"$work/build-$1.log" 2>&1 || { echo "SET-UP FAILURE: the fixture release $1 didn't build"; cat "$work/build-$1.log"; exit 2; }
}
stable1=0.1.0
stable2=0.1.1
# The old tree must be the 0.3.1 release itself; the fixture version labels are ours.
old_commit=$(git -C "$old_repo" rev-parse HEAD)
new_commit=$(git -C "$new_repo" rev-parse HEAD)
[[ $(git -C "$old_repo" describe --tags --exact-match HEAD 2>/dev/null) == v0.3.1 ]] \
  || { echo "SET-UP FAILURE: OLD_TREE isn't the v0.3.1 release"; exit 2; }
[[ $old_commit != "$new_commit" ]] || { echo "SET-UP FAILURE: OLD_TREE and NEW_TREE are the same commit"; exit 2; }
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
[[ -s $work/port ]] || { echo "SET-UP FAILURE: the fake release source didn't start"; exit 2; }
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


# A step that sets the case up, not one that judges the build: when it fails the
# run stops as a set-up failure (exit 2), never as a product failure.
need() { # DESCRIPTION CMD...
  local what=$1
  shift
  "$@" >/dev/null 2>&1 || { printf 'SET-UP FAILURE %s: %s\n' "$case_name" "$what"; sed 's/^/    | /' "$out" 2>/dev/null; exit 2; }
}

# --- helpers for this case ------------------------------------------------------
seed() { python3 -I "$here/room_seed.py" "$1" "$2"; } # seed|read SOCKET
socket_of() { # DIR : the running room's local socket
  tm "$1" status --json
  python3 -I -c 'import json,sys; print(json.load(open(sys.argv[1]))["socket_path"])' "$out"
}
db_facts() { # DB : migrations, messages, members, question batches and a dump of the content, as one JSON document
  python3 -I - "$1" <<'PY'
import json, sqlite3, sys
try:
    c = sqlite3.connect("file:%s?mode=ro" % sys.argv[1], uri=True)
    c.execute("select 1 from schema_migrations limit 1")
except sqlite3.Error:
    print("{}")
    sys.exit(0)
one = lambda q: c.execute(q).fetchone()[0]
print(json.dumps({
    "migrations": one("select count(*) from schema_migrations"),
    "integrity": one("pragma integrity_check"),
    "messages": one("select count(*) from messages"),
    "members": one("select count(*) from members"),
    "question_batches": one("select count(*) from question_batches"),
    "dump": sorted(c.iterdump()),  # a copy may list schema objects in another order
}, sort_keys=True))
PY
}
fact() { python3 -I -c 'import json,sys; print(json.load(open(sys.argv[1])).get(sys.argv[2], "none"))' "$1" "$2"; }

# A project made by the older release: members, messages, a question and an
# agent. The update moves the teamup command to the build under test; the next
# start upgrades the database after writing a copy of the old one.
new_case database-upgrade
only_stable
run_install sh --yes --plugins webui,agents --dir "$proj"
need "the older release installs" test "$rc" = 0
need "the older release is installed" test "$(manager_version "$proj")" = "$stable1"
tm "$proj" start
need "the older release starts its room" test "$rc" = 0
data=$proj/.teamup/data
need "the project runs the 0.3.1 core" test "$(toolchain "d['core']['commit']")" = "$old_commit"
before=$(socket_of "$proj")
need "the older room has a socket" test -n "$before"
seed seed "$before" >"$work/case-$case_name/seeded.json"
need "the older release's project is seeded" test "$?" = 0
seed read "$before" >"$work/case-$case_name/read-before.json"
need "the older room reads back" test "$?" = 0
need "the older room holds the seeded agent and all four messages, by ID and text" \
  python3 -I "$here/room_seed.py" holds "$work/case-$case_name/read-before.json" "$work/case-$case_name/seeded.json"
tm "$proj" stop
need "the older room stops" test "$rc" = 0
db_facts "$data/room.sqlite3" >"$work/case-$case_name/facts-before.json"
need "the older release's database holds 54 migrations" test "$(fact "$work/case-$case_name/facts-before.json" migrations)" = 54
need "there is no copy before the update" test ! -e "$data/room.sqlite3.pre-migration.bak"

with_newer
tm "$proj" update
cp "$all" "$work/case-$case_name/update.out"
expect_rc 0
expect "the teamup command was replaced" test "$(manager_version "$home")" = "$stable2"
expect "the project now holds the core built from the tree under test" test "$(toolchain "d['core']['commit']")" = "$new_commit"
# The update alone leaves the database as it was; the start does the upgrade.
db_facts "$data/room.sqlite3" >"$work/case-$case_name/facts-updated.json"
expect "after the update and before the start the database still holds 54 migrations" \
  test "$(fact "$work/case-$case_name/facts-updated.json" migrations)" = 54
expect "and there is still no copy" test ! -e "$data/room.sqlite3.pre-migration.bak"
tm "$proj" start
cp "$all" "$work/case-$case_name/start.out"
if [[ $rc != 0 ]]; then
  bad "the room didn't start after the update (exit $rc); it printed:"
  sed 's/^/    | /' "$all"
  started=0
else
  started=1
fi
expect "the start names no failure" bash -c '! grep -qiE "unsupported|couldn.t upgrade|failed|refus" "$1"' _ "$all"
expect "the room is running" bash -c 'grep -q "Room running" "$1"' _ "$all"

if [[ $started == 1 ]]; then
  after=$(socket_of "$proj")
  expect "the upgraded room has a socket" test -n "$after"
  seed read "$after" >"$work/case-$case_name/read-after.json"
  expect "the upgraded room reads back" test "$?" = 0
  expect "the seeded agent and all four messages are there, by ID and text" \
    python3 -I "$here/room_seed.py" holds "$work/case-$case_name/read-after.json" "$work/case-$case_name/seeded.json"
  expect "members and messages read back as before the update" \
    cmp -s "$work/case-$case_name/read-before.json" "$work/case-$case_name/read-after.json"
  tm "$proj" members
  expect_rc 0
  expect "teamup members lists the owner and the agent" bash -c 'grep -q "Owner" "$1" && grep -q "Ada the Agent" "$1"' _ "$out"
else
  bad "members and messages can't be read back: the room isn't running"
fi

db_facts "$data/room.sqlite3" >"$work/case-$case_name/facts-after.json"
expect "the room database holds 56 migrations" test "$(fact "$work/case-$case_name/facts-after.json" migrations)" = 56
expect "the upgraded database passes its integrity check" test "$(fact "$work/case-$case_name/facts-after.json" integrity)" = ok
expect "no message, member or question was lost" python3 -I -c '
import json, sys
b, a = (json.load(open(p)) for p in sys.argv[1:3])
sys.exit(not all(a[k] == b[k] for k in ("messages", "members", "question_batches")))' \
  "$work/case-$case_name/facts-before.json" "$work/case-$case_name/facts-after.json"

backup=$data/room.sqlite3.pre-migration.bak
expect "the copy from before the upgrade exists" test -f "$backup"
expect "the copy is private (mode 0600)" test "$(stat -c %a "$backup" 2>/dev/null || stat -f %Lp "$backup" 2>/dev/null)" = 600
db_facts "$backup" >"$work/case-$case_name/facts-copy.json"
expect "the copy opens and passes its integrity check" test "$(fact "$work/case-$case_name/facts-copy.json" integrity)" = ok
expect "the copy holds 54 migrations" test "$(fact "$work/case-$case_name/facts-copy.json" migrations)" = 54
expect "the copy holds the same messages as before the update" \
  test "$(fact "$work/case-$case_name/facts-copy.json" messages)" = "$(fact "$work/case-$case_name/facts-before.json" messages)"
expect "the copy matches the database as it was before the update" \
  cmp -s "$work/case-$case_name/facts-before.json" "$work/case-$case_name/facts-copy.json"
expect "the server log says the database was upgraded and where the copy is" \
  grep -qxF "Upgraded this project's chat database. A copy from before the upgrade is at $backup." "$proj/.teamup/logs/server.log"

# A later start has nothing to upgrade: no second copy, no second notice.
if [[ $started == 1 && -f $backup ]]; then
  tm "$proj" stop
  expect_rc 0
  cp -p "$backup" "$work/case-$case_name/copy-kept.sqlite3"
  tm "$proj" start
  expect_rc 0
  expect "a start with nothing pending writes no new copy" cmp -s "$backup" "$work/case-$case_name/copy-kept.sqlite3"
  expect "and logs the upgrade notice once" test "$(grep -cF "Upgraded this project's chat database." "$proj/.teamup/logs/server.log")" = 1
else
  bad "the second start can't be checked: the first one didn't upgrade the project"
fi
only_stable

printf '\n%d checks, %d failed\n' "$checks" "$failures"
[[ $failures == 0 ]]
