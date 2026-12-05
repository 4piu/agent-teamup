#!/usr/bin/env bash
# Integration tests of scripts/install.sh (AT-506 A-1 to A-5) against a fake
# release source, with real release builds, in disposable homes.
#
#   scripts/install-test/run.sh [WORKDIR]
#
# WORKDIR (default: a new folder under $TMPDIR) holds the built releases, the
# fake source and one disposable HOME per case; it is removed at the end.
# TEAMUP_INSTALL_TEST_SHELLS (default "sh bash-posix dash" where present)
# lists the shells A-1 runs under.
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
for tool in sh bash gzip cat awk grep sed tr tail head mkdir mktemp uname cp chmod mv rm curl wget tar sha256sum shasum \
  ls env sleep dirname basename sort wc date id git setsid sync ln mkfifo ps kill test true false printf readlink tee find xargs stat hostname uniq cut touch; do
  path=$(command -v "$tool" 2>/dev/null) && [[ $path == /* ]] && ln -sf "$path" "$work/bin/$tool"
done

# --- the fake source: TLS certificate and releases built by the build scripts --
openssl req -x509 -newkey rsa:2048 -nodes -keyout "$work/key.pem" -out "$work/cert.pem" -days 2 \
  -subj /CN=localhost -addext subjectAltName=IP:127.0.0.1 >/dev/null 2>&1 || { echo "cannot make a certificate"; exit 1; }

commit=$(git -C "$repo" rev-parse HEAD)
epoch=$(git -C "$repo" log -1 --format=%ct)
build() { # VERSION
  "$repo/scripts/release-assets.sh" "$1" "$commit" "$epoch" "$work/r-$1" >/dev/null 2>&1 || { echo "cannot build release $1"; exit 1; }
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
  rm -rf "$work/case-$1"
  mkdir -p "$home" "$work/case-$1/tmp"
}
# run_install SHELL-WORDS... -- ARGS: pipes the script into the shell, as the one-liner does.
# MODE: plain | notty | tty:ANSWERS (read from the environment variable $mode)
mode=plain
py=$(command -v python3)
run_install() {
  local shell_cmd=$1
  shift
  local runner=(env -i HOME="$home" PATH="${test_path:-$work/bin}" TMPDIR="$work/case-$case_name/tmp"
    SSL_CERT_FILE="$work/cert.pem" CURL_CA_BUNDLE="$work/cert.pem" TEAMUP_RELEASE_API_BASE="$TEAMUP_RELEASE_API_BASE" TERM=dumb)
  local inner='cat "$1" | '"$shell_cmd"' -s -- "${@:2}"'
  case $mode in
    plain | notty) "${runner[@]}" setsid -w bash -c "$inner" bash "$script" "$@" >"$out" 2>&1 </dev/null ;;
    tty:*) "${runner[@]}" "$py" -I "$here/pty_run.py" "${mode#tty:}" bash -c "$inner" bash "$script" "$@" >"$out" 2>&1 ;;
  esac
  rc=$?
  tr -d '\r' <"$out" >"$out.clean" && mv "$out.clean" "$out"
}
teamup() { (cd "$proj" && env -i HOME="$home" PATH="$work/bin" TEAMUP_RELEASE_API_BASE="$TEAMUP_RELEASE_API_BASE" SSL_CERT_FILE="$work/cert.pem" "$home/.local/bin/teamup" "$@"); }
toolchain() { # PYTHON-EXPRESSION over the project's toolchain.json document d
  python3 -I -c 'import json,sys; d=json.load(open(sys.argv[1])); print(eval(sys.argv[2]))' "$proj/.teamup/toolchain.json" "$1"
}
no_temp_left() { [[ -z $(ls -A "$work/case-$case_name/tmp") ]]; }
launcher_version() { teamup version --json | python3 -I -c 'import json,sys; print(json.load(sys.stdin)["manager"]["version"])'; }

shells=${TEAMUP_INSTALL_TEST_SHELLS:-}
if [[ -z $shells ]]; then
  shells="sh bash-posix"
  command -v dash >/dev/null && shells="$shells dash"
fi
shell_words() { case $1 in bash-posix) echo 'bash --posix' ;; *) echo "$1" ;; esac; }

# A-5: POSIX. shellcheck runs when installed (SHELLCHECK overrides its path); A-1 runs under every shell below.
new_case a5-shellcheck
sc=${SHELLCHECK:-$(command -v shellcheck || true)}
if [[ -n $sc ]]; then
  expect "shellcheck -s sh passes" "$sc" -s sh "$script"
else
  printf 'SKIP A-5 shellcheck: not installed\n'
fi
expect "bash --posix parses the script" bash --posix -n "$script"
if command -v dash >/dev/null; then expect "dash parses the script" dash -n "$script"; else printf 'SKIP A-5 dash: not installed\n'; fi

# A-7: every release carries install.sh, listed in SHA256SUMS (IS-9)
new_case a7-published
expect "install.sh is an asset" test -f "$work/r-$stable1/install.sh"
expect "install.sh is the repository script" cmp "$work/r-$stable1/install.sh" "$script"
expect "install.sh is listed in SHA256SUMS" grep -q "^$(sha256sum "$script" | cut -d' ' -f1)  install.sh$" "$work/r-$stable1/SHA256SUMS"

# A-1: fresh install with the defaults, under every shell (IS-3 to IS-7)
for sh_name in $shells; do
  new_case "a1-$sh_name"
  mode=plain
  run_install "$(shell_words "$sh_name")" --yes --dir "$proj"
  expect_rc 0
  expect_line "✓ Download teamup $stable1"
  expect_line "✓ Install the teamup command"
  expect_line "✓ Install Web UI"
  expect_line "✓ Install Agent manager"
  expect_line "Teamup $stable1 is ready in $proj."
  expect_line "Open the page: teamup open"
  expect_line "✓ Set up this folder"
  expect_line "✓ Install Teamup $stable1 (stable)"
  expect_no_line "– Set up this folder (already done)"
  expect_no_line "– Install Teamup (already done)"
  expect "launcher is mode 0755" test "$(stat -c %a "$home/.local/bin/teamup")" = 755
  expect "launcher version" test "$(launcher_version)" = "$stable1"
  expect "stable channel recorded" test "$(toolchain 'd.get("channel","stable")')" = stable
  expect "core at the stable version" test "$(toolchain 'd["core"]["version"]')" = "$stable1"
  expect "Web UI at the stable version" test "$(toolchain 'd["plugins"]["teamup.webui"]["version"]')" = "$stable1"
  expect "Agent manager at the stable version" test "$(toolchain 'd["plugins"]["teamup.session-manager"]["version"]')" = "$stable1"
  grep -q 'export PATH=' "$out" && ok || bad "no PATH line although ~/.local/bin isn't on PATH"
  expect "temporary folder removed" no_temp_left
  expect "nothing outside the home, the project and the temp folder" test -z "$(find "$work/case-$case_name" -maxdepth 1 -mindepth 1 -not -name home -not -name proj -not -name tmp -not -name out)"
  expect "the release source isn't printed" bash -c '! grep -q 127.0.0.1 "$1"' _ "$out"
  stop_rooms
done

# A-2: options and questions (IS-3)
new_case a2-dev-webui
with_dev
run_install sh --channel dev --plugins webui --yes --dir "$proj"
expect_rc 0
expect_line "✓ Download teamup $dev"
expect_line "✓ Install Web UI"
expect_no_line "✓ Install Agent manager"
expect "dev channel recorded" test "$(toolchain 'd["channel"]')" = dev
expect "core at the dev version" test "$(toolchain 'd["core"]["version"]')" = "$dev"
expect "Web UI at the dev version" test "$(toolchain 'd["plugins"]["teamup.webui"]["version"]')" = "$dev"
expect "no Agent manager" test "$(toolchain '"teamup.session-manager" in d["plugins"]')" = False
stop_rooms
only_stable

new_case a2-tty
with_dev
mkdir -p "$proj"
mode='tty:stable,,n'
run_install sh --dir "$proj"
expect_rc 0
expect_line "✓ Install Web UI"
expect_no_line "✓ Install Agent manager"
expect "the questions were asked" grep -q 'Install the Agent manager (starts and runs agents for you)? \[Y/n\]' "$out"
expect "the channel was asked" grep -q 'Channel: stable or dev? \[stable\]' "$out"
expect "stable chosen by the answer" test "$(toolchain 'd.get("channel","stable")')" = stable
stop_rooms
mode=plain
only_stable

new_case a2-tty-channel-dev
with_dev
mode='tty:dev,,'
run_install sh --dir "$proj"
expect_rc 0
expect_line "✓ Download teamup $dev"
expect_line "✓ Install Agent manager"
stop_rooms
mode=plain
only_stable

new_case a2-notty
mode=notty
run_install sh --dir "$proj"
expect_rc 0
expect_line "✓ Install Web UI"
expect_line "✓ Install Agent manager"
expect "asked nothing" bash -c '! grep -q "?" "$1"' _ "$out"
stop_rooms
mode=plain

# A-3: refusals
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

new_case a3-retired-project-channel
mkdir -p "$proj/.teamup"
printf '{}\n' >"$proj/.teamup/project.json"
printf '{\n  "channel":\n    "%s"\n}\n' "$retired_channel" >"$proj/.teamup/toolchain.json"
run_install sh --yes --dir "$proj"
expect_rc 1
expect_line "✗ Choose the release channel: unsupported channel $retired_channel"
expect "launcher not installed" test ! -e "$home/.local"

printf '{"channel": null}\n' >"$proj/.teamup/toolchain.json"
run_install sh --yes --dir "$proj"
expect_rc 1
expect_line "✗ Choose the release channel: unsupported channel null"
expect "launcher not installed" test ! -e "$home/.local"

new_case a3-invalid-project-pin
with_dev
mkdir -p "$proj/.teamup" "$home/.local/bin"
printf '{}\n' >"$proj/.teamup/project.json"
launcher=$home/.local/bin/teamup
printf '#!/bin/sh\nprintf "previous launcher\\n"\n' >"$launcher"
chmod 755 "$launcher"
cp "$launcher" "$work/previous-launcher"
printf '{"format_version":2,"platform":"linux_amd64","channel":"%s","channel":"dev"}\n' "$retired_channel" >"$proj/.teamup/toolchain.json"
run_install sh --yes --dir "$proj"
expect_rc 1
expect_line '✗ Choose the release channel: duplicate JSON key "channel"'
expect "launcher preserved after duplicate pin" cmp -s "$launcher" "$work/previous-launcher"
for invalid_pin in '{"channel":"\dev"}' '{"channel":'; do
  printf '%s\n' "$invalid_pin" >"$proj/.teamup/toolchain.json"
  run_install sh --yes --dir "$proj"
  expect_rc 1
  expect_line '✗ Choose the release channel: malformed toolchain JSON'
  expect "launcher preserved after malformed pin" cmp -s "$launcher" "$work/previous-launcher"
done
only_stable

new_case a3-tampered
set_releases "[$(rel v$stable1 false $stable1 '"tamper":true')]"
run_install sh --yes --dir "$proj"
expect_rc 1
expect_line "✗ Download teamup: the download doesn't match its checksum."
expect "nothing installed" test ! -e "$home/.local" -a ! -e "$proj"
expect "temporary folder removed" no_temp_left
only_stable

new_case a3-no-platform
set_releases "[$(rel v$stable1 false $stable1 '"drop_prefix":["teamup_"]')]"
run_install sh --yes --dir "$proj"
expect_rc 1
expect_line "✗ Download teamup: no stable release for this computer yet."
expect "nothing installed" test ! -e "$home/.local"
expect "temporary folder removed" no_temp_left
only_stable

new_case a3-no-tar
no_tar=$work/case-a3-no-tar/bin
mkdir -p "$no_tar"
for f in "$work"/bin/*; do [[ ${f##*/} == tar ]] || ln -s "$(readlink -f "$f")" "$no_tar/${f##*/}"; done
test_path=$no_tar run_install sh --yes --dir "$proj"
expect_rc 1
expect_line "✗ Check tools: install tar first."
expect "nothing installed" test ! -e "$home/.local"
expect "no download was made" test -z "$(ls -A "$work/case-a3-no-tar/tmp")"

