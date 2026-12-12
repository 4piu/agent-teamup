#!/bin/sh
# The Teamup installer installs the `teamup` command, sets up a folder,
# connects the coding tools it finds and installs the plugins you tick.
#
#   curl -fsSL https://github.com/4piu/agent-teamup/releases/latest/download/install.sh | sh
#   ... | sh -s -- --channel dev --plugins webui --dir ~/work --yes
#
# POSIX sh. It never uses sudo and writes only ~/.local/bin/teamup, a
# temporary folder and what `teamup` itself writes.

set -u

usage='usage: install.sh [--channel stable|dev] [--plugins LIST|none] [--dir DIR] [--yes]'
api_base=${TEAMUP_RELEASE_API_BASE:-https://api.github.com/repos/4piu/agent-teamup/releases}

channel=
plugins=
plugins_given=0
dir=
yes=0
tmp=

# shellcheck disable=SC2329  # runs from the traps
cleanup() {
  if [ -n "$tmp" ]; then rm -rf "$tmp"; fi
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM HUP

usage_error() {
  printf 'install.sh: %s\n%s\n' "$1" "$usage" >&2
  exit 2
}

# fail STEP REASON: print the step's ✗ line and stop.
fail() {
  printf '✗ %s: %s\n' "$1" "$2"
  exit 1
}

# --- Command line (before anything is changed) -------------------------------

while [ $# -gt 0 ]; do
  case $1 in
    --yes)
      yes=1
      shift
      ;;
    --channel | --plugins | --dir)
      [ $# -ge 2 ] && [ -n "$2" ] || usage_error "$1 needs a value"
      case $1 in
        --channel)
          case $2 in
            stable | dev) ;;
            *) usage_error "--channel must be stable or dev" ;;
          esac
          [ -z "$channel" ] || usage_error "--channel may only be specified once"
          channel=$2
          ;;
        --plugins) plugins=$2; plugins_given=1 ;;
        --dir) dir=$2 ;;
      esac
      shift 2
      ;;
    *)
      usage_error "unknown option $1"
      ;;
  esac
done

if [ "$plugins_given" = 1 ] && [ "$plugins" != none ]; then
  want_webui=0
  want_agents=0
  rest=$plugins
  while :; do
    item=${rest%%,*}
    case $item in
      webui) [ "$want_webui" = 0 ] || usage_error "--plugins repeats webui"; want_webui=1 ;;
      agents) [ "$want_agents" = 0 ] || usage_error "--plugins repeats agents"; want_agents=1 ;;
      *) usage_error "--plugins takes webui, agents or none, not '$item'" ;;
    esac
    case $rest in
      *,*) rest=${rest#*,} ;;
      *) break ;;
    esac
  done
fi

# --- system and required tools -------------------------------------------

os=$(uname -s 2>/dev/null || echo unknown)
arch=$(uname -m 2>/dev/null || echo unknown)
case "$os $arch" in
  "Linux x86_64" | "Linux amd64") platform=linux_amd64 ;;
  "Darwin arm64") platform=darwin_arm64 ;;
  *) fail "Check this computer" "Teamup doesn't support $os $arch yet." ;;
esac

have() { command -v "$1" >/dev/null 2>&1; }

if have curl; then
  downloader=curl
elif have wget; then
  downloader=wget
else
  fail "Check tools" "install curl first."
fi
have tar || fail "Check tools" "install tar first."
if have sha256sum; then
  hasher=sha256sum
elif have shasum; then
  hasher=shasum
else
  fail "Check tools" "install sha256sum first."
fi
[ -n "${HOME:-}" ] || fail "Check this computer" "HOME isn't set."

# --- questions -----------------------------------------------------------

have_tty=0
if [ "$yes" = 0 ] && ( exec </dev/tty ) 2>/dev/null; then
  have_tty=1
fi

# ask PROMPT: read one answer from the terminal into $reply (empty on end of input).
ask() {
  printf '%s ' "$1" >/dev/tty
  reply=
  IFS= read -r reply </dev/tty || reply=
  reply=$(printf '%s' "$reply" | tr '[:upper:]' '[:lower:]' | tr -d '[:space:]')
}

ask_yes_no() { # PROMPT -> sets $answer to 1 or 0; empty takes no
  while :; do
    ask "$1"
    case $reply in
      y | yes) answer=1; return ;;
      '' | n | no) answer=0; return ;;
    esac
  done
}

read_recorded_channel() {
  LC_ALL=C awk '
function ascii(s,   i, n, j, digit, out) {
  for (i = 2; i < length(s); i++) {
    if (substr(s, i, 1) != "\\") {
      out = out substr(s, i, 1)
      continue
    }
    if (substr(s, ++i, 1) != "u") return ""
    n = 0
    for (j = 0; j < 4; j++) {
      digit = index("0123456789abcdef", tolower(substr(s, ++i, 1))) - 1
      if (digit < 0) return ""
      n = n * 16 + digit
    }
    if (n < 32 || n > 126) return ""
    out = out sprintf("%c", n)
  }
  return out
}
{ input = input $0 "\n" }
END {
  quoted = "\"([^\"\\\\[:cntrl:]]|\\\\u[[:xdigit:]][[:xdigit:]][[:xdigit:]][[:xdigit:]])*\""
  sub(/^[[:space:]]*/, "", input)
  if (!sub(/^\{[[:space:]]*/, "", input) || !match(input, "^" quoted)) exit 1
  if (ascii(substr(input, 1, RLENGTH)) != "channel") exit 1
  input = substr(input, RLENGTH + 1)
  if (!sub(/^[[:space:]]*:[[:space:]]*/, "", input) || !match(input, "^" quoted)) exit 1
  value = ascii(substr(input, 1, RLENGTH))
  if (substr(input, RLENGTH + 1) !~ /^[[:space:]]*\}[[:space:]]*$/) exit 1
  if (value != "stable" && value != "dev") exit 1
  print value
}' <"$1"
}

has_core_pin=0
pin=${dir:-.}/.teamup/toolchain.json
if [ -f "${dir:-.}/.teamup/project.json" ] && { [ -e "$pin" ] || [ -L "$pin" ]; }; then
  has_core_pin=1
fi

if [ -z "$channel" ]; then
  case $os in
    Darwin) settings=$HOME/Library/Application\ Support/teamup/settings.json ;;
    *) settings=${XDG_CONFIG_HOME:-$HOME/.config}/teamup/settings.json ;;
  esac
  if [ -e "$settings" ] || [ -L "$settings" ]; then
    [ -f "$settings" ] && [ -r "$settings" ] ||
      fail "Choose the release channel" "$settings: couldn't read the settings."
    channel=$(read_recorded_channel "$settings") ||
      fail "Choose the release channel" "$settings: expected a single channel field with value stable or dev."
  fi
fi

if [ -z "$channel" ]; then
  channel=stable
  if [ "$have_tty" = 1 ]; then
    while :; do
      ask "Channel: stable or dev? [stable]"
      case $reply in
        '' | stable) channel=stable; break ;;
        dev) channel=dev; break ;;
      esac
    done
  fi
fi

use_folder=0
if [ -n "$dir" ]; then
  use_folder=1
elif [ "$have_tty" = 1 ]; then
  dir=$(pwd)
  if [ "$has_core_pin" = 1 ]; then
    ask_yes_no "Update Teamup in $dir and restart it? [y/N]"
  else
    ask_yes_no "Set up Teamup in $dir and start it? [y/N]"
  fi
  use_folder=$answer
fi

# --- download and check --------------------------------------------------

tmp=$(mktemp -d "${TMPDIR:-/tmp}/teamup-install.XXXXXX") || fail "Download teamup" "couldn't make a temporary folder."

# fetch URL FILE
fetch() {
  case $1 in https://*) ;; *) return 1 ;; esac
  if [ "$downloader" = curl ]; then
    curl -fsL --proto '=https' --proto-redir '=https' --connect-timeout 20 --max-time 900 -o "$2" "$1" 2>/dev/null
  else
    wget -q -O "$2" "$1" 2>/dev/null
  fi
}