new_case a3-unreachable
TEAMUP_RELEASE_API_BASE=https://127.0.0.1:1/releases run_install sh --yes --dir "$proj"
expect_rc 1
expect_line "✗ Download teamup: couldn't reach the release list."
expect "the release source isn't printed" bash -c '! grep -q "127.0.0.1" "$1"' _ "$out"
expect "temporary folder removed" no_temp_left

# A-4: run again updates, and a later run adds a plugin (IS-6)
new_case a4-update
run_install sh --yes --plugins webui --dir "$proj"
expect_rc 0
expect "agent manager absent at first" test "$(toolchain '"teamup.session-manager" in d["plugins"]')" = False
with_newer
run_install sh --yes --plugins webui,agents --dir "$proj"
expect_rc 0
expect_line "✓ Download teamup $stable2"
expect "launcher updated" test "$(launcher_version)" = "$stable2"
expect "core updated" test "$(toolchain 'd["core"]["version"]')" = "$stable2"
expect "Web UI updated" test "$(toolchain 'd["plugins"]["teamup.webui"]["version"]')" = "$stable2"
expect "Agent manager added at the newest" test "$(toolchain 'd["plugins"]["teamup.session-manager"]["version"]')" = "$stable2"
run_install sh --yes --dir "$proj"
expect_rc 0
expect_line "Teamup $stable2 is ready in $proj."
stop_rooms
only_stable