# Newest release of the channel, read from the
# release list page by page as the Go resolver does.
# shellcheck disable=SC2016  # awk programs, not shell
extract_awk='
function unq(s) { s = substr(s, 2, length(s) - 2); gsub(/\\\//, "/", s); return s }
function finish(   i, n, v, suffix, archive, ac, sc, au, su, ver) {
  print "R"
  if (draft == "true") return
  ver = ""
  if (tag ~ /^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$/) {
    if (pre == "true") return
    ver = substr(tag, 2)
  } else if (ch == "dev" && tag == "dev") {
    suffix = "_" plat ".tar.gz"
    for (i = 1; i <= na && ver == ""; i++) {
      n = aname[i]
      if (index(n, "teamup_") == 1 && length(n) > 7 + length(suffix) && substr(n, length(n) - length(suffix) + 1) == suffix) {
        v = substr(n, 8, length(n) - 7 - length(suffix))
        if (v ~ /^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z][0-9A-Za-z.-]*)?$/) ver = v
      }
    }
  }
  if (ver == "") return
  archive = "teamup_" ver "_" plat ".tar.gz"
  ac = 0; sc = 0
  for (i = 1; i <= na; i++) {
    if (aname[i] == archive) { ac++; au = aurl[i] }
    if (aname[i] == "SHA256SUMS") { sc++; su = aurl[i] }
  }
  if (ac == 1 && sc == 1 && au != "" && su != "") print "C", ver, au, su
}
{
  tok = $0
  if (tok == "{" || tok == "[") {
    depth++
    openkey[depth] = haveKey ? pend : ""
    haveKey = 0
    if (depth == 2 && tok == "{") { tag = ""; draft = ""; pre = ""; na = 0 }
    if (depth == 3 && tok == "[" && openkey[3] == "\"assets\"") inassets = 1
    if (depth == 4 && tok == "{" && inassets) { an = ""; au_ = "" }
    prev = tok; next
  }
  if (tok == "}" || tok == "]") {
    if (depth == 4 && tok == "}" && inassets) { na++; aname[na] = an; aurl[na] = au_ }
    if (depth == 3 && tok == "]") inassets = 0
    if (depth == 2 && tok == "}") finish()
    depth--; haveKey = 0; prev = tok; next
  }
  if (tok == ":") { pend = prev; haveKey = 1; prev = tok; next }
  if (tok == ",") { haveKey = 0; prev = tok; next }
  if (haveKey) {
    key = unq(pend); val = (substr(tok, 1, 1) == "\"") ? unq(tok) : tok
    if (depth == 2) {
      if (key == "tag_name") tag = val
      else if (key == "draft") draft = val
      else if (key == "prerelease") pre = val
    } else if (depth == 4 && inassets) {
      if (key == "name") an = val
      else if (key == "browser_download_url") au_ = val
    }
    haveKey = 0
  }
  prev = tok
}'

# Picks the highest version (Semantic Versioning 2.0 precedence) of the C lines.
# shellcheck disable=SC2016
newest_awk='
function cmp(a, b,   ra, rb, pa, pb, i, x, y, xn, yn, na, nb, ia, ib, ca, cb) {
  ra = a; rb = b; pa = ""; pb = ""
  i = index(a, "-"); if (i) { pa = substr(a, i + 1); ra = substr(a, 1, i - 1) }
  i = index(b, "-"); if (i) { pb = substr(b, i + 1); rb = substr(b, 1, i - 1) }
  split(ra, ca, "."); split(rb, cb, ".")
  for (i = 1; i <= 3; i++) if (ca[i] + 0 != cb[i] + 0) return (ca[i] + 0 > cb[i] + 0) ? 1 : -1
  if (pa == pb) return 0
  if (pa == "") return 1
  if (pb == "") return -1
  na = split(pa, ia, "."); nb = split(pb, ib, ".")
  for (i = 1; i <= na && i <= nb; i++) {
    x = ia[i] ""; y = ib[i] ""
    xn = (x ~ /^[0-9]+$/); yn = (y ~ /^[0-9]+$/)
    if (xn && yn) { if (x + 0 != y + 0) return (x + 0 > y + 0) ? 1 : -1 }
    else if (xn) return -1
    else if (yn) return 1
    else if (x != y) return (x > y) ? 1 : -1
  }
  if (na == nb) return 0
  return (na > nb) ? 1 : -1
}
$1 == "C" { if (!found || cmp($2, best) > 0) { best = $2; au = $3; su = $4; found = 1 } }
END { if (found) print best, au, su }'

: >"$tmp/candidates"
page=1
while [ "$page" -le 5 ]; do
  fetch "$api_base?per_page=100&page=$page" "$tmp/page.json" || fail "Download teamup" "couldn't reach the release list."
  grep -oE '"([^"\\]|\\.)*"|[][{}:,]|[^][{}:,"[:space:]]+' "$tmp/page.json" |
    awk -v ch="$channel" -v plat="$platform" "$extract_awk" >"$tmp/page.out"
  grep '^C ' "$tmp/page.out" >>"$tmp/candidates"
  count=$(grep -c '^R' "$tmp/page.out")
  [ "$count" -ge 100 ] || break
  page=$((page + 1))
done

chosen=$(awk "$newest_awk" "$tmp/candidates")
[ -n "$chosen" ] || fail "Download teamup" "no $channel release for this computer yet."
read -r version archive_url sums_url <<EOF
$chosen
EOF
archive=teamup_${version}_${platform}.tar.gz

fetch "$sums_url" "$tmp/SHA256SUMS" || fail "Download teamup" "couldn't download the checksums."
fetch "$archive_url" "$tmp/$archive" || fail "Download teamup" "couldn't download the release."
want_sum=$(awk -v n="$archive" '$2 == n || $2 == "*" n { print $1; exit }' "$tmp/SHA256SUMS" | tr '[:upper:]' '[:lower:]')
if [ "$hasher" = sha256sum ]; then
  got_sum=$(sha256sum "$tmp/$archive" | awk '{ print $1 }')
else
  got_sum=$(shasum -a 256 "$tmp/$archive" | awk '{ print $1 }')
fi
if [ -z "$want_sum" ] || [ "$want_sum" != "$got_sum" ]; then
  fail "Download teamup" "the download doesn't match its checksum."
fi
printf '✓ Download teamup %s\n' "$version"

# --- install the command -------------------------------------------------

bin_dir=$HOME/.local/bin
mkdir -p "$tmp/unpacked"
tar -xzf "$tmp/$archive" -C "$tmp/unpacked" teamup 2>/dev/null && [ -f "$tmp/unpacked/teamup" ] && [ ! -L "$tmp/unpacked/teamup" ] ||
  fail "Install the teamup command" "the download isn't a Teamup release."
mkdir -p "$bin_dir" 2>/dev/null || fail "Install the teamup command" "couldn't create $bin_dir."
staged=$bin_dir/.teamup.$$
if ! cp "$tmp/unpacked/teamup" "$staged" 2>/dev/null || ! chmod 755 "$staged" || ! mv -f "$staged" "$bin_dir/teamup"; then
  rm -f "$staged"
  fail "Install the teamup command" "couldn't write $bin_dir/teamup."
fi
printf '✓ Install the teamup command\n'
teamup=$bin_dir/teamup

# --- set up the folder ---------------------------------------------------

# step NAME CMD...: run quietly; on failure print the command's last error line.
step() {
  name=$1
  shift
  if "$@" >"$tmp/step.out" 2>"$tmp/step.err"; then
    return 0
  fi
  # The reason is the last line on standard error, never a line from standard
  # output; `teamup update` ends with a summary line, and the line before it
  # names the cause.
  reason=$(sed '/^[[:space:]]*$/d; /update did not finish$/d' "$tmp/step.err" | tail -n 1)
  fail "$name" "${reason:-it failed.}"
}

step "Set the release channel" "$teamup" channel "$channel"

if [ "$use_folder" = 1 ]; then
  if ! mkdir -p "$dir" 2>/dev/null || ! cd "$dir" 2>/dev/null; then
    fail "Set up this folder" "couldn't open $dir."
  fi
  dir=$(pwd)

  export TEAMUP_INSTALLER_CURRENT_FOLDER=1
  set -- setup
  if [ "$has_core_pin" = 1 ]; then
    step "Stop the room" "$teamup" stop
    step "Update Teamup" "$teamup" update
  fi
  if [ "$plugins_given" = 1 ]; then set -- "$@" --plugins "$plugins"; fi
  if [ "$have_tty" = 1 ]; then
    "$teamup" "$@" </dev/tty || exit 1
  else
    "$teamup" "$@" --yes || exit 1
  fi
  printf 'Teamup %s is ready in %s.\n' "$version" "$dir"
else
  printf 'Teamup %s is installed. To use it in a project, run teamup in its folder.\n' "$version"
fi
case ":${PATH:-}:" in
  *":$bin_dir:"*) ;;
  *)
    printf "%s isn't on your PATH. Add this line to your shell profile:\n" "$bin_dir"
    # shellcheck disable=SC2016
    printf '  export PATH="$HOME/.local/bin:$PATH"\n'
    ;;
esac
exit 0