# A-8: a step's reason is its last stderr line, never a stdout line (IS-6).
# A stand-in launcher whose `update` prints success lines to stdout around a failure on stderr.
new_case a8-stderr-reason
fake=$work/case-a8-stderr-reason/fake
mkdir -p "$fake/pkg"
cat >"$fake/pkg/teamup" <<'FAKE'
#!/bin/sh
case $1 in
  init) mkdir -p .teamup && : >.teamup/project.json ;;
  update)
    echo "teamup: up to date (0.9.0)"
    echo "core: download failed: boom" >&2
    echo "teamup.webui: 0.1.0 -> 0.9.0"
    echo "teamup: update did not finish" >&2
    exit 1 ;;
esac
FAKE
chmod 755 "$fake/pkg/teamup"
tar -czf "$fake/teamup_0.9.0_linux_amd64.tar.gz" -C "$fake/pkg" teamup
(cd "$fake" && sha256sum teamup_0.9.0_linux_amd64.tar.gz >SHA256SUMS && rm -rf pkg)
set_releases "[$(rel v0.9.0 false 0.9.0 | sed "s|$work/r-0.9.0|$fake|")]"
run_install sh --yes --dir "$proj"
expect_rc 1
expect_line "✗ Choose the stable channel: core: download failed: boom"
expect "no stdout line named as the reason" bash -c '! grep -q "^✗.*teamup.webui" "$1"' _ "$out"
expect "temporary folder removed" no_temp_left
only_stable

# A-8: a plain re-run in a dev project stays dev (IS-11)
new_case a8-dev-rerun
with_dev
run_install sh --channel dev --plugins webui --yes --dir "$proj"
expect_rc 0
# This pin uses both JSON whitespace across lines and an escaped string.
python3 -I - "$proj/.teamup/toolchain.json" <<'PY'
import re
import sys
from pathlib import Path

pin = Path(sys.argv[1])
text, count = re.subn(r'"channel": "dev"', lambda _: '"channel":\n    "\\u0064ev"', pin.read_text())
assert count == 1
pin.write_text(text)
PY
expect "dev pin reformatted" test $? -eq 0
run_install sh --plugins webui --yes --dir "$proj"
expect_rc 0
expect_line "✓ Download teamup $dev"
expect "still dev" test "$(toolchain 'd["channel"]')" = dev
expect "core still at the dev version" test "$(toolchain 'd["core"]["version"]')" = "$dev"
run_install sh --channel stable --plugins webui --yes --dir "$proj"
expect_rc 0
expect "an explicit channel changes it" test "$(toolchain 'd.get("channel","stable")')" = stable
stop_rooms
only_stable

printf '\n%d checks, %d failed\n' "$checks" "$failures"
[[ $failures == 0 ]]
